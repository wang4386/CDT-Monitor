package store

import (
	"strings"
	"testing"

	"github.com/wang4386/CDT-Monitor/internal/ddns"
	"github.com/wang4386/CDT-Monitor/internal/domain"
)

func setupStoreWithInstance(t *testing.T) (*Store, int64) {
	t.Helper()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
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
	return st, accts[0].ID
}

func TestProviderAccountLifecycle(t *testing.T) {
	st, _ := setupStoreWithInstance(t)
	ctx := t.Context()

	id, err := st.SaveProviderAccount(ctx, ddns.ProviderAccount{
		Name:     "我的 DNSPod",
		Provider: "dnspod",
		Credentials: map[string]string{
			"token_id": "42",
			"token":    "secret-token",
			"bogus":    "dropped",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	acct, err := st.GetProviderAccount(ctx, id, true)
	if err != nil {
		t.Fatal(err)
	}
	if acct.Credentials["token"] != "secret-token" || acct.Credentials["bogus"] != "" {
		t.Fatalf("credentials not filtered/merged correctly: %v", acct.Credentials)
	}
	// Public listing never carries secrets but reports what is configured.
	public, err := st.ListProviderAccounts(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(public) != 1 || public[0].Credentials != nil || !public[0].CredentialsConfigured["token"] {
		t.Fatalf("public listing leaked or lost state: %+v", public)
	}
	// Blank secret keeps the stored value; a filled one rotates it.
	if _, err := st.SaveProviderAccount(ctx, ddns.ProviderAccount{ID: id, Name: "我的 DNSPod", Provider: "dnspod", Credentials: map[string]string{"token": ""}}); err != nil {
		t.Fatal(err)
	}
	acct, _ = st.GetProviderAccount(ctx, id, true)
	if acct.Credentials["token"] != "secret-token" {
		t.Fatalf("blank update wiped the token: %v", acct.Credentials)
	}
	if _, err := st.SaveProviderAccount(ctx, ddns.ProviderAccount{ID: id, Name: "我的 DNSPod", Provider: "dnspod", Credentials: map[string]string{"token": "rotated"}}); err != nil {
		t.Fatal(err)
	}
	acct, _ = st.GetProviderAccount(ctx, id, true)
	if acct.Credentials["token"] != "rotated" {
		t.Fatalf("rotation failed: %v", acct.Credentials)
	}
	// Missing required credential is rejected.
	if _, err := st.SaveProviderAccount(ctx, ddns.ProviderAccount{Name: "bad", Provider: "aliyun", Credentials: map[string]string{"access_key_id": "x"}}); err == nil || !strings.Contains(err.Error(), "AccessKey Secret") {
		t.Fatalf("expected missing-secret error, got %v", err)
	}
	// Unknown provider is rejected.
	if _, err := st.SaveProviderAccount(ctx, ddns.ProviderAccount{Name: "bad", Provider: "route53", Credentials: map[string]string{}}); err == nil {
		t.Fatal("expected unknown provider error")
	}
}

func TestProviderAccountRecordBinding(t *testing.T) {
	st, instanceID := setupStoreWithInstance(t)
	ctx := t.Context()

	mkAccount := func(name string) int64 {
		id, err := st.SaveProviderAccount(ctx, ddns.ProviderAccount{
			Name: name, Provider: "cloudflare",
			Credentials: map[string]string{"api_token": "tok-" + name},
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	acctA := mkAccount("A")
	acctB := mkAccount("B")

	// Account-backed records need no Cloudflare token anywhere and may leave
	// the zone empty (resolved at sync time).
	recID, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "hk.example.com", RecordType: "A", TTL: 60, Enabled: true,
		AccountIDs: []int64{instanceID}, ProviderAccountID: acctA, Color: "#3b82f6",
	})
	if err != nil {
		t.Fatal(err)
	}
	records, err := st.ListDDNSRecords(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Provider != "cloudflare" || records[0].Color != "#3b82f6" {
		t.Fatalf("record did not round-trip provider/color: %+v", records)
	}
	// The same FQDN may live on another provider account, but not twice on
	// the same one.
	if _, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "hk.example.com", RecordType: "A", TTL: 60, Enabled: true,
		AccountIDs: []int64{instanceID}, ProviderAccountID: acctB,
	}); err != nil {
		t.Fatalf("same fqdn on another account should be allowed: %v", err)
	}
	if _, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "hk.example.com", RecordType: "A", TTL: 60, Enabled: true,
		AccountIDs: []int64{instanceID}, ProviderAccountID: acctA,
	}); err == nil {
		t.Fatal("duplicate on the same account should be rejected")
	}
	// Deleting an in-use account is refused; deleting the record frees it.
	if err := st.DeleteProviderAccount(ctx, acctA); err == nil {
		t.Fatal("expected in-use delete refusal")
	}
	if err := st.DeleteDDNSRecord(ctx, recID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteProviderAccount(ctx, acctA); err != nil {
		t.Fatal(err)
	}
	// Invalid color is rejected.
	if _, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "x.example.com", ZoneID: "z", RecordType: "A", TTL: 60, Enabled: false,
		AccountIDs: []int64{instanceID}, Color: "blue",
	}); err == nil {
		t.Fatal("expected color validation error")
	}
}
