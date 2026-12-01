package store

import (
	"context"
	"testing"
	"time"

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
