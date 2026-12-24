package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/provider"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

// stubProvider 是可编排的 provider.Client 替身，用于模拟 AWS 光帆行为。
type stubProvider struct {
	id          string
	usage       domain.UsageReading
	usageErr    error
	details     domain.InstanceDetails
	status      string
	controls    []string
	controlErr  error
	rotated     domain.RotatedIP
	rotateErr   error
	balanceCall int
	billCall    int
	rotateCall  int
	usageCall   int
}

func (s *stubProvider) ID() string { return s.id }

func (s *stubProvider) GetUsage(_ context.Context, _ domain.Account, _ string, _ provider.UsageOptions) (domain.UsageReading, error) {
	s.usageCall++
	if s.usageErr != nil {
		return domain.UsageReading{}, s.usageErr
	}
	reading := s.usage
	if reading.At.IsZero() {
		reading.At = time.Now().UTC()
	}
	return reading, nil
}

func (s *stubProvider) GetInstanceStatus(context.Context, domain.Account, string) (string, error) {
	return s.status, nil
}

func (s *stubProvider) GetInstanceDetails(context.Context, domain.Account, string) (domain.InstanceDetails, error) {
	return s.details, nil
}

func (s *stubProvider) ControlInstance(_ context.Context, _ domain.Account, _, action, _ string) error {
	s.controls = append(s.controls, action)
	return s.controlErr
}

func (s *stubProvider) GetAccountBalance(context.Context, domain.Account, string) (domain.BillingBalance, error) {
	s.balanceCall++
	return domain.BillingBalance{Amount: 99, Currency: "USD"}, nil
}

func (s *stubProvider) GetInstanceBill(context.Context, domain.Account, string, string) (domain.BillingBill, error) {
	s.billCall++
	return domain.BillingBill{TotalCost: 9.9}, nil
}

func (s *stubProvider) RotateIP(context.Context, domain.Account, string) (domain.RotatedIP, error) {
	s.rotateCall++
	if s.rotateErr != nil {
		return domain.RotatedIP{}, s.rotateErr
	}
	return s.rotated, nil
}

func openEngineStore(t *testing.T, cfg domain.Config) (*store.Store, []domain.Account) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Setup(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return st, accounts
}

// 光帆账号即使残留了 schedule_enabled，引擎也必须在发任何网络请求前拦下：
// 开关机会换动态公网 IPv4，这正是能力矩阵禁掉 scheduled_power 的原因。
func TestScheduledPowerBlockedForLightsail(t *testing.T) {
	now := time.Date(2026, 1, 15, 8, 2, 0, 0, time.UTC)
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{{
			Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIALIGHTSAIL",
			AccessKeySecret: "secret", RegionID: "us-east-1", InstanceID: "web-1",
			ScheduleEnabled: true, ScheduleMode: "simple", StartTime: "08:00", StopTime: "22:00",
		}},
	})
	client := &stubProvider{id: domain.ProviderAWSLightsail, status: domain.StatusRunning, details: domain.InstanceDetails{Status: domain.StatusRunning}}
	eng := New(st, provider.NewRegistry(client), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	eng.now = func() time.Time { return now }

	if _, err := eng.processAccount(t.Context(), accounts[0].ID, false); err != nil {
		t.Fatal(err)
	}
	if len(client.controls) != 0 {
		t.Fatalf("lightsail must never receive scheduled power calls, got %v", client.controls)
	}
}

// 保活同样被能力位拦截：光帆不参与抢占式保活。
func TestKeepAliveBlockedForLightsail(t *testing.T) {
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC", KeepAlive: true,
		Accounts: []domain.Account{{
			Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIALIGHTSAIL",
			AccessKeySecret: "secret", RegionID: "us-east-1", InstanceID: "web-1",
		}},
	})
	client := &stubProvider{id: domain.ProviderAWSLightsail, status: domain.StatusStopped, details: domain.InstanceDetails{Status: domain.StatusStopped}}
	eng := New(st, provider.NewRegistry(client), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	eng.now = func() time.Time { return now }

	if _, err := eng.processAccount(t.Context(), accounts[0].ID, false); err != nil {
		t.Fatal(err)
	}
	if len(client.controls) != 0 {
		t.Fatalf("lightsail must never receive keep-alive start, got %v", client.controls)
	}
}

// 账单与余额：即使全局开启 enable_billing，光帆账号也不得调用余额/账单接口，
// Summary 也不得展示余额。
func TestBillingSkippedForLightsail(t *testing.T) {
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC", EnableBilling: true,
		Accounts: []domain.Account{{
			Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIALIGHTSAIL",
			AccessKeySecret: "secret", RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 1000,
		}},
	})
	client := &stubProvider{id: domain.ProviderAWSLightsail, status: domain.StatusRunning, details: domain.InstanceDetails{Status: domain.StatusRunning}, usage: domain.UsageReading{UsedGB: 12.5}}
	eng := New(st, provider.NewRegistry(client), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)

	if _, err := eng.processAccount(t.Context(), accounts[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if client.balanceCall != 0 || client.billCall != 0 {
		t.Fatalf("lightsail billing calls must be 0, got balance=%d bill=%d", client.balanceCall, client.billCall)
	}
	summaries, _, err := eng.Summary(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if summaries[0].Balance != nil || summaries[0].MonthlyCost != nil {
		t.Fatalf("lightsail summary must not expose billing: %+v", summaries[0])
	}
	if summaries[0].Provider != domain.ProviderAWSLightsail {
		t.Fatalf("summary provider = %q", summaries[0].Provider)
	}
	if summaries[0].Capabilities.ScheduledPower || summaries[0].Capabilities.BalanceQuery {
		t.Fatalf("summary capabilities must mirror the provider matrix: %+v", summaries[0].Capabilities)
	}
}

// 自动额度：MaxTraffic 留空时用 API 推导的套餐额度，Prompt 百分比据此计算。
func TestAutoQuotaFillsMissingMaxTraffic(t *testing.T) {
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{{
			Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIALIGHTSAIL",
			AccessKeySecret: "secret", RegionID: "us-east-1", InstanceID: "web-1",
		}},
	})
	quota := 953.674
	client := &stubProvider{
		id:      domain.ProviderAWSLightsail,
		status:  domain.StatusRunning,
		usage:   domain.UsageReading{UsedGB: 100, InGB: 60, OutGB: 40},
		details: domain.InstanceDetails{Status: domain.StatusRunning, QuotaGB: &quota, StaticIP: true},
	}
	eng := New(st, provider.NewRegistry(client), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)

	if _, err := eng.processAccount(t.Context(), accounts[0].ID, true); err != nil {
		t.Fatal(err)
	}
	loaded, err := st.GetAccount(t.Context(), accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AutoQuota != quota {
		t.Fatalf("auto_quota = %v, want %v", loaded.AutoQuota, quota)
	}
	if !loaded.StaticIP {
		t.Fatal("static_ip must be persisted from instance details")
	}
	if loaded.TrafficIn != 60 || loaded.TrafficOut != 40 {
		t.Fatalf("in/out traffic = %v/%v", loaded.TrafficIn, loaded.TrafficOut)
	}
	summaries, _, err := eng.Summary(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if summaries[0].FlowTotal != quota {
		t.Fatalf("summary flow_total = %v, want %v", summaries[0].FlowTotal, quota)
	}
	if summaries[0].TrafficIn != 60 || summaries[0].TrafficOut != 40 || !summaries[0].StaticIP {
		t.Fatalf("summary must expose in/out + static ip: %+v", summaries[0])
	}
}

// 手动填写的额度优先于自动识别的套餐额度。
func TestManualMaxTrafficWinsOverAutoQuota(t *testing.T) {
	auto := 953.674
	account := domain.Account{MaxTraffic: 200, AutoQuota: auto}
	if got := effectiveQuota(account); got != 200 {
		t.Fatalf("effectiveQuota = %v, want 200", got)
	}
	account.MaxTraffic = 0
	if got := effectiveQuota(account); got != auto {
		t.Fatalf("effectiveQuota = %v, want %v", got, auto)
	}
}

// 换 IP：光帆支持并写回新地址；阿里云在能力闸门处直接拒绝。
func TestRotateIPCapabilityGate(t *testing.T) {
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIALIGHTSAIL", AccessKeySecret: "secret", RegionID: "us-east-1", InstanceID: "web-1"},
			{Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAIALIYUN", AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-hk"},
		},
	})
	if err := st.UpdateRuntime(t.Context(), accounts[0].ID, 0, domain.StatusRunning, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRuntime(t.Context(), accounts[1].ID, 0, domain.StatusRunning, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	aws := &stubProvider{id: domain.ProviderAWSLightsail, status: domain.StatusRunning, rotated: domain.RotatedIP{OldIP: "203.0.113.7", NewIP: "198.51.100.9"}}
	aliyunClient := &stubProvider{id: domain.ProviderAliyunCDT, status: domain.StatusRunning, rotateErr: provider.ErrUnsupported}
	eng := New(st, provider.NewRegistry(aws, aliyunClient), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)

	if _, err := eng.rotateIP(t.Context(), accounts[0].ID); err != nil {
		t.Fatal(err)
	}
	if aws.rotateCall != 1 {
		t.Fatalf("lightsail rotate calls = %d, want 1", aws.rotateCall)
	}
	loaded, err := st.GetAccount(t.Context(), accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.PublicIP != "198.51.100.9" {
		t.Fatalf("public_ip = %q, want the rotated address", loaded.PublicIP)
	}

	if _, err := eng.rotateIP(t.Context(), accounts[1].ID); err == nil {
		t.Fatal("aliyun must reject rotate-ip")
	}
	if aliyunClient.rotateCall != 0 {
		t.Fatalf("aliyun client must not be called for rotate-ip, got %d", aliyunClient.rotateCall)
	}
}

// 换 IP 失败时不写回地址。
func TestRotateIPFailureLeavesAddressUntouched(t *testing.T) {
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{{
			Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIALIGHTSAIL",
			AccessKeySecret: "secret", RegionID: "us-east-1", InstanceID: "web-1",
		}},
	})
	if err := st.UpdateRuntimeWithIP(t.Context(), accounts[0].ID, 0, domain.StatusRunning, "203.0.113.7", time.Now().UTC(), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	client := &stubProvider{id: domain.ProviderAWSLightsail, rotateErr: errors.New("api error")}
	eng := New(st, provider.NewRegistry(client), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)

	if _, err := eng.rotateIP(t.Context(), accounts[0].ID); err == nil {
		t.Fatal("expected rotate failure to surface")
	}
	loaded, err := st.GetAccount(t.Context(), accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.PublicIP != "203.0.113.7" {
		t.Fatalf("public_ip = %q, must stay unchanged on failure", loaded.PublicIP)
	}
}

// 静态 IP 实例不能通过重启换 IP（重启用的是动态 IP）。
func TestRotateIPRejectedForStaticIP(t *testing.T) {
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{{
			Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIALIGHTSAIL",
			AccessKeySecret: "secret", RegionID: "us-east-1", InstanceID: "web-1",
		}},
	})
	if err := st.UpdateRuntime(t.Context(), accounts[0].ID, 0, domain.StatusRunning, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateAccountRuntimeDerived(t.Context(), accounts[0].ID, 0, true, 0, 0); err != nil {
		t.Fatal(err)
	}
	client := &stubProvider{id: domain.ProviderAWSLightsail, status: domain.StatusRunning}
	eng := New(st, provider.NewRegistry(client), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)

	if _, err := eng.rotateIP(t.Context(), accounts[0].ID); err == nil {
		t.Fatal("static IP instance must reject rotate-ip")
	}
	if client.rotateCall != 0 {
		t.Fatalf("client must not be called, got %d", client.rotateCall)
	}
}

// 多厂商脚本：同一个账户列表里阿里云与光帆并存，Summary 各自带自己的能力矩阵与地域名。
func TestSummaryMixedProvidersCapabilities(t *testing.T) {
	st, _ := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{
			{Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI-A", AccessKeySecret: "sec", RegionID: "cn-hangzhou", InstanceID: "i-hz", MaxTraffic: 200},
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-B", AccessKeySecret: "sec", RegionID: "ap-east-1", InstanceID: "web-1", MaxTraffic: 100},
		},
	})
	eng := New(st, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	summaries, _, err := eng.Summary(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 2 {
		t.Fatalf("summaries = %d, want 2", len(summaries))
	}
	byProvider := map[string]domain.AccountSummary{}
	for _, summary := range summaries {
		byProvider[summary.Provider] = summary
	}
	if byProvider[domain.ProviderAWSLightsail].RegionName == "ap-east-1" {
		t.Fatalf("lightsail region name must be localized, got raw id")
	}
	if !byProvider[domain.ProviderAliyunCDT].Capabilities.ScheduledPower {
		t.Fatal("aliyun must keep scheduled_power")
	}
	if byProvider[domain.ProviderAWSLightsail].Capabilities.ScheduledPower {
		t.Fatal("lightsail must not expose scheduled_power")
	}
}

// 日账本防退化：已落账的某一天在新一轮读数里消失时，整轮必须拒绝，
// 保留上次的数据 —— 否则本月累计会悄悄变小，把超限误判成安全。
func TestMissingLedgerDayIsRejected(t *testing.T) {
	// 账期边界必须与 reading.At 的真实月份一致（SameBillingMonth 用的是当前时钟），
	// 因此按「当前 UTC 月的 1 日与 2 日」构造日账本日期。
	base := time.Now().UTC()
	day1 := time.Date(base.Year(), base.Month(), 1, 0, 0, 0, 0, time.UTC)
	day2 := day1.AddDate(0, 0, 1)
	if day2.After(base) {
		t.Skip("当前 UTC 日期是 1 日，无法构造「两天都到齐」的账本")
	}
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{{
			Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIALIGHTSAIL",
			AccessKeySecret: "secret", RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 953,
		}},
	})
	client := &stubProvider{
		id: domain.ProviderAWSLightsail, status: domain.StatusRunning,
		usage: domain.UsageReading{
			UsedGB: 30, InGB: 20, OutGB: 10,
			Daily: []domain.TrafficPoint{{At: day1, Traffic: 10}, {At: day2, Traffic: 30}},
		},
		details: domain.InstanceDetails{Status: domain.StatusRunning},
	}
	eng := New(st, provider.NewRegistry(client), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	if _, err := eng.processAccount(t.Context(), accounts[0].ID, true); err != nil {
		t.Fatal(err)
	}
	loaded, err := st.GetAccount(t.Context(), accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.TrafficUsed != 30 {
		t.Fatalf("first round traffic = %v, want 30", loaded.TrafficUsed)
	}

	// 第二轮：AWS 指标丢了第二天，累计只剩 10 GiB。
	client.usage = domain.UsageReading{
		UsedGB: 10, InGB: 7, OutGB: 3,
		Daily: []domain.TrafficPoint{{At: day1, Traffic: 10}},
	}
	if _, err := eng.processAccount(t.Context(), accounts[0].ID, true); err != nil {
		t.Fatal(err)
	}
	loaded, err = st.GetAccount(t.Context(), accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.TrafficUsed != 30 {
		t.Fatalf("traffic regressed to %v after a missing ledger day; must keep 30", loaded.TrafficUsed)
	}

	// 第三轮：AWS 异常返回空 metricData（0 天，UsedGB=0），也必须被防退化挡住。
	client.usage = domain.UsageReading{UsedGB: 0, Daily: nil}
	if _, err := eng.processAccount(t.Context(), accounts[0].ID, true); err != nil {
		t.Fatal(err)
	}
	loaded, err = st.GetAccount(t.Context(), accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.TrafficUsed != 30 {
		t.Fatalf("traffic regressed to %v after empty metricData; must keep 30", loaded.TrafficUsed)
	}
}

// 小时回填只在「首次 / 距上次超过 1 小时」时拉取，避免每轮多打两倍的 AWS 子请求。
func TestHourlyBackfillOnlyWhenStale(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Hour)
	hourly := []domain.TrafficPoint{{At: now, Traffic: 5}}
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{{
			Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIALIGHTSAIL",
			AccessKeySecret: "secret", RegionID: "us-east-1", InstanceID: "web-1", MaxTraffic: 953,
		}},
	})
	var saw []bool
	recorder := &recordingProvider{
		stubProvider: &stubProvider{
			id: domain.ProviderAWSLightsail, status: domain.StatusRunning,
			usage:   domain.UsageReading{UsedGB: 5, InGB: 3, OutGB: 2, Hourly: hourly},
			details: domain.InstanceDetails{Status: domain.StatusRunning},
		},
		onUsage: func(opts provider.UsageOptions) { saw = append(saw, opts.IncludeHourly) },
	}
	eng := New(st, provider.NewRegistry(recorder), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)

	// 首次：从未回填 → 必须拉小时桶（并记录回填时刻）。
	if _, err := eng.processAccount(t.Context(), accounts[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if len(saw) != 1 || !saw[0] {
		t.Fatalf("first run IncludeHourly = %v, want [true]", saw)
	}

	// 同一小时内再跑一轮（非强制）：due 仍需为真，但小时桶不该再拉。
	if err := st.UpdateRuntime(t.Context(), accounts[0].ID, 5, domain.StatusRunning, time.Now().UTC().Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	eng.now = func() time.Time { return now.Add(10 * time.Minute) }
	if _, err := eng.processAccount(t.Context(), accounts[0].ID, false); err != nil {
		t.Fatal(err)
	}
	if len(saw) != 2 {
		t.Fatalf("usage calls = %d, want 2", len(saw))
	}
	if saw[1] {
		t.Fatalf("second run in the same hour must not re-pull hourly buckets, got %v", saw)
	}

	// 强制刷新（用户手动点刷新）必须无视 gap 再拉一次。
	if _, err := eng.processAccount(t.Context(), accounts[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if len(saw) != 3 || !saw[2] {
		t.Fatalf("force refresh must re-pull hourly buckets, got %v", saw)
	}
}

// recordingProvider 在 GetUsage 被调用时回调，便于断言 IncludeHourly 选项。
type recordingProvider struct {
	*stubProvider
	onUsage func(provider.UsageOptions)
}

func (r *recordingProvider) GetUsage(ctx context.Context, account domain.Account, secret string, opts provider.UsageOptions) (domain.UsageReading, error) {
	if r.onUsage != nil {
		r.onUsage(opts)
	}
	return r.stubProvider.GetUsage(ctx, account, secret, opts)
}

// 阿里云账号在混部署下的行为不能被光帆改动影响：
// 定时开关机可执行、保活可执行、账单可查、换 IP 被拒。
func TestAliyunBehaviorUnaffectedByLightsailWork(t *testing.T) {
	now := time.Date(2026, 6, 15, 8, 1, 0, 0, time.UTC)
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC", EnableBilling: true, KeepAlive: true,
		Accounts: []domain.Account{{
			Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAIALIYUN",
			AccessKeySecret: "secret", RegionID: "cn-hongkong", InstanceID: "i-hk",
			MaxTraffic: 200, ScheduleEnabled: true, ScheduleMode: "simple",
			StartTime: "08:00", StopTime: "23:00", SiteType: "china",
		}},
	})
	client := &stubProvider{
		id: domain.ProviderAliyunCDT, status: domain.StatusRunning,
		usage:   domain.UsageReading{UsedGB: 1.25, InGB: 0, OutGB: 1.25},
		details: domain.InstanceDetails{Status: domain.StatusRunning, PublicIP: "203.0.113.10"},
	}
	eng := New(st, provider.NewRegistry(client), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	eng.now = func() time.Time { return now }

	if _, err := eng.processAccount(t.Context(), accounts[0].ID, false); err != nil {
		t.Fatal(err)
	}
	// 08:01 落在 08:00 开机的 10 分钟补偿窗口内 → 必须下发 start。
	if len(client.controls) != 1 || client.controls[0] != "start" {
		t.Fatalf("aliyun scheduled start controls = %v, want [start]", client.controls)
	}
	// 阿里云仍查余额（balance_query 为真）。
	if client.balanceCall == 0 {
		t.Fatal("aliyun must still query balance")
	}
	// 阿里云不支持换 IP。
	if _, err := eng.rotateIP(t.Context(), accounts[0].ID); err == nil {
		t.Fatal("aliyun rotate-ip must be rejected")
	}
	if client.rotateCall != 0 {
		t.Fatalf("aliyun rotate-ip must not call the client, got %d", client.rotateCall)
	}
}

// 换 IP 任务失败时不得自动重试（避免反复开关机）。
func TestRotateIPJobDoesNotAutoRetry(t *testing.T) {
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{{
			Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-NO-RETRY",
			AccessKeySecret: "secret", RegionID: "us-east-1", InstanceID: "web-1",
		}},
	})
	eng := New(st, provider.NewRegistry(&stubProvider{id: domain.ProviderAWSLightsail}), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	job, err := eng.Enqueue(t.Context(), JobRotateIP, accounts[0].ID, `{}`, JobUniqueKey(JobRotateIP, accounts[0].ID, "once"))
	if err != nil {
		t.Fatal(err)
	}
	if job.MaxAttempts != 1 {
		t.Fatalf("JobRotateIP MaxAttempts = %d, want 1", job.MaxAttempts)
	}
}

type syncPowerProvider struct {
	*stubProvider
	result domain.InstanceDetails
}

func (s *syncPowerProvider) ControlInstanceWithDetails(_ context.Context, _ domain.Account, _, action, _ string) (domain.InstanceDetails, error) {
	s.controls = append(s.controls, action)
	if s.controlErr != nil {
		return domain.InstanceDetails{}, s.controlErr
	}
	return s.result, nil
}

// 同步等待终态的厂商（如 AWS 光帆）在手动启停后直接落库终态与新动态 IP，且不推进流量采样时间。
func TestControlSyncsTerminalStateForPowerResultClient(t *testing.T) {
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC",
		Accounts: []domain.Account{{
			Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-CTRL",
			AccessKeySecret: "secret", RegionID: "us-east-1", InstanceID: "web-1",
		}},
	})
	oldTS := time.Now().UTC().Add(-20 * time.Minute).Truncate(time.Second)
	if err := st.UpdateRuntime(t.Context(), accounts[0].ID, 15.5, domain.StatusStopped, oldTS); err != nil {
		t.Fatal(err)
	}
	quota := 953.674
	client := &syncPowerProvider{
		stubProvider: &stubProvider{id: domain.ProviderAWSLightsail},
		result: domain.InstanceDetails{
			Status:   domain.StatusRunning,
			PublicIP: "198.51.100.42",
			QuotaGB:  &quota,
		},
	}
	eng := New(st, provider.NewRegistry(client), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	if _, err := eng.control(t.Context(), accounts[0].ID, "start", "手动"); err != nil {
		t.Fatal(err)
	}
	loaded, err := st.GetAccount(t.Context(), accounts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.InstanceStatus != domain.StatusRunning {
		t.Fatalf("status = %q, want Running", loaded.InstanceStatus)
	}
	if loaded.PublicIP != "198.51.100.42" {
		t.Fatalf("public_ip = %q, want 198.51.100.42", loaded.PublicIP)
	}
	if loaded.AutoQuota != quota {
		t.Fatalf("auto_quota = %v, want %v", loaded.AutoQuota, quota)
	}
	if !loaded.UpdatedAt.Equal(oldTS) {
		t.Fatalf("UpdatedAt advanced from %v to %v", oldTS, loaded.UpdatedAt)
	}
}

// 多实例日报：混布阿里云与光帆时，光帆不输出账单/余额占位，且字段额度用自动识别额度而非 0 GB。
func TestMultiAccountDailyReportSkipsLightsailBillingAndUsesAutoQuota(t *testing.T) {
	st, accounts := openEngineStore(t, domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95,
		ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify",
		APIInterval: 600, Timezone: "UTC", EnableBilling: true, EnableDailyReport: true,
		Notifications: domain.NotificationConfig{
			Webhook: domain.WebhookConfig{Enabled: true, URL: "https://example.invalid/hook", Method: "POST", Type: "JSON"},
		},
		Accounts: []domain.Account{
			{Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI-A", AccessKeySecret: "s", RegionID: "cn-hongkong", InstanceID: "i-hk", MaxTraffic: 200, Remark: "阿里香港"},
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-B", AccessKeySecret: "s", RegionID: "ap-northeast-1", InstanceID: "tokyo-1", MaxTraffic: 0, Remark: "光帆东京"},
		},
	})
	now := time.Now().UTC()
	if err := st.UpdateRuntime(t.Context(), accounts[0].ID, 50, domain.StatusRunning, now); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRuntime(t.Context(), accounts[1].ID, 120, domain.StatusRunning, now); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateAccountRuntimeDerived(t.Context(), accounts[1].ID, 953.674, false, 80, 40); err != nil {
		t.Fatal(err)
	}
	aliyunClient := &stubProvider{id: domain.ProviderAliyunCDT, usage: domain.UsageReading{UsedGB: 50, At: now}}
	awsClient := &stubProvider{id: domain.ProviderAWSLightsail, usage: domain.UsageReading{UsedGB: 120, At: now}}
	eng := New(st, provider.NewRegistry(aliyunClient, awsClient), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)

	if _, err := eng.generateAndSendDailyReportSelected(t.Context(), false, 0, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	outbox, err := st.ClaimOutbox(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !containsAll(outbox.Payload, "954 GB") {
		t.Fatalf("expected auto quota 954 GB in daily report payload, got %s", outbox.Payload)
	}
	if containsAll(outbox.Payload, "/0 GB") {
		t.Fatalf("daily report payload must not show /0 GB for auto-quota lightsail: %s", outbox.Payload)
	}
	// 光帆部分不应包含「本月费用：待同步 | 账户余额：待同步」：阿里云有一条，光帆零条。
	if count := countOccurrences(outbox.Payload, "本月费用："); count != 1 {
		t.Fatalf("expected billing line only for aliyun (1), got %d in %s", count, outbox.Payload)
	}
}

func containsAll(haystack string, needles ...string) bool {
	for _, needle := range needles {
		if countOccurrences(haystack, needle) == 0 {
			return false
		}
	}
	return true
}

func countOccurrences(haystack, needle string) int {
	if needle == "" {
		return 0
	}
	count := 0
	for index := 0; index+len(needle) <= len(haystack); {
		if haystack[index:index+len(needle)] == needle {
			count++
			index += len(needle)
		} else {
			index++
		}
	}
	return count
}
