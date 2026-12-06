package ddns

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	tencentTestID  = "test-id"
	tencentTestKey = "test-key"
)

func TestTencentAuthorization(t *testing.T) {
	got := tencentAuthorization("127.0.0.1:12345", "DescribeDomainList", tencentTestID, tencentTestKey,
		1767225600, []byte(`{"Limit":100,"Offset":0}`))
	want := "TC3-HMAC-SHA256 Credential=test-id/2026-01-01/dnspod/tc3_request, " +
		"SignedHeaders=content-type;host;x-tc-action, Signature=4b3c4596e176e3c8d73496d07ffd23841213887630c58c1f4cec687e5596f33c"
	if got != want {
		t.Fatalf("Authorization = %q, want %q", got, want)
	}
}

type tencentTestRequest struct {
	action   string
	params   string
	response any
}

func newTencentTestProvider(t *testing.T, requests ...tencentTestRequest) (Provider, map[string]string) {
	t.Helper()
	var mu sync.Mutex
	next := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		action := r.Header.Get("X-TC-Action")
		if next == len(requests) {
			t.Errorf("unexpected additional action %q", action)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		want := requests[next]
		next++
		if action != want.action {
			t.Errorf("X-TC-Action = %q, want %q", action, want.action)
		}
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/" {
			t.Errorf("request = %s %s, want POST /", r.Method, r.URL.RequestURI())
		}
		if got := r.Header.Get("X-TC-Version"); got != "2021-03-23" {
			t.Errorf("X-TC-Version = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json; charset=utf-8" {
			t.Errorf("Content-Type = %q", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		timestamp, err := strconv.ParseInt(r.Header.Get("X-TC-Timestamp"), 10, 64)
		if err != nil || timestamp <= 0 {
			t.Errorf("invalid X-TC-Timestamp: %q", r.Header.Get("X-TC-Timestamp"))
		}
		auth := r.Header.Get("Authorization")
		if expected := tencentAuthorization(r.Host, action, tencentTestID, tencentTestKey, timestamp, body); auth != expected {
			t.Errorf("Authorization = %q, want %q", auth, expected)
		}
		var gotParams, wantParams map[string]json.RawMessage
		if err := json.Unmarshal(body, &gotParams); err != nil {
			t.Errorf("invalid request body %s: %v", body, err)
		}
		if err := json.Unmarshal([]byte(want.params), &wantParams); err != nil {
			t.Errorf("invalid test expectation %s: %v", want.params, err)
		}
		if !reflect.DeepEqual(gotParams, wantParams) {
			t.Errorf("%s body = %s, want %s", action, body, want.params)
		}
		writeJSONForTest(w, map[string]any{"Response": want.response})
	}))
	t.Cleanup(func() {
		srv.Close()
		mu.Lock()
		defer mu.Unlock()
		if next != len(requests) {
			t.Errorf("received %d API calls, want %d", next, len(requests))
		}
	})
	t.Setenv("CDT_DDNS_TENCENT_BASE_URL", srv.URL)
	p := NewProviders()["tencent"]
	if p == nil || p.ID() != "tencent" {
		t.Fatalf("Tencent provider not registered: %v", p)
	}
	return p, map[string]string{"secret_id": tencentTestID, "secret_key": tencentTestKey}
}

func TestTencentProviderDomains(t *testing.T) {
	firstPageNames := []map[string]string{{"Name": "example.com"}}
	for i := 1; i < 100; i++ {
		firstPageNames = append(firstPageNames, map[string]string{"Name": fmt.Sprintf("zone-%d.example", i)})
	}
	firstPage := tencentTestRequest{"DescribeDomainList", `{"Offset":0,"Limit":100}`, map[string]any{
		"DomainCountInfo": map[string]int{"TotalCount": 101},
		"DomainList":      firstPageNames,
	}}
	secondPage := tencentTestRequest{"DescribeDomainList", `{"Offset":100,"Limit":100}`,
		json.RawMessage(`{"DomainCountInfo":{"TotalCount":101},"DomainList":[{"Name":"HK.Example.com"}]}`)}
	p, creds := newTencentTestProvider(t, firstPage, secondPage, firstPage, secondPage, firstPage, secondPage)
	ctx := context.Background()

	want := "连通正常 · 可见域名 101 个（example.com、zone-1.example、zone-2.example）"
	if summary, err := p.Validate(ctx, creds); err != nil || summary != want {
		t.Fatalf("Validate() = %q, %v; want %q", summary, err, want)
	}
	wantZone := Zone{ID: "HK.Example.com", Name: "HK.Example.com"}
	if zone, err := p.ResolveZone(ctx, creds, "www.hk.example.com."); err != nil || zone != wantZone {
		t.Fatalf("ResolveZone() = %+v, %v; want %+v", zone, err, wantZone)
	}
	if _, err := p.ResolveZone(ctx, creds, "www.other.net"); err == nil || !strings.Contains(err.Error(), "www.other.net") {
		t.Fatalf("expected zone miss, got %v", err)
	}
}

func TestTencentProviderDomainTotal(t *testing.T) {
	p, creds := newTencentTestProvider(t, tencentTestRequest{
		"DescribeDomainList", `{"Offset":0,"Limit":100}`,
		json.RawMessage(`{"DomainCountInfo":{"DomainTotal":1},"DomainList":[{"Name":"example.com"}]}`),
	})
	want := "连通正常 · 可见域名 1 个（example.com）"
	if summary, err := p.Validate(context.Background(), creds); err != nil || summary != want {
		t.Fatalf("Validate() = %q, %v; want %q", summary, err, want)
	}
}

func TestTencentProviderSyncRecord(t *testing.T) {
	const lookup = `{"Domain":"example.com","Subdomain":"hk","RecordType":"A","Offset":0,"Limit":100}`
	p, creds := newTencentTestProvider(t,
		tencentTestRequest{"DescribeRecordList", lookup,
			json.RawMessage(`{"Error":{"Code":"ResourceNotFound.NoDataOfRecord","Message":"no records"}}`)},
		tencentTestRequest{"CreateRecord",
			`{"Domain":"example.com","SubDomain":"hk","RecordType":"A","RecordLine":"默认","Value":"192.0.2.1","TTL":600}`,
			json.RawMessage(`{"RecordId":9001}`)},
		tencentTestRequest{"DescribeRecordList", lookup, json.RawMessage(`{"RecordList":[
			{"RecordId":9001,"Name":"HK","Type":"A","Value":"192.0.2.1","TTL":600,"Line":"默认"},
			{"RecordId":9002,"Name":"hk","Type":"AAAA","Value":"2001:db8::1","TTL":600,"Line":"默认"},
			{"RecordId":9003,"Name":"www","Type":"A","Value":"192.0.2.3","TTL":600,"Line":"默认"}
		]}`)},
		tencentTestRequest{"ModifyRecord",
			`{"Domain":"example.com","RecordId":9001,"SubDomain":"hk","RecordType":"A","RecordLine":"默认","Value":"192.0.2.2","TTL":600}`,
			json.RawMessage(`{"RecordId":9001}`)},
		tencentTestRequest{"DescribeRecordList", lookup, json.RawMessage(`{"RecordList":[
			{"RecordId":9001,"Name":"hk","Type":"A","Value":"192.0.2.2","TTL":600,"Line":"默认"}
		]}`)},
	)
	ctx := context.Background()
	zone := Zone{ID: "example.com", Name: "example.com"}

	if changed, err := p.SyncRecord(ctx, creds, zone, "hk.example.com", "A", "2001:db8::1", 600, false); err == nil || changed {
		t.Fatalf("invalid IP family: changed=%v err=%v", changed, err)
	}
	if changed, err := p.SyncRecord(ctx, creds, zone, "hk.example.com", "A", "192.0.2.1", 0, true); err != nil || !changed {
		t.Fatalf("create: changed=%v err=%v", changed, err)
	}
	if changed, err := p.SyncRecord(ctx, creds, zone, "hk.example.com", "A", "192.0.2.2", 600, false); err != nil || !changed {
		t.Fatalf("modify: changed=%v err=%v", changed, err)
	}
	if changed, err := p.SyncRecord(ctx, creds, zone, "hk.example.com", "A", "192.0.2.2", 600, false); err != nil || changed {
		t.Fatalf("no change: changed=%v err=%v", changed, err)
	}
}

func TestTencentProviderSyncRecordRejectsDuplicatesAcrossPages(t *testing.T) {
	firstPage := make([]map[string]any, 100)
	firstPage[0] = map[string]any{"RecordId": 1, "Name": "@", "Type": "A", "Value": "192.0.2.1", "TTL": 600}
	for i := 1; i < len(firstPage); i++ {
		firstPage[i] = map[string]any{"RecordId": i + 1, "Name": "@", "Type": "AAAA", "Value": "2001:db8::1", "TTL": 600}
	}
	p, creds := newTencentTestProvider(t,
		tencentTestRequest{"DescribeRecordList", `{"Domain":"example.com","Subdomain":"@","RecordType":"A","Offset":0,"Limit":100}`,
			map[string]any{"RecordList": firstPage}},
		tencentTestRequest{"DescribeRecordList", `{"Domain":"example.com","Subdomain":"@","RecordType":"A","Offset":100,"Limit":100}`,
			json.RawMessage(`{"RecordList":[{"RecordId":101,"Name":"@","Type":"A","Value":"192.0.2.2","TTL":600}]}`)},
	)
	zone := Zone{ID: "example.com", Name: "example.com"}
	changed, err := p.SyncRecord(context.Background(), creds, zone, "example.com", "A", "192.0.2.1", 600, false)
	if changed || err == nil || !strings.Contains(err.Error(), "拒绝自动覆盖") {
		t.Fatalf("duplicate records: changed=%v err=%v", changed, err)
	}
}

func TestTencentProviderAPIError(t *testing.T) {
	p, creds := newTencentTestProvider(t, tencentTestRequest{
		"DescribeDomainList", `{"Offset":0,"Limit":100}`,
		json.RawMessage(`{"Error":{"Code":"AuthFailure.SignatureFailure","Message":"bad signature"},"RequestId":"req-42"}`),
	})
	_, err := p.Validate(context.Background(), creds)
	if err == nil {
		t.Fatal("expected a Tencent API error")
	}
	for _, part := range []string{"DescribeDomainList", "AuthFailure.SignatureFailure", "bad signature", "req-42"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q does not include %q", err, part)
		}
	}
}
