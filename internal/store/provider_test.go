package store

import (
	"errors"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/ddns"
	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/provider"
)

func enableLightsailSetting(t *testing.T, st *Store) {
	t.Helper()
	if err := st.SetSetting(t.Context(), provider.ExtensionSettingKey(domain.ProviderAWSLightsail), "true"); err != nil {
		t.Fatal(err)
	}
}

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
	ctx := t.Context()
	enableLightsailSetting(t, st)
	err = st.Setup(ctx, storeProviderConfig(domain.Account{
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
	enableLightsailSetting(t, st)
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
	accounts[0].AccessKeySecret = "aws-sec"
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
			a.AccessKeySecret = "aliyun-sec"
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
			enableLightsailSetting(t, st)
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
			if _, err = st.UpdateAccountRuntimeDerived(ctx, id, domain.ProviderAWSLightsail, "AKIA", "us-east-1", "web-1", 953.674, true, 20, 22.5, "nano_3_0"); err != nil {
				t.Fatal(err)
			}
			if _, err = st.SetAccountOSDetected(ctx, id, "debian"); err != nil {
				t.Fatal(err)
			}
			if _, err = st.MarkHourlyBackfilled(ctx, id, domain.ProviderAWSLightsail, "AKIA", "us-east-1", "web-1", time.Now().UTC()); err != nil {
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
			if loaded.PublicIP != "" || loaded.PublicIPv6 != "" || loaded.StaticIP || loaded.AutoQuota != 0 || loaded.BundleID != "" || loaded.OSDetected != "" {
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
	enableLightsailSetting(t, st)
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
	enableLightsailSetting(t, st)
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
	if wrote, err := st.ReplaceHistoryForAccount(ctx, id, domain.ProviderAWSLightsail, "AKIA", "us-east-1", "web-1", daily, nil); err != nil || !wrote {
		t.Fatalf("ReplaceHistoryForAccount wrote=%v err=%v", wrote, err)
	}
	// 再写一次：同一时间点必须被覆盖而不是累加。
	daily[1].Traffic = 5
	if wrote, err := st.ReplaceHistoryForAccount(ctx, id, domain.ProviderAWSLightsail, "AKIA", "us-east-1", "web-1", daily, nil); err != nil || !wrote {
		t.Fatalf("ReplaceHistoryForAccount overwrite wrote=%v err=%v", wrote, err)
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
	enableLightsailSetting(t, st)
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
	if wrote, err := st.UpdateAccountRuntimeDerived(ctx, accounts[0].ID, domain.ProviderAWSLightsail, "AKIA", "us-east-1", "web-1", 953.674, true, 60, 40, "nano_3_0"); err != nil || !wrote {
		t.Fatalf("UpdateAccountRuntimeDerived wrote=%v err=%v", wrote, err)
	}
	loaded, err := st.GetAccount(ctx, accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AutoQuota != 953.674 || !loaded.StaticIP || loaded.TrafficIn != 60 || loaded.TrafficOut != 40 || loaded.BundleID != "nano_3_0" {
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
	enableLightsailSetting(t, st)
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
	if wrote, err := st.MarkHourlyBackfilled(ctx, id, domain.ProviderAWSLightsail, "AKIA", "us-east-1", "web-1", base); err != nil || !wrote {
		t.Fatalf("MarkHourlyBackfilled wrote=%v err=%v", wrote, err)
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
	enableLightsailSetting(t, st)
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
	if wrote, err := st.ReplaceHistoryForAccount(ctx, id, domain.ProviderAWSLightsail, "AKIA", "us-east-1", "web-1", ledger, nil); err != nil || !wrote {
		t.Fatalf("ReplaceHistoryForAccount wrote=%v err=%v", wrote, err)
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
	enableLightsailSetting(t, st)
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
	if wrote, err := st.ReplaceHistoryForAccount(ctx, id, domain.ProviderAWSLightsail, "AKIA", "us-east-1", "web-1", daily, nil); err != nil || !wrote {
		t.Fatalf("ReplaceHistoryForAccount wrote=%v err=%v", wrote, err)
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

func TestSaveAccountsDisabledGuardMatrixAndPlainAKIsolation(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()

	// 先启用并写入 1 台阿里云 + 1 台同 AK 的光帆，再停用光帆。
	enableLightsailSetting(t, st)
	if err = st.Setup(ctx, storeProviderConfig(
		domain.Account{Provider: domain.ProviderAliyunCDT, AccessKeyID: "SHARED-AK", AccessKeySecret: "aliyun-old", RegionID: "cn-hongkong", InstanceID: "i-hk", MaxTraffic: 200},
		domain.Account{Provider: domain.ProviderAWSLightsail, AccessKeyID: "SHARED-AK", AccessKeySecret: "aws-old", RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 500},
	)); err != nil {
		t.Fatal(err)
	}
	if err = st.SetSetting(ctx, provider.ExtensionSettingKey(domain.ProviderAWSLightsail), "false"); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(ctx)
	if err != nil || len(accounts) != 2 {
		t.Fatalf("accounts=%v err=%v", accounts, err)
	}
	aliyunAcc, awsAcc := accounts[0], accounts[1]

	// 1) id=0 新增（即便复合键撞已有行）必须拒绝。
	dup := awsAcc
	dup.ID = 0
	if err = st.SaveConfig(ctx, storeProviderConfig(aliyunAcc, dup)); !errors.Is(err, provider.ErrDisabled) {
		t.Fatalf("id=0 composite collision err = %v, want ErrDisabled", err)
	}

	// 2) 改身份字段（AK / region / instance）必须拒绝。
	for _, mutate := range []func(*domain.Account){
		func(a *domain.Account) { a.AccessKeyID = "OTHER-AK" },
		func(a *domain.Account) { a.RegionID = "us-west-2" },
		func(a *domain.Account) { a.InstanceID = "web-2" },
	} {
		edited := awsAcc
		mutate(&edited)
		if err = st.SaveConfig(ctx, storeProviderConfig(aliyunAcc, edited)); !errors.Is(err, provider.ErrDisabled) {
			t.Fatalf("identity change err = %v, want ErrDisabled", err)
		}
	}

	// 3) 填新 Secret 必须拒绝。
	withSecret := awsAcc
	withSecret.AccessKeySecret = "aws-new"
	if err = st.SaveConfig(ctx, storeProviderConfig(aliyunAcc, withSecret)); !errors.Is(err, provider.ErrDisabled) {
		t.Fatalf("new secret err = %v, want ErrDisabled", err)
	}

	// 4) 从阿里云切入已停用光帆必须拒绝。
	switchIn := aliyunAcc
	switchIn.Provider = domain.ProviderAWSLightsail
	switchIn.RegionID = "us-east-1"
	switchIn.InstanceID = "web-new"
	switchIn.AccessKeySecret = "aws-new"
	if err = st.SaveConfig(ctx, storeProviderConfig(switchIn, awsAcc)); !errors.Is(err, provider.ErrDisabled) {
		t.Fatalf("switch-in err = %v, want ErrDisabled", err)
	}

	// 5) 放行 id>0 身份未变偏好修改，且同请求阿里云同 AK 带新 Secret 绝不能串写覆盖光帆 Secret！
	aliyunNewSecret := aliyunAcc
	aliyunNewSecret.AccessKeySecret = "aliyun-new"
	awsPref := awsAcc
	awsPref.Remark = "停用保留备注"
	awsPref.MaxTraffic = 800
	dr := false
	awsPref.DailyReport = &dr
	if err = st.SaveConfig(ctx, storeProviderConfig(aliyunNewSecret, awsPref)); err != nil {
		t.Fatalf("preference update with sibling same-AK aliyun secret failed: %v", err)
	}
	awsSec, err := st.AccountSecret(ctx, awsAcc.ID)
	if err != nil || awsSec != "aws-old" {
		t.Fatalf("plainAKSecret leaked across providers! aws secret = %q, err = %v", awsSec, err)
	}
	aliyunSec, err := st.AccountSecret(ctx, aliyunAcc.ID)
	if err != nil || aliyunSec != "aliyun-new" {
		t.Fatalf("aliyun secret = %q, err = %v", aliyunSec, err)
	}
	loadedAWS, _ := st.GetAccount(ctx, awsAcc.ID)
	if loadedAWS.Remark != "停用保留备注" || loadedAWS.MaxTraffic != 800 || loadedAWS.DailyReport == nil || *loadedAWS.DailyReport {
		t.Fatalf("preference edits did not persist: %+v", loadedAWS)
	}

	// 6) 切换云厂商（光帆 -> 阿里云）但 secret 为空必须拒绝，避免跨厂商沿用密钥。
	switchOutNoSec := awsAcc
	switchOutNoSec.Provider = domain.ProviderAliyunCDT
	switchOutNoSec.RegionID = "cn-hongkong"
	switchOutNoSec.InstanceID = "i-switched"
	switchOutNoSec.AccessKeySecret = ""
	if err = st.SaveConfig(ctx, storeProviderConfig(aliyunAcc, switchOutNoSec)); err == nil {
		t.Fatal("provider change with empty secret must be rejected")
	}

	// 7) 放行删除已停用光帆账号。
	if err = st.SaveConfig(ctx, storeProviderConfig(aliyunAcc)); err != nil {
		t.Fatalf("deleting disabled lightsail account failed: %v", err)
	}
	remaining, err := st.ListAccounts(ctx)
	if err != nil || len(remaining) != 1 || remaining[0].ID != aliyunAcc.ID {
		t.Fatalf("remaining accounts = %+v, err = %v", remaining, err)
	}
}

func TestIdentityGuardsAndProviderDBErrorPropagation(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	enableLightsailSetting(t, st)
	if err = st.Setup(ctx, storeProviderConfig(domain.Account{
		Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-1", AccessKeySecret: "sec",
		RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 500,
	})); err != nil {
		t.Fatal(err)
	}
	accounts, _ := st.ListAccounts(ctx)
	id := accounts[0].ID

	// 改配后，旧身份的所有写回方法必须返回 false 且零写入。
	accounts[0].InstanceID = "web-2"
	if err = st.SaveConfig(ctx, storeProviderConfig(accounts[0])); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.UpdatePublicIP(ctx, id, domain.ProviderAWSLightsail, "AKIA-1", "us-east-1", "web-1", "198.51.100.99", time.Now().UTC()); err != nil || ok {
		t.Fatalf("UpdatePublicIP stale guard = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := st.UpdateAccountRuntimeDerived(ctx, id, domain.ProviderAWSLightsail, "AKIA-1", "us-east-1", "web-1", 999, true, 10, 20, "micro_3_0"); err != nil || ok {
		t.Fatalf("UpdateAccountRuntimeDerived stale guard = (%v, %v), want (false, nil)", ok, err)
	}
	daily := []domain.TrafficPoint{{At: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), Traffic: 77}}
	if ok, err := st.ReplaceHistoryForAccount(ctx, id, domain.ProviderAWSLightsail, "AKIA-1", "us-east-1", "web-1", daily, nil); err != nil || ok {
		t.Fatalf("ReplaceHistoryForAccount stale guard = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := st.MarkHourlyBackfilled(ctx, id, domain.ProviderAWSLightsail, "AKIA-1", "us-east-1", "web-1", time.Now().UTC()); err != nil || ok {
		t.Fatalf("MarkHourlyBackfilled stale guard = (%v, %v), want (false, nil)", ok, err)
	}
	loaded, _ := st.GetAccount(ctx, id)
	if loaded.PublicIP != "" || loaded.AutoQuota != 0 || loaded.BundleID != "" || loaded.StaticIP || loaded.TrafficIn != 0 || loaded.TrafficOut != 0 {
		t.Fatalf("stale writes mutated account: %+v", loaded)
	}
	hist, _ := st.History(ctx, id)
	if len(hist.Daily) != 0 || len(hist.Hourly) != 0 {
		t.Fatalf("stale ReplaceHistoryForAccount wrote points: %+v", hist)
	}

	// settings 查询出错时 IsProviderEnabled 与 saveAccountsTx 必须向上报错，不得吞错当关闭。
	if _, err = st.db.ExecContext(ctx, `DROP TABLE settings`); err != nil {
		t.Fatal(err)
	}
	if _, err = st.IsProviderEnabled(ctx, domain.ProviderAWSLightsail); err == nil {
		t.Fatal("IsProviderEnabled swallowed DB error")
	}
	if err = st.SaveConfig(ctx, storeProviderConfig(accounts[0])); err == nil || errors.Is(err, provider.ErrDisabled) {
		t.Fatalf("SaveConfig should surface DB error instead of ErrDisabled, got %v", err)
	}
}

func TestRecoverInterruptedWorkThresholdAndMaxAttempts(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// attempts=1, max_attempts=1 且超 180s -> 标 failed 且 unique_key=NULL。
	// locked_at 距今 150s -> 仍在 180s 阈值内，保持 running。
	// attempts=0, max_attempts=3 且超 180s -> 标 queued。
	if _, err = st.db.Exec(`
INSERT INTO jobs(id,type,status,unique_key,attempts,max_attempts,available_at,locked_at,created_at,updated_at) VALUES
('rotate-stuck','rotate_ip','running','rotate_ip:1:active',1,1,unixepoch()-300,unixepoch()-300,unixepoch()-300,unixepoch()-300),
('within-180','rotate_ip','running','rotate_ip:2:active',1,1,unixepoch()-150,unixepoch()-150,unixepoch()-150,unixepoch()-150),
('retryable','monitor_account','running','monitor:1:x',0,3,unixepoch()-300,unixepoch()-300,unixepoch()-300,unixepoch()-300);
`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	check := func(id, wantStatus string, wantKeyNil bool) {
		t.Helper()
		var status string
		var key *string
		if err := st.db.QueryRow(`SELECT status, unique_key FROM jobs WHERE id=?`, id).Scan(&status, &key); err != nil {
			t.Fatal(err)
		}
		if status != wantStatus {
			t.Fatalf("job %s status = %q, want %q", id, status, wantStatus)
		}
		if wantKeyNil && key != nil {
			t.Fatalf("job %s unique_key = %v, want NULL", id, *key)
		}
	}
	check("rotate-stuck", "failed", true)
	check("within-180", "running", false)
	check("retryable", "queued", false)
}

func TestSaveDDNSRecordRejectsNewDisabledProviderBinding(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	enableLightsailSetting(t, st)
	if err = st.Setup(ctx, storeProviderConfig(
		domain.Account{Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI-1", AccessKeySecret: "s", RegionID: "cn-hongkong", InstanceID: "i-hk", MaxTraffic: 200},
		domain.Account{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-1", AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 500},
	)); err != nil {
		t.Fatal(err)
	}
	accounts, _ := st.ListAccounts(ctx)
	aliyunID, awsID := accounts[0].ID, accounts[1].ID

	// 启用态下先建一条绑定光帆的旧记录。
	recID, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "old.example.com", ZoneID: "z1", APIToken: "tok", RecordType: "A", TTL: 60, AccountIDs: []int64{awsID}, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 停用光帆后：
	if err = st.SetSetting(ctx, provider.ExtensionSettingKey(domain.ProviderAWSLightsail), "false"); err != nil {
		t.Fatal(err)
	}
	// 1) 新建记录绑定已停用光帆 -> 拒绝 ErrDisabled。
	if _, err = st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "new.example.com", ZoneID: "z1", APIToken: "tok", RecordType: "A", TTL: 60, AccountIDs: []int64{awsID}, Enabled: true,
	}); !errors.Is(err, provider.ErrDisabled) {
		t.Fatalf("new record binding disabled lightsail err = %v, want ErrDisabled", err)
	}
	// 2) 编辑旧记录未新增停用绑定 -> 放行。
	if _, err = st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		ID: recID, Name: "old-renamed.example.com", ZoneID: "z1", RecordType: "A", TTL: 60, AccountIDs: []int64{awsID}, Enabled: true,
	}); err != nil {
		t.Fatalf("editing existing record without adding disabled binding failed: %v", err)
	}
	// 3) 给另一条阿里云记录新增绑定已停用光帆 -> 拒绝 ErrDisabled。
	aliyunRecID, err := st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		Name: "aliyun.example.com", ZoneID: "z1", APIToken: "tok", RecordType: "A", TTL: 60, AccountIDs: []int64{aliyunID}, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.SaveDDNSRecord(ctx, ddns.RecordConfig{
		ID: aliyunRecID, Name: "aliyun.example.com", ZoneID: "z1", RecordType: "A", TTL: 60, AccountIDs: []int64{aliyunID, awsID}, Enabled: true,
	}); !errors.Is(err, provider.ErrDisabled) {
		t.Fatalf("adding disabled lightsail to existing record err = %v, want ErrDisabled", err)
	}
}
