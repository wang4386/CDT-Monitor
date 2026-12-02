package aliyun

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

type rewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

func TestIsolateAndRestoreInstanceNetworkOrder(t *testing.T) {
	var mu sync.Mutex
	var actions []string
	var rules []string
	attached := []string{"sg-orig-1", "sg-orig-2"}
	isoCreated := false
	persistedBeforeJoin := false
	savedSnapshot := IsolationState{}
	deleteOrig2OnRestore := false
	notAssociatedOnLeave := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		action := vals.Get("Action")

		mu.Lock()
		defer mu.Unlock()
		actions = append(actions, action)

		switch action {
		case "DescribeInstances":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Instances": map[string]any{
					"Instance": []any{
						map[string]any{
							"InstanceId": "i-test",
							"VpcAttributes": map[string]any{
								"VpcId": "vpc-123",
							},
							"SecurityGroupIds": map[string]any{
								"SecurityGroupId": append([]string(nil), attached...),
							},
						},
					},
				},
			})
		case "DescribeSecurityGroups":
			// Return an unrelated same-name group whose description contains "cdt-monitor"
			// to prove exact Description matching skips it.
			list := []any{
				map[string]any{
					"SecurityGroupId":   "sg-unrelated",
					"SecurityGroupName": isolationSecurityGroupName,
					"Description":       "User custom cdt-monitor testing group",
				},
			}
			if isoCreated {
				list = append(list, map[string]any{
					"SecurityGroupId":   "sg-iso-999",
					"SecurityGroupName": isolationSecurityGroupName,
					"Description":       isolationSecurityGroupDesc,
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"SecurityGroups": map[string]any{
					"SecurityGroup": list,
				},
			})
		case "CreateSecurityGroup":
			if strings.TrimSpace(vals.Get("ClientToken")) == "" {
				t.Fatal("CreateSecurityGroup must include idempotent ClientToken")
			}
			isoCreated = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"SecurityGroupId": "sg-iso-999",
			})
		case "AuthorizeSecurityGroup", "AuthorizeSecurityGroupEgress":
			rules = append(rules, action+":"+vals.Get("Policy")+":"+vals.Get("IpProtocol")+":"+vals.Get("SourceCidrIp")+vals.Get("DestCidrIp")+vals.Get("Ipv6SourceCidrIp")+vals.Get("Ipv6DestCidrIp"))
			_ = json.NewEncoder(w).Encode(map[string]any{"RequestId": "req-auth"})
		case "JoinSecurityGroup":
			sg := vals.Get("SecurityGroupId")
			if sg == "sg-iso-999" && savedSnapshot.IsolationGroupID == "sg-iso-999" {
				persistedBeforeJoin = true
			}
			if deleteOrig2OnRestore && sg == "sg-orig-2" {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"Code": "InvalidSecurityGroupId.NotFound", "Message": "specified security group does not exist"})
				return
			}
			attached = append(attached, sg)
			_ = json.NewEncoder(w).Encode(map[string]any{"RequestId": "req-join"})
		case "LeaveSecurityGroup":
			sg := vals.Get("SecurityGroupId")
			if sg == "sg-orig-1" || sg == "sg-orig-2" {
				if notAssociatedOnLeave {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{"Code": "InvalidSecurityGroupAssociation.NotFound", "Message": "The instance is not associated with the security group."})
					return
				}
			}
			if len(attached) <= 1 {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"Code": "LastSecurityGroup", "Message": "cannot leave last security group"})
				return
			}
			var next []string
			for _, cur := range attached {
				if cur != sg {
					next = append(next, cur)
				}
			}
			attached = next
			_ = json.NewEncoder(w).Encode(map[string]any{"RequestId": "req-leave"})
		default:
			t.Fatalf("unexpected action: %s", action)
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	client := &Client{
		httpClient: &http.Client{Transport: &rewriteTransport{target: u, base: srv.Client().Transport}},
		traffic:    make(map[string]trafficCacheEntry),
		balance:    make(map[string]balanceCacheEntry),
	}

	acct := domain.Account{AccessKeyID: "ak", RegionID: "cn-hongkong", InstanceID: "i-test", PublicIPv6: "2001:db8::1"}
	state, err := client.IsolateInstanceNetwork(context.Background(), acct, "sk", func(st IsolationState) error {
		savedSnapshot = st
		return nil
	})
	if err != nil {
		t.Fatalf("IsolateInstanceNetwork failed: %v", err)
	}
	if state.InstanceID != "i-test" || state.RegionID != "cn-hongkong" || state.IsolationGroupID != "sg-iso-999" || !state.Applied || len(state.OriginalGroupIDs) != 2 || state.OriginalGroupIDs[0] != "sg-orig-1" {
		t.Fatalf("unexpected isolation state: %+v", state)
	}
	if savedSnapshot.Applied {
		t.Fatalf("expected beforeApply snapshot to have Applied=false, got %+v", savedSnapshot)
	}

	mu.Lock()
	if !persistedBeforeJoin {
		t.Fatal("expected beforeApply snapshot persistence to run BEFORE JoinSecurityGroup")
	}
	if len(attached) != 1 || attached[0] != "sg-iso-999" {
		t.Fatalf("expected instance isolated to only [sg-iso-999] (not sg-unrelated), got %v", attached)
	}
	rulesText := strings.Join(rules, ",")
	if !strings.Contains(rulesText, "AuthorizeSecurityGroup:drop:all:0.0.0.0/0") ||
		!strings.Contains(rulesText, "AuthorizeSecurityGroupEgress:drop:all:0.0.0.0/0") ||
		!strings.Contains(rulesText, "AuthorizeSecurityGroupEgress:drop:all:::/0") {
		t.Fatalf("expected IPv4+IPv6 drop ingress+egress rules, got %v", rules)
	}

	// Simulate sg-orig-2 deleted while detached -> sg-orig-1 should still restore and sg-iso-999 detached.
	deleteOrig2OnRestore = true
	actions = nil
	mu.Unlock()

	if err := client.RestoreInstanceNetwork(context.Background(), acct, "sk", state); err != nil {
		t.Fatalf("RestoreInstanceNetwork failed with one deleted SG: %v", err)
	}
	mu.Lock()
	if len(attached) != 1 || attached[0] != "sg-orig-1" {
		t.Fatalf("expected restored surviving group [sg-orig-1], got %v", attached)
	}
	if actions[0] != "JoinSecurityGroup" {
		t.Fatalf("expected RestoreInstanceNetwork to Join original groups before Leave, got %v", actions)
	}
	mu.Unlock()

	// Verify "is not associated" error on LeaveSecurityGroup is treated as idempotent success.
	if !IsNotFoundError(errors.New("aliyun LeaveSecurityGroup http 400: The instance is not associated with the security group.")) {
		t.Fatal("expected 'is not associated' to be treated as IsNotFoundError")
	}

	// Verify IsInstanceNotFoundError distinguishes instance-not-found vs security-group-not-found.
	if !IsInstanceNotFoundError(errors.New("aliyun JoinSecurityGroup http 400: The specified InstanceId does not exist.")) {
		t.Fatal("expected missing InstanceId error to match IsInstanceNotFoundError")
	}
	if IsInstanceNotFoundError(errors.New("aliyun JoinSecurityGroup http 404: The specified SecurityGroupId does not exist.")) {
		t.Fatal("security group not found must NOT match IsInstanceNotFoundError")
	}

	// Simulate ALL original SGs missing -> RestoreInstanceNetwork must wrap ErrNoValidOriginalGroups.
	stateAllMissing := IsolationState{
		InstanceID:       "i-test",
		RegionID:         "cn-hongkong",
		IsolationGroupID: "sg-iso-999",
		OriginalGroupIDs: []string{"sg-orig-2"},
	}
	restAllMissingErr := client.RestoreInstanceNetwork(context.Background(), acct, "sk", stateAllMissing)
	if !errors.Is(restAllMissingErr, ErrNoValidOriginalGroups) {
		t.Fatalf("expected ErrNoValidOriginalGroups when all original SGs missing, got %v", restAllMissingErr)
	}
}

func TestIsolateRejectsSecondaryENIAndRestorePreservesInstanceNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		switch vals.Get("Action") {
		case "DescribeInstances":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Instances": map[string]any{
					"Instance": []any{
						map[string]any{
							"InstanceId": "i-multi-nic",
							"VpcAttributes": map[string]any{
								"VpcId": "vpc-123",
							},
							"SecurityGroupIds": map[string]any{
								"SecurityGroupId": []string{"sg-1"},
							},
							"NetworkInterfaces": map[string]any{
								"NetworkInterface": []any{
									map[string]any{"NetworkInterfaceId": "eni-1", "Type": "Primary"},
									map[string]any{"NetworkInterfaceId": "eni-2", "Type": "Secondary"},
								},
							},
						},
					},
				},
			})
		case "JoinSecurityGroup":
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Code":    "InvalidInstanceId.NotFound",
				"Message": "The specified InstanceId does not exist.",
			})
		default:
			t.Fatalf("unexpected action: %s", vals.Get("Action"))
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	client := &Client{
		httpClient: &http.Client{Transport: &rewriteTransport{target: u, base: srv.Client().Transport}},
		traffic:    make(map[string]trafficCacheEntry),
		balance:    make(map[string]balanceCacheEntry),
	}
	acct := domain.Account{AccessKeyID: "ak", RegionID: "cn-hongkong", InstanceID: "i-multi-nic"}
	if _, err := client.IsolateInstanceNetwork(context.Background(), acct, "sk", nil); err == nil || !strings.Contains(err.Error(), "secondary ENI") {
		t.Fatalf("expected secondary ENI rejection error, got %v", err)
	}

	restErr := client.RestoreInstanceNetwork(context.Background(), acct, "sk", IsolationState{
		InstanceID:       "i-gone",
		RegionID:         "cn-hongkong",
		IsolationGroupID: "sg-iso",
		OriginalGroupIDs: []string{"sg-orig"},
	})
	if errors.Is(restErr, ErrNoValidOriginalGroups) {
		t.Fatalf("InvalidInstanceId.NotFound must NOT be wrapped as ErrNoValidOriginalGroups: %v", restErr)
	}
	if !IsInstanceNotFoundError(restErr) {
		t.Fatalf("expected IsInstanceNotFoundError=true, got err=%v", restErr)
	}
}

func TestEnsureIsolationGroupPrefersAttachedDuplicate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		switch vals.Get("Action") {
		case "DescribeSecurityGroups":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"SecurityGroups": map[string]any{
					"SecurityGroup": []any{
						map[string]any{"SecurityGroupId": "sg-iso-b", "SecurityGroupName": isolationSecurityGroupName, "Description": isolationSecurityGroupDesc},
						map[string]any{"SecurityGroupId": "sg-iso-a", "SecurityGroupName": isolationSecurityGroupName, "Description": isolationSecurityGroupDesc},
					},
				},
			})
		case "AuthorizeSecurityGroup", "AuthorizeSecurityGroupEgress":
			_ = json.NewEncoder(w).Encode(map[string]any{"RequestId": "req-ok"})
		default:
			t.Fatalf("unexpected action: %s", vals.Get("Action"))
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	client := &Client{
		httpClient: &http.Client{Transport: &rewriteTransport{target: u, base: srv.Client().Transport}},
		traffic:    make(map[string]trafficCacheEntry),
		balance:    make(map[string]balanceCacheEntry),
	}
	id, _, err := client.ensureIsolationSecurityGroup(context.Background(), domain.Account{AccessKeyID: "ak", RegionID: "cn-hongkong"}, "sk", "vpc-1", []string{"sg-iso-a"}, false)
	if err != nil {
		t.Fatalf("ensureIsolationSecurityGroup failed: %v", err)
	}
	if id != "sg-iso-a" {
		t.Fatalf("expected attached sg-iso-a to be preferred over stray sg-iso-b, got %q", id)
	}
}

func TestEnsureIsolationGroupFindsAttachedAbsentFromFirstNamePage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		switch vals.Get("Action") {
		case "DescribeSecurityGroups":
			if ids := vals.Get("SecurityGroupIds"); ids != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"SecurityGroups": map[string]any{
						"SecurityGroup": []any{
							map[string]any{"SecurityGroupId": "sg-iso-page2", "SecurityGroupName": isolationSecurityGroupName, "Description": isolationSecurityGroupDesc},
						},
					},
				})
				return
			}
			// Name lookup first page only returns stray sg-iso-page1 without sg-iso-page2.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"SecurityGroups": map[string]any{
					"SecurityGroup": []any{
						map[string]any{"SecurityGroupId": "sg-iso-page1", "SecurityGroupName": isolationSecurityGroupName, "Description": isolationSecurityGroupDesc},
					},
				},
			})
		case "AuthorizeSecurityGroup", "AuthorizeSecurityGroupEgress":
			_ = json.NewEncoder(w).Encode(map[string]any{"RequestId": "req-ok"})
		default:
			t.Fatalf("unexpected action: %s", vals.Get("Action"))
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	client := &Client{
		httpClient: &http.Client{Transport: &rewriteTransport{target: u, base: srv.Client().Transport}},
		traffic:    make(map[string]trafficCacheEntry),
		balance:    make(map[string]balanceCacheEntry),
	}
	id, _, err := client.ensureIsolationSecurityGroup(context.Background(), domain.Account{AccessKeyID: "ak", RegionID: "cn-hongkong"}, "sk", "vpc-1", []string{"sg-iso-page2"}, false)
	if err != nil {
		t.Fatalf("ensureIsolationSecurityGroup failed: %v", err)
	}
	if id != "sg-iso-page2" {
		t.Fatalf("expected attached sg-iso-page2 to be selected even when absent from name page 1, got %q", id)
	}

	// Verify NextToken/MaxResults fallback pagination works without deprecated PageNumber/PageSize.
	srvPaged := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		switch vals.Get("Action") {
		case "DescribeSecurityGroups":
			if vals.Get("PageNumber") != "" || vals.Get("PageSize") != "" {
				t.Fatalf("deprecated PageNumber/PageSize must not be sent: vals=%v", vals)
			}
			if ids := vals.Get("SecurityGroupIds"); ids != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{"SecurityGroups": map[string]any{"SecurityGroup": []any{}}})
				return
			}
			if vals.Get("NextToken") == "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"NextToken": "tok-page-2",
					"SecurityGroups": map[string]any{
						"SecurityGroup": []any{
							map[string]any{"SecurityGroupId": "sg-unrelated", "SecurityGroupName": isolationSecurityGroupName, "Description": "other"},
						},
					},
				})
				return
			}
			if vals.Get("NextToken") == "tok-page-2" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"SecurityGroups": map[string]any{
						"SecurityGroup": []any{
							map[string]any{"SecurityGroupId": "sg-iso-nexttok", "SecurityGroupName": isolationSecurityGroupName, "Description": isolationSecurityGroupDesc},
						},
					},
				})
				return
			}
			t.Fatalf("unexpected NextToken: %q", vals.Get("NextToken"))
		case "AuthorizeSecurityGroup", "AuthorizeSecurityGroupEgress":
			_ = json.NewEncoder(w).Encode(map[string]any{"RequestId": "req-ok"})
		default:
			t.Fatalf("unexpected action: %s", vals.Get("Action"))
		}
	}))
	defer srvPaged.Close()
	u2, _ := url.Parse(srvPaged.URL)
	client2 := &Client{
		httpClient: &http.Client{Transport: &rewriteTransport{target: u2, base: srvPaged.Client().Transport}},
		traffic:    make(map[string]trafficCacheEntry),
		balance:    make(map[string]balanceCacheEntry),
	}
	id2, _, err := client2.ensureIsolationSecurityGroup(context.Background(), domain.Account{AccessKeyID: "ak", RegionID: "cn-hongkong"}, "sk", "vpc-1", []string{"sg-orig"}, false)
	if err != nil || id2 != "sg-iso-nexttok" {
		t.Fatalf("expected NextToken pagination to find sg-iso-nexttok, got id=%q err=%v", id2, err)
	}
}

func TestIsolateSecurityGroupQuotaLimitFreesSlotAndPreservesAllOriginals(t *testing.T) {
	attached := []string{"sg-1", "sg-2"}
	var saved IsolationState
	sgInstanceLimitMode := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		switch vals.Get("Action") {
		case "DescribeInstances":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Instances": map[string]any{
					"Instance": []any{map[string]any{
						"InstanceId":       "i-quota",
						"VpcAttributes":    map[string]any{"VpcId": "vpc-1"},
						"SecurityGroupIds": map[string]any{"SecurityGroupId": append([]string(nil), attached...)},
					}},
				},
			})
		case "DescribeSecurityGroups":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"SecurityGroups": map[string]any{
					"SecurityGroup": []any{map[string]any{"SecurityGroupId": "sg-iso", "SecurityGroupName": isolationSecurityGroupName, "Description": isolationSecurityGroupDesc}},
				},
			})
		case "AuthorizeSecurityGroup", "AuthorizeSecurityGroupEgress":
			_ = json.NewEncoder(w).Encode(map[string]any{"RequestId": "req-ok"})
		case "JoinSecurityGroup":
			if sgInstanceLimitMode && vals.Get("SecurityGroupId") == "sg-iso" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"Code": "SecurityGroupInstanceLimitExceeded", "Message": "The count of instances in the security group is up to quota."})
				return
			}
			if len(attached) >= 2 {
				w.WriteHeader(http.StatusBadRequest)
				// Intentionally use a Message without "limit"/"exceeded"/"maximum" to prove preserved Code matching works.
				_ = json.NewEncoder(w).Encode(map[string]any{"Code": "InstanceSecurityGroupLimitExceeded", "Message": "The specified instance cannot join more security groups."})
				return
			}
			attached = append(attached, vals.Get("SecurityGroupId"))
			_ = json.NewEncoder(w).Encode(map[string]any{"RequestId": "req-join"})
		case "LeaveSecurityGroup":
			sg := vals.Get("SecurityGroupId")
			var next []string
			found := false
			for _, cur := range attached {
				if cur == sg {
					found = true
					continue
				}
				next = append(next, cur)
			}
			if !found {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"Code": "InvalidSecurityGroupAssociation.NotFound", "Message": "not associated"})
				return
			}
			attached = next
			_ = json.NewEncoder(w).Encode(map[string]any{"RequestId": "req-leave"})
		default:
			t.Fatalf("unexpected action: %s", vals.Get("Action"))
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	client := &Client{
		httpClient: &http.Client{Transport: &rewriteTransport{target: u, base: srv.Client().Transport}},
		traffic:    make(map[string]trafficCacheEntry),
		balance:    make(map[string]balanceCacheEntry),
	}

	// SecurityGroupInstanceLimitExceeded must NOT detach any original SG.
	sgInstanceLimitMode = true
	if _, err := client.IsolateInstanceNetwork(context.Background(), domain.Account{AccessKeyID: "ak", RegionID: "cn-hongkong", InstanceID: "i-quota"}, "sk", nil); err == nil {
		t.Fatal("expected SecurityGroupInstanceLimitExceeded error")
	}
	if len(attached) != 2 {
		t.Fatalf("SecurityGroupInstanceLimitExceeded must NOT detach original SGs, got %v", attached)
	}
	sgInstanceLimitMode = false

	// Full isolate at quota limit (2 max SGs) frees slot and preserves both originals.
	st, err := client.IsolateInstanceNetwork(context.Background(), domain.Account{AccessKeyID: "ak", RegionID: "cn-hongkong", InstanceID: "i-quota"}, "sk", func(s IsolationState) error {
		saved = s
		return nil
	})
	if err != nil {
		t.Fatalf("IsolateInstanceNetwork at quota limit failed: %v", err)
	}
	if len(attached) != 1 || attached[0] != "sg-iso" {
		t.Fatalf("expected only [sg-iso] attached, got %v", attached)
	}
	if !st.Applied || len(saved.OriginalGroupIDs) != 2 || len(st.OriginalGroupIDs) != 2 {
		t.Fatalf("expected both original groups preserved, saved=%+v returned=%+v", saved, st)
	}

	// Restore at exact same quota limit must leave sg-iso after joining sg-1 so sg-2 fits!
	if err := client.RestoreInstanceNetwork(context.Background(), domain.Account{AccessKeyID: "ak", RegionID: "cn-hongkong", InstanceID: "i-quota"}, "sk", st); err != nil {
		t.Fatalf("RestoreInstanceNetwork at quota limit failed: %v", err)
	}
	if len(attached) != 2 || attached[0] != "sg-1" || attached[1] != "sg-2" {
		t.Fatalf("expected full restore [sg-1 sg-2] at quota limit, got %v", attached)
	}
}

func TestIsolateFirstJoinPermissionDenial(t *testing.T) {
	for _, tt := range []struct {
		name       string
		firstCode  string
		firstHTTP  int
		wantDenied bool
		wantLeaves int
	}{
		{name: "first join denied", wantDenied: true},
		{name: "denial after uncertain response", firstCode: "InternalError", firstHTTP: http.StatusInternalServerError},
		{name: "denial after freeing a slot", firstCode: "InstanceSecurityGroupLimitExceeded", firstHTTP: http.StatusBadRequest, wantLeaves: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var joins, leaves int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseForm(); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch r.Form.Get("Action") {
				case "DescribeInstances":
					_, _ = io.WriteString(w, `{"Instances":{"Instance":[{"InstanceId":"i-test","VpcAttributes":{"VpcId":"vpc-1"},"SecurityGroupIds":{"SecurityGroupId":["sg-original","sg-other"]}}]}}`)
				case "DescribeSecurityGroups":
					_ = json.NewEncoder(w).Encode(map[string]any{"SecurityGroups": map[string]any{
						"SecurityGroup": []map[string]string{{
							"SecurityGroupId": "sg-iso", "SecurityGroupName": isolationSecurityGroupName,
							"Description": isolationSecurityGroupDesc,
						}},
					}})
				case "AuthorizeSecurityGroup", "AuthorizeSecurityGroupEgress":
					_, _ = io.WriteString(w, `{"RequestId":"req-ok"}`)
				case "JoinSecurityGroup":
					joins++
					if joins == 1 && tt.firstCode != "" {
						w.WriteHeader(tt.firstHTTP)
						_ = json.NewEncoder(w).Encode(map[string]string{"Code": tt.firstCode})
					} else {
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, `{"Code":"Forbidden.RAM","Message":"Not authorized"}`)
					}
				case "LeaveSecurityGroup":
					leaves++
					_, _ = io.WriteString(w, `{"RequestId":"req-left"}`)
				default:
					t.Errorf("unexpected action: %s", r.Form.Get("Action"))
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer srv.Close()
			target, _ := url.Parse(srv.URL)
			client := &Client{httpClient: &http.Client{Transport: &rewriteTransport{target: target, base: srv.Client().Transport}}}
			account := domain.Account{AccessKeyID: "ak", RegionID: "cn-hongkong", InstanceID: "i-test"}
			_, err := client.IsolateInstanceNetwork(t.Context(), account, "sk", nil)
			if !IsPermissionError(err) || errors.Is(err, ErrIsolationJoinDenied) != tt.wantDenied {
				t.Fatalf("error = %v, want definitive join denial = %t", err, tt.wantDenied)
			}
			if leaves != tt.wantLeaves {
				t.Fatalf("leave requests = %d, want %d", leaves, tt.wantLeaves)
			}
		})
	}
}

func TestVerifyIsolationPermissions(t *testing.T) {
	account := domain.Account{AccessKeyID: "ak-perm", RegionID: "cn-hongkong", InstanceID: "i-perm"}
	for _, denied := range []string{"", "DescribeInstances", "DescribeSecurityGroups"} {
		t.Run("denied="+denied, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				values, _ := url.ParseQuery(string(raw))
				action := values.Get("Action")
				w.Header().Set("Content-Type", "application/json")
				if action == denied {
					w.WriteHeader(http.StatusForbidden)
					_ = json.NewEncoder(w).Encode(map[string]string{"Code": "Forbidden.RAM", "Message": "Access denied"})
					return
				}
				switch action {
				case "DescribeInstances":
					_, _ = io.WriteString(w, `{"Instances":{"Instance":[{"InstanceId":"i-perm","VpcAttributes":{"VpcId":"vpc-test"},"SecurityGroupIds":{"SecurityGroupId":["sg-original"]}}]}}`)
				case "DescribeSecurityGroups":
					_, _ = io.WriteString(w, `{"SecurityGroups":{"SecurityGroup":[]}}`)
				default:
					t.Errorf("read-only preflight called %s", action)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			target, _ := url.Parse(server.URL)
			client := NewClient()
			client.httpClient = &http.Client{Transport: &rewriteTransport{target: target, base: server.Client().Transport}}

			for range 2 {
				err := client.VerifyIsolationPermissions(t.Context(), account, "sk")
				if denied == "" && err != nil {
					t.Fatalf("preflight failed: %v", err)
				}
				if denied != "" && (!IsPermissionError(err) || !strings.Contains(err.Error(), "ecs:"+denied)) {
					t.Fatalf("expected permission error naming ecs:%s, got %v", denied, err)
				}
			}
		})
	}
}

func TestEnterpriseSecurityGroupAndPreflightCoAttachedSafety(t *testing.T) {
	acct := domain.Account{AccessKeyID: "ak-ent", RegionID: "cn-hongkong", InstanceID: "i-ent"}

	// 1) Attached enterprise security group triggers SecurityGroupType=enterprise on CreateSecurityGroup.
	var createdSGType string
	srvEnt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(raw))
		action := vals.Get("Action")
		w.Header().Set("Content-Type", "application/json")
		switch action {
		case "DescribeInstances":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Instances": map[string]any{
					"Instance": []any{
						map[string]any{
							"InstanceId":       acct.InstanceID,
							"VpcAttributes":    map[string]any{"VpcId": "vpc-ent"},
							"SecurityGroupIds": map[string]any{"SecurityGroupId": []string{"sg-ent-orig"}},
						},
					},
				},
			})
		case "DescribeSecurityGroups":
			var list []any
			if strings.Contains(vals.Get("SecurityGroupIds"), "sg-ent-orig") {
				list = append(list, map[string]any{
					"SecurityGroupId":   "sg-ent-orig",
					"SecurityGroupName": "prod-ent",
					"SecurityGroupType": "enterprise",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"SecurityGroups": map[string]any{"SecurityGroup": list}})
		case "CreateSecurityGroup":
			createdSGType = vals.Get("SecurityGroupType")
			_ = json.NewEncoder(w).Encode(map[string]any{"SecurityGroupId": "sg-ent-iso"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"RequestId": "ok"})
		}
	}))
	defer srvEnt.Close()
	uEnt, _ := url.Parse(srvEnt.URL)
	cEnt := NewClient()
	cEnt.httpClient = &http.Client{Transport: &rewriteTransport{target: uEnt, base: srvEnt.Client().Transport}}
	if _, err := cEnt.IsolateInstanceNetwork(t.Context(), acct, "sk", nil); err != nil {
		t.Fatalf("enterprise isolation failed: %v", err)
	}
	if createdSGType != "enterprise" {
		t.Fatalf("expected SecurityGroupType=enterprise, got %q", createdSGType)
	}

	// 2) Preflight must leave existing rules alone even when checking another instance in the VPC.
	authorizeCalls := 0
	srvCo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(raw))
		action := vals.Get("Action")
		w.Header().Set("Content-Type", "application/json")
		switch action {
		case "DescribeInstances":
			instanceID := acct.InstanceID
			groups := []string{"sg-orig", "sg-iso-co"}
			if vals.Get("InstanceIds") == `["i-other"]` {
				instanceID = "i-other"
				groups = []string{"sg-orig"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Instances": map[string]any{
					"Instance": []any{
						map[string]any{
							"InstanceId":       instanceID,
							"VpcAttributes":    map[string]any{"VpcId": "vpc-co"},
							"SecurityGroupIds": map[string]any{"SecurityGroupId": groups},
						},
					},
				},
			})
		case "DescribeSecurityGroups":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"SecurityGroups": map[string]any{
					"SecurityGroup": []any{
						map[string]any{"SecurityGroupId": "sg-orig", "SecurityGroupName": "prod"},
						map[string]any{"SecurityGroupId": "sg-iso-co", "SecurityGroupName": isolationSecurityGroupName, "Description": isolationSecurityGroupDesc},
					},
				},
			})
		case "CreateSecurityGroup", "AuthorizeSecurityGroup", "AuthorizeSecurityGroupEgress", "JoinSecurityGroup", "LeaveSecurityGroup":
			authorizeCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"RequestId": "ok"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"RequestId": "ok"})
		}
	}))
	defer srvCo.Close()
	uCo, _ := url.Parse(srvCo.URL)
	cCo := NewClient()
	cCo.httpClient = &http.Client{Transport: &rewriteTransport{target: uCo, base: srvCo.Client().Transport}}
	if err := cCo.VerifyIsolationPermissions(context.Background(), acct, "sk"); err != nil {
		t.Fatalf("co-attached preflight failed: %v", err)
	}
	other := acct
	other.InstanceID = "i-other"
	if err := cCo.VerifyIsolationPermissions(context.Background(), other, "sk"); err != nil {
		t.Fatalf("preflight for a separate instance in the VPC failed: %v", err)
	}
	if authorizeCalls != 0 {
		t.Fatalf("preflight modified an existing isolation group: %d rule writes", authorizeCalls)
	}
}
