package extensions

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/ddns"
	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

// TestDDNSAccountBackedSyncViaDNSPod drives a full sync through a provider
// account: instance Running with an IP, record bound to a DNSPod account,
// zone auto-resolved and cached, record value updated at the fake provider.
func TestDDNSAccountBackedSyncViaDNSPod(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	if err := st.Setup(ctx, domain.Config{
		AdminPassword:    "Strong-Password-42!",
		TrafficThreshold: 95,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      600,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-1", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-hk-1", MaxTraffic: 200, SiteType: "china", Remark: "HK-1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	accts, _ := st.ListAccounts(ctx)
	acctID := accts[0].ID
	if err := st.UpdateRuntimeWithIPs(ctx, acctID, 12.5, domain.StatusRunning, "9.9.9.9", "", time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	current := "1.1.1.1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if r.Form.Get("login_token") != "42,secret-token" {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": map[string]any{"code": "8", "message": "Login token invalid"}})
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case "Domain.List":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":  map[string]any{"code": "1", "message": "ok"},
				"info":    map[string]any{"domain_total": 1},
				"domains": []map[string]any{{"id": 123, "name": "example.com"}},
			})
		case "Record.List":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":  map[string]any{"code": "1", "message": "ok"},
				"records": []map[string]any{{"id": 9001, "name": "hk", "type": "A", "value": current, "ttl": "600"}},
			})
		case "Record.Modify":
			current = r.Form.Get("value")
			_ = json.NewEncoder(w).Encode(map[string]any{"status": map[string]any{"code": "1", "message": "ok"}})
		default:
			t.Errorf("unexpected action %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	t.Setenv("CDT_DDNS_DNSPOD_BASE_URL", srv.URL)

	providerAccountID, err := st.SaveProviderAccount(ctx, ddns.ProviderAccount{
		Name: "DNSPod 主账号", Provider: "dnspod",
		Credentials: map[string]string{"token_id": "42", "token": "secret-token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	recordID, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "hk.example.com", RecordType: "A", TTL: 600, Enabled: true,
		AccountIDs: []int64{acctID}, ProviderAccountID: providerAccountID, Color: "#22c55e",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, "ext_enabled_ddns", "true"); err != nil {
		t.Fatal(err)
	}

	ext := NewDDNSExtension(st, slog.Default())
	changed, err := ext.SyncRecordByID(ctx, recordID)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("expected the first sync to change the record")
	}
	mu.Lock()
	gotIP := current
	mu.Unlock()
	if gotIP != "9.9.9.9" {
		t.Fatalf("provider value = %s, want instance IP 9.9.9.9", gotIP)
	}
	records, err := st.ListDDNSRecords(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].LastIP != "9.9.9.9" || records[0].ZoneID != "123" || records[0].ActiveAccountID != acctID {
		t.Fatalf("record state after sync: %+v", records)
	}
	// A second sync is a no-op.
	changed, err = ext.SyncRecordByID(ctx, recordID)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("second sync should report no change")
	}
}
