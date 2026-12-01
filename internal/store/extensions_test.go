package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/ddns"
	"github.com/wang4386/CDT-Monitor/internal/domain"
)

func TestSaveConfigDoesNotRollBackNewerRuntimePublicIP(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	if err := st.Setup(ctx, domain.Config{
		AdminPassword:    "Strong-Password-42!",
		TrafficThreshold: 95,
		ShutdownMode:     "KeepCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      600,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAItest", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-test", MaxTraffic: 200, SiteType: "china"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Browser loads older config snapshot (T1: 192.0.2.1).
	t1 := time.Now().UTC().Add(-2 * time.Minute)
	accts, _ := st.ListAccounts(ctx)
	_ = st.UpdateRuntimeWithIPs(ctx, accts[0].ID, 1.0, domain.StatusRunning, "192.0.2.1", "", t1, t1)
	staleCfg, err := st.GetConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Background engine observes newer IP (T2: 198.51.100.2).
	t2 := time.Now().UTC()
	if err := st.UpdateRuntimeWithIPs(ctx, accts[0].ID, 1.2, domain.StatusRunning, "198.51.100.2", "", t2, t2); err != nil {
		t.Fatal(err)
	}

	// Admin saves unrelated setting using staleCfg -> must NOT roll back PublicIP to 192.0.2.1.
	staleCfg.TrafficThreshold = 90
	if err := st.SaveConfig(ctx, staleCfg); err != nil {
		t.Fatal(err)
	}
	latest, err := st.GetAccount(ctx, accts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.PublicIP != "198.51.100.2" {
		t.Fatalf("SaveConfig rolled back newer runtime PublicIP: got %q want 198.51.100.2", latest.PublicIP)
	}
}

func TestDefaultDDNSTokenAndPriorityAccountIDs(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	if err := st.Setup(ctx, domain.Config{
		AdminPassword:    "Strong-Password-42!",
		TrafficThreshold: 95,
		ShutdownMode:     "KeepCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      600,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-1", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-hk", MaxTraffic: 200, SiteType: "china"},
			{AccessKeyID: "LTAI-2", AccessKeySecret: "sec-2", RegionID: "ap-southeast-1", InstanceID: "i-sg", MaxTraffic: 200, SiteType: "china"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	accts, _ := st.ListAccounts(ctx)
	a1, a2 := accts[0].ID, accts[1].ID

	// 1. Without global token or per-record token, SaveDDNSRecord is rejected.
	if _, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "edge.example.com", ZoneID: "z1", RecordType: "A", TTL: 60, AccountIDs: []int64{a1, a2}, Enabled: true,
	}); err == nil {
		t.Fatal("expected error when neither global nor per-record token is set")
	}

	// 2. Save encrypted global token, verify HasDefaultDDNSToken/GetDefaultDDNSToken, then save record without per-record token.
	if err := st.SetDefaultDDNSToken(ctx, "global-cf-token"); err != nil {
		t.Fatal(err)
	}
	has, err := st.HasDefaultDDNSToken(ctx)
	if err != nil || !has {
		t.Fatalf("expected HasDefaultDDNSToken=true, got has=%v err=%v", has, err)
	}
	gotTok, err := st.GetDefaultDDNSToken(ctx)
	if err != nil || gotTok != "global-cf-token" {
		t.Fatalf("GetDefaultDDNSToken got %q err=%v", gotTok, err)
	}

	recID, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "edge.example.com", ZoneID: "z1", RecordType: "A", TTL: 60,
		AccountIDs: []int64{a1, a2, a1}, Enabled: true,
	})
	if err != nil {
		t.Fatalf("SaveDDNSRecord with global token failed: %v", err)
	}
	list, err := st.ListDDNSRecords(ctx, true)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListDDNSRecords failed: %v len=%d", err, len(list))
	}
	if !reflect.DeepEqual(list[0].AccountIDs, []int64{a1, a2}) || list[0].AccountID != a1 {
		t.Fatalf("expected deduplicated AccountIDs [%d %d] and AccountID %d, got %+v", a1, a2, a1, list[0])
	}

	// 3. Clear global token.
	if err := st.SetDefaultDDNSToken(ctx, ""); err != nil {
		t.Fatal(err)
	}
	hasAfter, _ := st.HasDefaultDDNSToken(ctx)
	tokAfter, _ := st.GetDefaultDDNSToken(ctx)
	if hasAfter || tokAfter != "" {
		t.Fatalf("expected cleared global token, got has=%v tok=%q", hasAfter, tokAfter)
	}
	_ = recID
}
