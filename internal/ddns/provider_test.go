package ddns

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// --- DNSPod fake ---

type dnspodFake struct {
	mu      sync.Mutex
	records map[string]map[string]string // key: sub|type
	nextID  int
}

func newDNSPodFake() *dnspodFake {
	return &dnspodFake{records: map[string]map[string]string{
		"hk|A": {"id": "9001", "name": "hk", "type": "A", "value": "1.1.1.1", "ttl": "600"},
	}, nextID: 9002}
}

func (f *dnspodFake) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if r.Form.Get("login_token") != "42,secret-token" {
			writeJSONForTest(w, map[string]any{"status": map[string]any{"code": "8", "message": "Login token invalid"}})
			return
		}
		action := strings.TrimPrefix(r.URL.Path, "/")
		f.mu.Lock()
		defer f.mu.Unlock()
		switch action {
		case "Domain.List":
			writeJSONForTest(w, map[string]any{
				"status":  map[string]any{"code": "1", "message": "Action completed successful"},
				"info":    map[string]any{"domain_total": 1},
				"domains": []map[string]any{{"id": 123, "name": "example.com"}},
			})
		case "Record.List":
			var out []map[string]string
			for _, rec := range f.records {
				out = append(out, rec)
			}
			writeJSONForTest(w, map[string]any{
				"status":  map[string]any{"code": "1", "message": "Action completed successful"},
				"records": out,
			})
		case "Record.Create":
			key := r.Form.Get("sub_domain") + "|" + r.Form.Get("record_type")
			id := f.nextID
			f.nextID++
			f.records[key] = map[string]string{"id": strconv.Itoa(id), "name": r.Form.Get("sub_domain"), "type": r.Form.Get("record_type"), "value": r.Form.Get("value"), "ttl": r.Form.Get("ttl")}
			writeJSONForTest(w, map[string]any{"status": map[string]any{"code": "1", "message": "Action completed successful"}})
		case "Record.Modify":
			key := r.Form.Get("sub_domain") + "|" + r.Form.Get("record_type")
			if rec, ok := f.records[key]; ok {
				rec["value"] = r.Form.Get("value")
				rec["ttl"] = r.Form.Get("ttl")
			}
			writeJSONForTest(w, map[string]any{"status": map[string]any{"code": "1", "message": "Action completed successful"}})
		default:
			t.Errorf("unexpected dnspod action %s", action)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func writeJSONForTest(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func TestDNSPodProviderLifecycle(t *testing.T) {
	fake := newDNSPodFake()
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	p := &dnspodProvider{baseURL: srv.URL, http: srv.Client()}
	creds := map[string]string{"token_id": "42", "token": "secret-token"}
	ctx := context.Background()

	summary, err := p.Validate(ctx, creds)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "example.com") {
		t.Fatalf("summary = %q", summary)
	}
	zone, err := p.ResolveZone(ctx, creds, "hk.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if zone.ID != "123" || zone.Name != "example.com" {
		t.Fatalf("zone = %+v", zone)
	}
	changed, err := p.SyncRecord(ctx, creds, zone, "hk.example.com", "A", "2.2.2.2", 600, false)
	if err != nil || !changed {
		t.Fatalf("sync existing: changed=%v err=%v", changed, err)
	}
	changed, err = p.SyncRecord(ctx, creds, zone, "hk.example.com", "A", "2.2.2.2", 600, false)
	if err != nil || changed {
		t.Fatalf("sync unchanged: changed=%v err=%v", changed, err)
	}
	changed, err = p.SyncRecord(ctx, creds, zone, "sg.example.com", "A", "3.3.3.3", 600, false)
	if err != nil || !changed {
		t.Fatalf("sync create: changed=%v err=%v", changed, err)
	}
	if _, err := p.Validate(ctx, map[string]string{"token_id": "42", "token": "wrong"}); err == nil {
		t.Fatal("expected auth failure")
	}
}

// --- Aliyun fake ---

type aliyunFake struct {
	mu      sync.Mutex
	records map[string]map[string]any // key: rr|type
	nextID  int
}

func newAliyunFake() *aliyunFake {
	return &aliyunFake{records: map[string]map[string]any{
		"hk|A": {"RecordId": "7001", "RR": "hk", "Type": "A", "Value": "1.1.1.1", "TTL": 600},
	}, nextID: 7002}
}

func (f *aliyunFake) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("Signature") == "" || q.Get("AccessKeyId") != "ak-id" {
			w.WriteHeader(http.StatusForbidden)
			writeJSONForTest(w, map[string]any{"Code": "SignatureDoesNotMatch", "Message": "bad signature"})
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch q.Get("Action") {
		case "DescribeDomains":
			writeJSONForTest(w, map[string]any{
				"TotalCount": 1,
				"Domains":    map[string]any{"Domain": []map[string]any{{"DomainId": "2001", "DomainName": "example.com"}}},
			})
		case "DescribeDomainRecords":
			var out []map[string]any
			for _, rec := range f.records {
				if rec["Type"] == q.Get("TypeKeyWord") {
					out = append(out, rec)
				}
			}
			writeJSONForTest(w, map[string]any{"DomainRecords": map[string]any{"Record": out}})
		case "AddDomainRecord":
			key := q.Get("RR") + "|" + q.Get("Type")
			id := f.nextID
			f.nextID++
			ttl, _ := json.Number(q.Get("TTL")).Int64()
			f.records[key] = map[string]any{"RecordId": strconv.Itoa(id), "RR": q.Get("RR"), "Type": q.Get("Type"), "Value": q.Get("Value"), "TTL": int(ttl)}
			writeJSONForTest(w, map[string]any{"RecordId": strconv.Itoa(id)})
		case "UpdateDomainRecord":
			key := q.Get("RR") + "|" + q.Get("Type")
			if rec, ok := f.records[key]; ok {
				rec["Value"] = q.Get("Value")
				ttl, _ := json.Number(q.Get("TTL")).Int64()
				rec["TTL"] = int(ttl)
			}
			writeJSONForTest(w, map[string]any{"RecordId": q.Get("RecordId")})
		default:
			t.Errorf("unexpected aliyun action %s", q.Get("Action"))
			w.WriteHeader(http.StatusBadRequest)
		}
	}
}

func TestAliyunProviderLifecycle(t *testing.T) {
	fake := newAliyunFake()
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	p := &aliyunProvider{baseURL: srv.URL, http: srv.Client()}
	creds := map[string]string{"access_key_id": "ak-id", "access_key_secret": "ak-secret"}
	ctx := context.Background()

	summary, err := p.Validate(ctx, creds)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "example.com") {
		t.Fatalf("summary = %q", summary)
	}
	zone, err := p.ResolveZone(ctx, creds, "hk.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if zone.ID != "2001" || zone.Name != "example.com" {
		t.Fatalf("zone = %+v", zone)
	}
	changed, err := p.SyncRecord(ctx, creds, zone, "hk.example.com", "A", "2.2.2.2", 600, false)
	if err != nil || !changed {
		t.Fatalf("sync existing: changed=%v err=%v", changed, err)
	}
	changed, err = p.SyncRecord(ctx, creds, zone, "hk.example.com", "A", "2.2.2.2", 600, false)
	if err != nil || changed {
		t.Fatalf("sync unchanged: changed=%v err=%v", changed, err)
	}
	changed, err = p.SyncRecord(ctx, creds, zone, "sg.example.com", "A", "3.3.3.3", 600, false)
	if err != nil || !changed {
		t.Fatalf("sync create: changed=%v err=%v", changed, err)
	}
}

// --- Huawei fake ---

type huaweiFake struct {
	mu      sync.Mutex
	records map[string]huaweiRecordset
	nextID  int
}

func newHuaweiFake() *huaweiFake {
	return &huaweiFake{records: map[string]huaweiRecordset{
		"hk.example.com.|A": {ID: "rs-1", Name: "hk.example.com.", Type: "A", TTL: 300, Records: []string{"1.1.1.1"}},
	}, nextID: 2}
}

func (f *huaweiFake) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "SDK-HMAC-SHA256 Access=hw-ak,") {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSONForTest(w, map[string]any{"error_code": "DNS.0005", "error_msg": "bad auth"})
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		path := r.URL.Path
		switch {
		case path == "/v2/zones" || path == "/v2/zones/":
			writeJSONForTest(w, map[string]any{
				"zones":    []map[string]any{{"id": "zone-1", "name": "example.com."}},
				"metadata": map[string]any{"total_count": 1},
			})
		case strings.HasSuffix(path, "/recordsets") || strings.HasSuffix(path, "/recordsets/"):
			if r.Method == http.MethodGet {
				name := r.URL.Query().Get("name")
				var out []huaweiRecordset
				for _, rec := range f.records {
					if rec.Name == name {
						out = append(out, rec)
					}
				}
				writeJSONForTest(w, map[string]any{"recordsets": out})
				return
			}
			var body struct {
				Name    string   `json:"name"`
				Type    string   `json:"type"`
				TTL     int      `json:"ttl"`
				Records []string `json:"records"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			key := body.Name + "|" + body.Type
			id := "rs-" + strconv.Itoa(f.nextID)
			f.nextID++
			f.records[key] = huaweiRecordset{ID: id, Name: body.Name, Type: body.Type, TTL: body.TTL, Records: body.Records}
			writeJSONForTest(w, map[string]any{"id": id})
		case strings.Contains(path, "/recordsets/"):
			var body struct {
				Name    string   `json:"name"`
				Type    string   `json:"type"`
				TTL     int      `json:"ttl"`
				Records []string `json:"records"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			key := body.Name + "|" + body.Type
			if rec, ok := f.records[key]; ok {
				rec.TTL = body.TTL
				rec.Records = body.Records
				f.records[key] = rec
			}
			writeJSONForTest(w, map[string]any{"id": "rs-1"})
		default:
			t.Errorf("unexpected huawei path %s %s", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func TestHuaweiProviderLifecycle(t *testing.T) {
	fake := newHuaweiFake()
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	p := &huaweiProvider{baseTemplate: srv.URL, http: srv.Client()}
	creds := map[string]string{"access_key_id": "hw-ak", "secret_access_key": "hw-sk"}
	ctx := context.Background()

	summary, err := p.Validate(ctx, creds)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "example.com") {
		t.Fatalf("summary = %q", summary)
	}
	zone, err := p.ResolveZone(ctx, creds, "hk.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if zone.ID != "zone-1" || zone.Name != "example.com" {
		t.Fatalf("zone = %+v", zone)
	}
	changed, err := p.SyncRecord(ctx, creds, zone, "hk.example.com", "A", "2.2.2.2", 300, false)
	if err != nil || !changed {
		t.Fatalf("sync existing: changed=%v err=%v", changed, err)
	}
	changed, err = p.SyncRecord(ctx, creds, zone, "hk.example.com", "A", "2.2.2.2", 300, false)
	if err != nil || changed {
		t.Fatalf("sync unchanged: changed=%v err=%v", changed, err)
	}
	changed, err = p.SyncRecord(ctx, creds, zone, "sg.example.com", "A", "3.3.3.3", 300, false)
	if err != nil || !changed {
		t.Fatalf("sync create: changed=%v err=%v", changed, err)
	}
}

// --- Cloudflare provider adapter ---

func TestCloudflareProviderAdapter(t *testing.T) {
	var current map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cf-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/zones":
			writeJSONForTest(w, map[string]any{
				"success":     true,
				"result":      []map[string]any{{"id": "z-1", "name": "example.com"}},
				"result_info": map[string]any{"total_count": 1},
			})
		case strings.HasPrefix(r.URL.Path, "/zones/z-1/dns_records"):
			if r.Method == http.MethodGet {
				var list []any
				if current != nil {
					list = append(list, current)
				}
				writeJSONForTest(w, map[string]any{"success": true, "result": list})
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"] = "rec-1"
			current = body
			writeJSONForTest(w, map[string]any{"success": true, "result": current})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	p := &cloudflareProvider{client: NewCloudflareClient(WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))}
	creds := map[string]string{"api_token": "cf-token"}
	ctx := context.Background()

	summary, err := p.Validate(ctx, creds)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "example.com") {
		t.Fatalf("summary = %q", summary)
	}
	zone, err := p.ResolveZone(ctx, creds, "hk.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if zone.ID != "z-1" {
		t.Fatalf("zone = %+v", zone)
	}
	changed, err := p.SyncRecord(ctx, creds, zone, "hk.example.com", "A", "2.2.2.2", 60, false)
	if err != nil || !changed {
		t.Fatalf("sync create: changed=%v err=%v", changed, err)
	}
	changed, err = p.SyncRecord(ctx, creds, zone, "hk.example.com", "A", "2.2.2.2", 60, false)
	if err != nil || changed {
		t.Fatalf("sync unchanged: changed=%v err=%v", changed, err)
	}
}
