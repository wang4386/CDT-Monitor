package ddns

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSyncRecordCreatesPatchesSkipsAndValidatesTTL(t *testing.T) {
	var created, patched int
	current := map[string]any{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cf-test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case http.MethodGet:
			var list []any
			if len(current) > 0 {
				list = append(list, current)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": list})
		case http.MethodPost:
			created++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"] = "rec-1"
			current = body
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": current})
		case http.MethodPatch:
			patched++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"] = "rec-1"
			current = body
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": current})
		case http.MethodPut:
			t.Fatalf("expected PATCH rather than PUT when updating existing Cloudflare record")
		}
	}))
	defer srv.Close()

	client := NewCloudflareClient(WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))

	// Reject invalid TTL (2..59) and mismatched IP family before hitting API.
	if _, err := client.SyncRecord(context.Background(), "cf-test-token", "zone-1", "hk.example.com", "A", "1.2.3.4", 30, false); err == nil {
		t.Fatal("expected invalid ttl=30 error")
	}
	if _, err := client.SyncRecord(context.Background(), "cf-test-token", "zone-1", "hk.example.com", "AAAA", "1.2.3.4", 60, false); err == nil {
		t.Fatal("expected IP family mismatch error")
	}

	// 1. Creates new A record when none exists.
	changed, err := client.SyncRecord(context.Background(), "cf-test-token", "zone-1", "hk.example.com", "A", "1.2.3.4", 60, false)
	if err != nil || !changed || created != 1 {
		t.Fatalf("create failed: changed=%v err=%v created=%d", changed, err, created)
	}

	// 2. Skips update when IP, TTL, and Proxied are unchanged.
	changed, err = client.SyncRecord(context.Background(), "cf-test-token", "zone-1", "hk.example.com", "A", "1.2.3.4", 60, false)
	if err != nil || changed || patched != 0 {
		t.Fatalf("expected no-op: changed=%v err=%v patched=%d", changed, err, patched)
	}

	// 3. Patches record when IP changes (and accepts TTL=1 Auto).
	changed, err = client.SyncRecord(context.Background(), "cf-test-token", "zone-1", "hk.example.com", "A", "5.6.7.8", 1, false)
	if err != nil || !changed || patched != 1 {
		t.Fatalf("patch failed: changed=%v err=%v patched=%d", changed, err, patched)
	}
	if current["content"] != "5.6.7.8" || current["ttl"] != float64(1) {
		t.Fatalf("unexpected patched record: %#v", current)
	}

	// 4. Proxied records normalize TTL to 1 (Auto) and skip unchanged on second pass.
	changed, err = client.SyncRecord(context.Background(), "cf-test-token", "zone-1", "hk.example.com", "A", "5.6.7.8", 60, true)
	if err != nil || !changed || patched != 2 || current["ttl"] != float64(1) || current["proxied"] != true {
		t.Fatalf("proxied sync failed: changed=%v err=%v patched=%d current=%#v", changed, err, patched, current)
	}
	changed, err = client.SyncRecord(context.Background(), "cf-test-token", "zone-1", "hk.example.com", "A", "5.6.7.8", 60, true)
	if err != nil || changed || patched != 2 {
		t.Fatalf("expected proxied no-op when unchanged: changed=%v err=%v patched=%d", changed, err, patched)
	}
}

func TestSyncRecordRejectsAmbiguousMatches(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Fatalf("must not issue write (%s) on ambiguous DNS match", r.Method)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"result": []map[string]any{
				{"id": "rec-1", "type": "A", "name": "rr.example.com", "content": "1.1.1.1", "ttl": 60},
				{"id": "rec-2", "type": "A", "name": "rr.example.com", "content": "2.2.2.2", "ttl": 60},
			},
		})
	}))
	defer srv.Close()

	client := NewCloudflareClient(WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	if _, err := client.SyncRecord(context.Background(), "cf-test-token", "zone-1", "rr.example.com", "A", "3.3.3.3", 60, false); err == nil {
		t.Fatal("expected error on ambiguous multi-record DNS lookup")
	}
}

func TestProbeTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	if err := ProbeTCP(context.Background(), "127.0.0.1", port, time.Second); err != nil {
		t.Fatalf("expected open port to succeed, got %v", err)
	}

	ln.Close()
	if err := ProbeTCP(context.Background(), "127.0.0.1", port, 200*time.Millisecond); err == nil {
		t.Fatal("expected closed port to fail")
	}
}
