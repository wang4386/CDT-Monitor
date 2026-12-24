package store

import (
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

func storeProviderConfig(accounts ...domain.Account) domain.Config {
	return domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: accounts,
	}
}

// 老库（无 provider 列）升级后所有行必须默认为阿里云，不能丢历史。
func TestProviderColumnDefaultsToAliyun(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	if err = st.Setup(ctx, storeProviderConfig(domain.Account{
		AccessKeyID: "LTAI-LEGACY", AccessKeySecret: "sec", RegionID: "cn-hongkong", InstanceID: "i-hk", MaxTraffic: 200,
	})); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 1 || accounts[0].Provider != domain.ProviderAliyunCDT {
		t.Fatalf("legacy account provider = %q, want %q", accounts[0].Provider, domain.ProviderAliyunCDT)
	}
}

// 光帆账号必须带实例名称；缺了要在落库前拒绝。
func TestSaveAccountRequiresLightsailInstanceName(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	err = st.Setup(t.Context(), storeProviderConfig(domain.Account{
		Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", AccessKeySecret: "sec", RegionID: "us-east-1",
	}))
	if err == nil {
		t.Fatal("lightsail account without instance name must be rejected")
	}
}

// 厂商不支持的能力字段在落库时清归零：从阿里云改成光帆并保留 schedule_enabled 会被清掉。
func TestSaveAccountClampsUnsupportedCapabilities(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	if err = st.Setup(ctx, storeProviderConfig(domain.Account{
		AccessKeyID: "LTAI-1", AccessKeySecret: "sec", RegionID: "cn-hongkong", InstanceID: "i-hk", MaxTraffic: 200,
		ScheduleEnabled: true, ScheduleMode: "simple", StartTime: "08:00", StopTime: "23:30", StartCron: "0 8 * * *", StopCron: "0 23 * * *",
	})); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(ctx)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("accounts=%v err=%v", accounts, err)
	}
	keepAlive := true
	accounts[0].Provider = domain.ProviderAWSLightsail
	accounts[0].RegionID = "us-east-1"
	accounts[0].InstanceID = "web-1"
	accounts[0].ScheduleEnabled = true
	accounts[0].StartCron = "0 8 * * *"
	accounts[0].KeepAlive = &keepAlive
	accounts[0].ShutdownMode = "StopCharging"
	if err = st.SaveConfig(ctx, storeProviderConfig(accounts[0])); err != nil {
		t.Fatal(err)
	}
	loaded, err := st.GetAccount(ctx, accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Provider != domain.ProviderAWSLightsail {
		t.Fatalf("provider = %q", loaded.Provider)
	}
	if loaded.ScheduleEnabled {
		t.Fatal("lightsail must not keep schedule_enabled")
	}
	if loaded.StartCron != "" || loaded.StopCron != "" {
		t.Fatalf("lightsail must drop cron expressions: %q / %q", loaded.StartCron, loaded.StopCron)
	}
	if loaded.KeepAlive != nil {
		t.Fatal("lightsail must drop keep_alive")
	}
	if loaded.ShutdownMode != "" {
		t.Fatalf("lightsail must drop shutdown_mode, got %q", loaded.ShutdownMode)
	}
}

// 切厂商 / 改实例名会清掉旧流量与历史（配额主体已变）。
func TestProviderOrInstanceChangeClearsTrafficHistory(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func(*domain.Account)
	}{
		{"provider switch", func(a *domain.Account) {
			a.Provider = domain.ProviderAliyunCDT
			a.RegionID = "cn-hongkong"
			a.InstanceID = "i-hk"
		}},
		{"instance rename", func(a *domain.Account) {
			a.Provider = domain.ProviderAWSLightsail
			a.RegionID = "us-east-1"
			a.InstanceID = "web-2"
		}},
		{"region change", func(a *domain.Account) {
			a.Provider = domain.ProviderAWSLightsail
			a.RegionID = "us-west-2"
			a.InstanceID = "web-1"
		}},
		{"access key change", func(a *domain.Account) {
			a.AccessKeyID = "AKIA-OTHER"
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			ctx := t.Context()
			if err = st.Setup(ctx, storeProviderConfig(domain.Account{
				Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", AccessKeySecret: "sec",
				RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 953,
			})); err != nil {
				t.Fatal(err)
			}
			accounts, err := st.ListAccounts(ctx)
			if err != nil {
				t.Fatal(err)
			}
			id := accounts[0].ID
			if err = st.UpdateRuntimeWithIPs(ctx, id, 42.5, domain.StatusRunning, "203.0.113.1", "2001:db8::1", time.Now().UTC(), time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			if err = st.UpdateAccountRuntimeDerived(ctx, id, 953.674, true, 20, 22.5); err != nil {
				t.Fatal(err)
			}
			if _, err = st.SetAccountOSDetected(ctx, id, "debian"); err != nil {
				t.Fatal(err)
			}
			if err = st.MarkHourlyBackfilled(ctx, id, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			if _, err = st.AddTrafficStatsForAccount(ctx, id, "AKIA", "us-east-1", "web-1", 42.5, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			tt.mutate(&accounts[0])
			if err = st.SaveConfig(ctx, storeProviderConfig(accounts[0])); err != nil {
				t.Fatal(err)
			}
			loaded, err := st.GetAccount(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.TrafficUsed != 0 || !loaded.UpdatedAt.IsZero() {
				t.Fatalf("traffic must reset when quota scope changes: used=%v updated=%v", loaded.TrafficUsed, loaded.UpdatedAt)
			}
			if loaded.PublicIP != "" || loaded.PublicIPv6 != "" || loaded.StaticIP || loaded.AutoQuota != 0 || loaded.OSDetected != "" {
				t.Fatalf("machine identity fields must reset when scope changes: %+v", loaded)
			}
			if need, err := st.ShouldBackfillHourly(ctx, id, time.Now().UTC()); err != nil || !need {
				t.Fatalf("last_hourly_at must reset when quota scope changes: need=%v err=%v", need, err)
			}
			history, err := st.History(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if len(history.Daily) != 0 || len(history.Hourly) != 0 {
				t.Fatalf("history must be purged when quota scope changes: %+v", history)
			}
		})
	}
}

// 同 AK 的两台光帆实例必须各自独立：改其中一台不得清掉另一台的历史。
func TestTwoLightsailInstancesKeepSeparateHistory(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	if err = st.Setup(ctx, storeProviderConfig(
		domain.Account{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", AccessKeySecret: "sec", RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 953},
		domain.Account{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", AccessKeySecret: "sec", RegionID: "us-east-1", InstanceID: "web-2", MaxTraffic: 953},
	)); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 {
		t.Fatalf("accounts = %d, want 2", len(accounts))
	}
	now := time.Now().UTC()
	for _, account := range accounts {
		if err = st.UpdateRuntime(ctx, account.ID, 10, domain.StatusRunning, now); err != nil {
			t.Fatal(err)
		}
	}
	// 只改第二台的实例名：第一台必须保留流量。
	accounts[1].InstanceID = "web-3"
	if err = st.SaveConfig(ctx, storeProviderConfig(accounts...)); err != nil {
		t.Fatal(err)
	}
	first, err := st.GetAccount(ctx, accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.TrafficUsed != 10 {
		t.Fatalf("unrelated instance traffic was reset: %v", first.TrafficUsed)
	}
	second, err := st.GetAccount(ctx, accounts[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	if second.TrafficUsed != 0 {
		t.Fatalf("changed instance traffic should reset, got %v", second.TrafficUsed)
	}
}

// ReplaceHistoryForAccount 写入累计序列并按 (account_id, recorded_at) 覆盖。
func TestReplaceHistoryForAccount(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	if err = st.Setup(ctx, storeProviderConfig(domain.Account{
		Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", AccessKeySecret: "sec",
		RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 953,
	})); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := accounts[0].ID
	daily := []domain.TrafficPoint{
		{At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Traffic: 1},
		{At: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Traffic: 3},
	}
	if err = st.ReplaceHistoryForAccount(ctx, id, daily, nil); err != nil {
		t.Fatal(err)
	}
	// 再写一次：同一时间点必须被覆盖而不是累加。
	daily[1].Traffic = 5
	if err = st.ReplaceHistoryForAccount(ctx, id, daily, nil); err != nil {
		t.Fatal(err)
	}
	history, err := st.History(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Daily) != 2 {
		t.Fatalf("daily points = %d, want 2", len(history.Daily))
	}
	if history.Daily[1].Traffic != 5 {
		t.Fatalf("second point = %v, want 5 (overwrite, not append)", history.Daily[1].Traffic)
	}
}

// UpdateAccountRuntimeDerived 持久化派生字段（额度、静态 IP、入/出向）。
func TestUpdateAccountRuntimeDerivedPersists(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	if err = st.Setup(ctx, storeProviderConfig(domain.Account{
		Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", AccessKeySecret: "sec",
		RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 0,
	})); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = st.UpdateAccountRuntimeDerived(ctx, accounts[0].ID, 953.674, true, 60, 40); err != nil {
		t.Fatal(err)
	}
	loaded, err := st.GetAccount(ctx, accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AutoQuota != 953.674 || !loaded.StaticIP || loaded.TrafficIn != 60 || loaded.TrafficOut != 40 {
		t.Fatalf("derived fields not persisted: %+v", loaded)
	}
}

// 小时回填的触发条件：首次为真，1 小时内不再重复拉取，跨过整点 1 小时后再拉。
func TestHourlyBackfillGapTracking(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	if err = st.Setup(ctx, storeProviderConfig(domain.Account{
		Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", AccessKeySecret: "sec",
		RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 953,
	})); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := accounts[0].ID
	base := time.Date(2026, 2, 10, 12, 30, 0, 0, time.UTC)

	// 从未回填 → 需要拉。
	if need, err := st.ShouldBackfillHourly(ctx, id, base); err != nil || !need {
		t.Fatalf("first run: need=%v err=%v, want true", need, err)
	}
	if err = st.MarkHourlyBackfilled(ctx, id, base); err != nil {
		t.Fatal(err)
	}
	// 同一小时内 → 不再拉。
	if need, err := st.ShouldBackfillHourly(ctx, id, base.Add(10*time.Minute)); err != nil || need {
		t.Fatalf("same hour: need=%v err=%v, want false", need, err)
	}
	// 跨到下一整点 → 距上次整点正好 1 小时，不拉（阈值是严格大于 1 小时）。
	if need, err := st.ShouldBackfillHourly(ctx, id, base.Add(35*time.Minute)); err != nil || need {
		t.Fatalf("next hour boundary: need=%v err=%v, want false", need, err)
	}
	// 再下一个整点（间隔 2 小时）→ 拉。
	if need, err := st.ShouldBackfillHourly(ctx, id, base.Add(95*time.Minute)); err != nil || !need {
		t.Fatalf("two hours later: need=%v err=%v, want true", need, err)
	}
}

// AddTrafficHourlyForAccount 只写小时桶，不得碰日桶（日桶由 UTC 账本负责）。
func TestAddTrafficHourlyOnlyLeavesDailyUntouched(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	if err = st.Setup(ctx, storeProviderConfig(domain.Account{
		Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", AccessKeySecret: "sec",
		RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 953,
	})); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := accounts[0].ID
	now := time.Date(2026, 2, 10, 12, 30, 0, 0, time.UTC)
	// 先由账本写一个 UTC 日桶点。
	ledger := []domain.TrafficPoint{{At: time.Date(2026, 2, 10, 0, 0, 0, 0, time.UTC), Traffic: 42.5}}
	if err = st.ReplaceHistoryForAccount(ctx, id, ledger, nil); err != nil {
		t.Fatal(err)
	}
	// 再写小时桶：日桶必须保持账本那一行，不能被配置时区的键多插一条。
	if _, err = st.AddTrafficHourlyForAccount(ctx, id, "AKIA", "us-east-1", "web-1", 42.5, now); err != nil {
		t.Fatal(err)
	}
	history, err := st.History(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Daily) != 1 {
		t.Fatalf("daily points = %d, want 1 (ledger day only)", len(history.Daily))
	}
	if history.Daily[0].At.UTC() != time.Date(2026, 2, 10, 0, 0, 0, 0, time.UTC) {
		t.Fatalf("daily point at %v, want UTC day boundary", history.Daily[0].At)
	}
	if len(history.Hourly) != 1 {
		t.Fatalf("hourly points = %d, want 1", len(history.Hourly))
	}
}

// DailyDayKeys 返回本月已落账的 UTC 日键，供防退化校验使用。
func TestDailyDayKeysReturnsUTCDays(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	if err = st.Setup(ctx, storeProviderConfig(domain.Account{
		Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", AccessKeySecret: "sec",
		RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 953,
	})); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := accounts[0].ID
	daily := []domain.TrafficPoint{
		{At: time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC), Traffic: 1},
		{At: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), Traffic: 2},
		{At: time.Date(2026, 2, 2, 0, 0, 0, 0, time.UTC), Traffic: 3},
	}
	if err = st.ReplaceHistoryForAccount(ctx, id, daily, nil); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	keys, err := st.DailyDayKeys(ctx, id, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 {
		t.Fatalf("keys = %d, want 2 (Feb 1 and Feb 2 only)", len(keys))
	}
	if !keys[time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC).Unix()] {
		t.Fatal("Feb 1 missing")
	}
	if keys[time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC).Unix()] {
		t.Fatal("Jan 31 must be excluded by the month range")
	}
}

// 能力清零只影响不支持的厂商：阿里云的定时/保活/停机方式必须原样保留。
func TestSaveAccountKeepsAliyunCapabilitiesUntouched(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	keepAlive := true
	if err = st.Setup(ctx, storeProviderConfig(domain.Account{
		Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI-1", AccessKeySecret: "sec",
		RegionID: "cn-hongkong", InstanceID: "i-hk", MaxTraffic: 200,
		ScheduleEnabled: true, ScheduleMode: "advanced", StartCron: "0 8 * * *", StopCron: "0 23 * * *",
		KeepAlive: &keepAlive, ShutdownMode: "StopCharging",
	})); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(ctx)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("accounts=%v err=%v", accounts, err)
	}
	loaded, err := st.GetAccount(ctx, accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.ScheduleEnabled || loaded.StartCron != "0 8 * * *" || loaded.StopCron != "0 23 * * *" {
		t.Fatalf("aliyun schedule was stripped: %+v", loaded)
	}
	if loaded.KeepAlive == nil || !*loaded.KeepAlive {
		t.Fatal("aliyun keep_alive was stripped")
	}
	if loaded.ShutdownMode != "StopCharging" {
		t.Fatalf("aliyun shutdown_mode = %q, want StopCharging", loaded.ShutdownMode)
	}
}
