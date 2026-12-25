package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/provider"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

func TestSummaryTrafficScopeAndDeduplication(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := domain.Config{
		AdminPassword:    "Strong-Password-42!",
		TrafficThreshold: 95,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      60,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-shared-key-secret", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-hk-1", MaxTraffic: 200, Remark: "HK-1"},
			{AccessKeyID: "LTAI-shared-key-secret", AccessKeySecret: "sec-1", RegionID: "ap-southeast-1", InstanceID: "i-sg-1", MaxTraffic: 200, Remark: "SG-1"},
			{AccessKeyID: "LTAI-shared-key-secret", AccessKeySecret: "sec-1", RegionID: "cn-hangzhou", InstanceID: "i-hz-1", MaxTraffic: 20, Remark: "HZ-1"},
			{AccessKeyID: "LTAI-other-key-999999", AccessKeySecret: "sec-2", RegionID: "cn-hongkong", InstanceID: "i-hk-2", MaxTraffic: 200, Remark: "HK-2"},
		},
	}
	if err := st.Setup(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tOlder := time.Date(2026, 12, 1, 9, 45, 0, 0, time.UTC)
	tNewer := time.Date(2026, 12, 1, 9, 50, 0, 0, time.UTC)
	// Same shared international pool: HK-1 has newer poll with lower traffic (e.g. month-reset / fresher poll).
	if err := st.UpdateRuntime(t.Context(), accounts[0].ID, 18.53, domain.StatusRunning, tNewer); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRuntime(t.Context(), accounts[1].ID, 25.10, domain.StatusRunning, tOlder); err != nil {
		t.Fatal(err)
	}
	// Same AK but china domestic CDT pool (cn-hangzhou).
	if err := st.UpdateRuntime(t.Context(), accounts[2].ID, 3.20, domain.StatusRunning, tNewer); err != nil {
		t.Fatal(err)
	}
	// Different AK in international pool.
	if err := st.UpdateRuntime(t.Context(), accounts[3].ID, 12.00, domain.StatusRunning, tNewer); err != nil {
		t.Fatal(err)
	}

	eng := New(st, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	summaries, _, err := eng.Summary(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 4 {
		t.Fatalf("expected 4 summaries, got %d", len(summaries))
	}

	// Never leak raw AccessKeyID in TrafficScope.
	for _, s := range summaries {
		if s.TrafficScope == "" {
			t.Fatalf("expected non-empty TrafficScope for account %d", s.ID)
		}
		if strings.Contains(s.TrafficScope, "LTAI-shared-key-secret") || strings.Contains(s.TrafficScope, "LTAI-other-key-999999") {
			t.Fatalf("TrafficScope leaked raw AccessKeyID: %q", s.TrafficScope)
		}
	}

	// HK + SG on same AK share international TrafficScope.
	if summaries[0].TrafficScope != summaries[1].TrafficScope {
		t.Fatalf("expected hk & sg on same AK to share TrafficScope: %q != %q", summaries[0].TrafficScope, summaries[1].TrafficScope)
	}
	if !strings.HasPrefix(summaries[0].TrafficScope, "international:") {
		t.Fatalf("expected international prefix, got %q", summaries[0].TrafficScope)
	}
	// China class on same AK must be distinct.
	if !strings.HasPrefix(summaries[2].TrafficScope, "china:") {
		t.Fatalf("expected china prefix, got %q", summaries[2].TrafficScope)
	}
	if summaries[2].TrafficScope == summaries[0].TrafficScope {
		t.Fatalf("expected china and international pools to differ")
	}
	// Different AK must be distinct.
	if summaries[3].TrafficScope == summaries[0].TrafficScope {
		t.Fatalf("expected different AKs to have distinct TrafficScope")
	}

	// Deduplicated sum: 18.53 (freshest international AK1) + 3.20 (china AK1) + 12.00 (international AK2) = 33.73
	// Deduplicated quota: 200 + 20 + 200 = 420
	used, quota := AggregateTraffic(summaries)
	if used != 33.73 || quota != 420 {
		t.Fatalf("AggregateTraffic = (%v, %v), want (33.73, 420)", used, quota)
	}
}

func TestAggregateTrafficEdgeCases(t *testing.T) {
	validTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// Zero/epoch LastUpdated loses to any valid timestamp even with larger FlowUsed.
	accounts := []domain.AccountSummary{
		{ID: 1, TrafficScope: "international:aaa", FlowUsed: 99.0, FlowTotal: 200, LastUpdated: time.Unix(0, 0).UTC()},
		{ID: 2, TrafficScope: "international:aaa", FlowUsed: 18.53, FlowTotal: 250, LastUpdated: validTime},
		// Empty TrafficScope falls back to per-account ID without collapsing.
		{ID: 3, TrafficScope: "", FlowUsed: 5.0, FlowTotal: 100, LastUpdated: validTime},
		{ID: 4, TrafficScope: "", FlowUsed: 7.5, FlowTotal: 100, LastUpdated: validTime},
	}
	used, quota := AggregateTraffic(accounts)
	if used != 31.03 || quota != 450 {
		t.Fatalf("AggregateTraffic = (%v, %v), want (31.03, 450)", used, quota)
	}

	// Tied timestamps fall back to max FlowUsed.
	tied := []domain.AccountSummary{
		{ID: 1, TrafficScope: "china:bbb", FlowUsed: 10.1, FlowTotal: 20, LastUpdated: validTime},
		{ID: 2, TrafficScope: "china:bbb", FlowUsed: 12.4, FlowTotal: 20, LastUpdated: validTime},
	}
	used, quota = AggregateTraffic(tied)
	if used != 12.4 || quota != 20 {
		t.Fatalf("tied AggregateTraffic = (%v, %v), want (12.4, 20)", used, quota)
	}

	// NaN / Inf values are sanitized to 0 and never poison totals.
	nonFinite := []domain.AccountSummary{
		{ID: 1, TrafficScope: "international:nan", FlowUsed: math.NaN(), FlowTotal: math.Inf(1), LastUpdated: validTime},
		{ID: 2, TrafficScope: "china:ccc", FlowUsed: 4.5, FlowTotal: 20, LastUpdated: validTime},
	}
	used, quota = AggregateTraffic(nonFinite)
	if used != 4.5 || quota != 20 {
		t.Fatalf("nonFinite AggregateTraffic = (%v, %v), want (4.5, 20)", used, quota)
	}
}

type summaryReportProvider struct{}

func (summaryReportProvider) ID() string { return domain.ProviderAliyunCDT }

func (summaryReportProvider) GetUsage(context.Context, domain.Account, string, provider.UsageOptions) (domain.UsageReading, error) {
	return domain.UsageReading{UsedGB: 18.53, OutGB: 18.53, At: time.Now().UTC()}, nil
}
func (summaryReportProvider) GetInstanceStatus(context.Context, domain.Account, string) (string, error) {
	return domain.StatusRunning, nil
}
func (summaryReportProvider) GetInstanceDetails(context.Context, domain.Account, string) (domain.InstanceDetails, error) {
	return domain.InstanceDetails{Status: domain.StatusRunning}, nil
}
func (summaryReportProvider) ControlInstance(context.Context, domain.Account, string, string, string) error {
	return nil
}
func (summaryReportProvider) GetAccountBalance(context.Context, domain.Account, string) (domain.BillingBalance, error) {
	return domain.BillingBalance{}, nil
}
func (summaryReportProvider) GetInstanceBill(context.Context, domain.Account, string, string) (domain.BillingBill, error) {
	return domain.BillingBill{}, nil
}
func (summaryReportProvider) RotateIP(context.Context, domain.Account, string) (domain.RotatedIP, error) {
	return domain.RotatedIP{}, provider.ErrUnsupported
}

func TestDailyReportDeduplicatesSharedPool(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := domain.Config{
		AdminPassword:     "Strong-Password-42!",
		TrafficThreshold:  95,
		ShutdownMode:      "StopCharging",
		ThresholdAction:   "stop_and_notify",
		APIInterval:       600,
		Timezone:          "Asia/Shanghai",
		EnableDailyReport: true,
		DailyReportTime:   "22:00",
		Notifications: domain.NotificationConfig{
			Webhook: domain.WebhookConfig{Enabled: true, URL: "https://example.com/hook", Method: "POST", Type: "JSON", Body: `{"title":"{{title}}"}`},
		},
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-report-shared", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-hk-a", MaxTraffic: 200, Remark: "HK-A"},
			{AccessKeyID: "LTAI-report-shared", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-hk-b", MaxTraffic: 200, Remark: "HK-B"},
		},
	}
	if err := st.Setup(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.UpdateRuntime(t.Context(), accounts[0].ID, 18.53, domain.StatusRunning, now); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRuntime(t.Context(), accounts[1].ID, 18.53, domain.StatusRunning, now); err != nil {
		t.Fatal(err)
	}

	eng := New(st, provider.NewRegistry(summaryReportProvider{}), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	if _, err := eng.generateAndSendDailyReport(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	item, err := st.ClaimOutbox(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var evt domain.NotificationEvent
	if err := json.Unmarshal([]byte(item.Payload), &evt); err != nil {
		t.Fatal(err)
	}
	if evt.Fields["当月累计流量"] != "18.53 GB / 200 GB" {
		t.Fatalf("unexpected daily report month traffic field: %q", evt.Fields["当月累计流量"])
	}
	if !strings.Contains(evt.Summary, "18.53 GB / 200 GB") || strings.Contains(evt.Summary, "37.06") {
		t.Fatalf("expected deduplicated monthly traffic in report summary, got:\n%s", evt.Summary)
	}
}

func TestAggregateTrafficClockSkewAndLargeQuotaSafety(t *testing.T) {
	now := time.Now().UTC()
	accounts := []domain.AccountSummary{
		{ID: 1, TrafficScope: "international:aaa", FlowUsed: 190, FlowTotal: 200, LastUpdated: now.Add(2 * time.Hour)}, // future-skewed stale
		{ID: 2, TrafficScope: "international:aaa", FlowUsed: 1.5, FlowTotal: 200, LastUpdated: now},                    // valid fresh
		{ID: 3, TrafficScope: "china:bbb", FlowUsed: 2.0, FlowTotal: 1e307, LastUpdated: now},                          // huge finite quota
	}
	used, quota := AggregateTrafficAt(accounts, now.Add(time.Minute))
	if used != 3.5 {
		t.Fatalf("used = %v, want 3.5 (valid non-future sample must beat future-skewed sample)", used)
	}
	if math.IsNaN(quota) || math.IsInf(quota, 0) || quota <= 0 {
		t.Fatalf("quota must remain finite without *100 overflow, got %v", quota)
	}
}

func TestControlPreservesTrafficUpdatedAt(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
		ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-ctrl-ts", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-ctrl", MaxTraffic: 200},
		},
	}
	if err := st.Setup(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	accs, err := st.ListAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	oldTS := time.Now().UTC().Add(-30 * time.Minute).Truncate(time.Second)
	if err := st.UpdateRuntime(t.Context(), accs[0].ID, 12.34, domain.StatusRunning, oldTS); err != nil {
		t.Fatal(err)
	}
	eng := New(st, provider.NewRegistry(summaryReportProvider{}), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	if _, err := eng.control(t.Context(), accs[0].ID, "stop", "test"); err != nil {
		t.Fatal(err)
	}
	after, err := st.GetAccount(t.Context(), accs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !after.UpdatedAt.Equal(oldTS) {
		t.Fatalf("control() must not advance traffic UpdatedAt: got %v, want %v", after.UpdatedAt, oldTS)
	}
}

func TestDailyReportPrefersExactPoolBaselineOverOlderSiblingSample(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
		ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		EnableDailyReport: true, DailyReportTime: "22:00",
		Notifications: domain.NotificationConfig{
			Webhook: domain.WebhookConfig{Enabled: true, URL: "https://example.com/hook", Method: "POST", Type: "JSON", Body: `{"title":"{{title}}"}`},
		},
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-report-pool", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-hk-a", MaxTraffic: 200, Remark: "HK-A"},
			{AccessKeyID: "LTAI-report-pool", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-hk-b", MaxTraffic: 200, Remark: "HK-B"},
		},
	}
	if err := st.Setup(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Now().In(loc)
	// Seed both accounts with fresh 100 GB counter (100 GB in DB within APIInterval).
	if err := st.UpdateRuntime(t.Context(), accounts[0].ID, 100.0, domain.StatusRunning, now.UTC()); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRuntime(t.Context(), accounts[1].ID, 100.0, domain.StatusRunning, now.UTC()); err != nil {
		t.Fatal(err)
	}
	// Sibling A has an exact 24h-ago sample at 95 GB (consumed = 5 GB).
	if err := st.AddTrafficStats(t.Context(), accounts[0].ID, 95.0, now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Sibling B only has a 1-hour-earlier sample at 90 GB (consumed = 10 GB) which previously wrongly won via max().
	if err := st.AddTrafficStats(t.Context(), accounts[1].ID, 90.0, now.Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}

	eng := New(st, provider.NewRegistry(summaryReportProvider{}), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	if _, err := eng.generateAndSendDailyReport(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	item, err := st.ClaimOutbox(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var evt domain.NotificationEvent
	if err := json.Unmarshal([]byte(item.Payload), &evt); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(evt.Summary, "今日/时段消耗流量总和：5.00 GB") {
		t.Fatalf("expected 5.00 GB from closer 24h baseline, got:\n%s", evt.Summary)
	}
}

func TestHugePoolSumsAndPercentRemainFinite(t *testing.T) {
	now := time.Now().UTC()
	used, quota := AggregateTraffic([]domain.AccountSummary{
		{ID: 1, TrafficScope: "china:a", FlowUsed: 1e308, FlowTotal: 1e308, LastUpdated: now},
		{ID: 2, TrafficScope: "international:b", FlowUsed: 1e308, FlowTotal: 1e308, LastUpdated: now},
	})
	if math.IsNaN(used) || math.IsInf(used, 0) || used <= 0 {
		t.Fatalf("used = %v, want huge finite positive", used)
	}
	if math.IsNaN(quota) || math.IsInf(quota, 0) || quota <= 0 {
		t.Fatalf("quota = %v, want huge finite positive", quota)
	}
	if pct := usagePercent(1e307, 1e-5); math.IsNaN(pct) || math.IsInf(pct, 0) || pct <= 100 {
		t.Fatalf("usagePercent overflowed or bypassed threshold: %v", pct)
	}
	if r3 := roundThreeDecimals(1e307); math.IsNaN(r3) || math.IsInf(r3, 0) || r3 <= 0 {
		t.Fatalf("roundThreeDecimals overflowed: %v", r3)
	}
}

type failingTrafficProvider struct{ summaryReportProvider }

func (failingTrafficProvider) GetUsage(context.Context, domain.Account, string, provider.UsageOptions) (domain.UsageReading, error) {
	return domain.UsageReading{}, errors.New("provider failed")
}

func TestRefreshTrafficForReportRejectsPreviousMonthSample(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := domain.Config{
		AdminPassword: "Strong-Password-42!", TrafficThreshold: 95, ShutdownMode: "StopCharging",
		ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-month", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-hk", MaxTraffic: 200},
		},
	}
	if err := st.Setup(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	accs, err := st.ListAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Use a timestamp strictly from a previous CST month (e.g. 2 months ago).
	cst := provider.BillingLocation(domain.ProviderAliyunCDT)
	nowCST := time.Now().In(cst)
	prevMonth := time.Date(nowCST.Year(), nowCST.Month()-1, 15, 12, 0, 0, 0, cst).UTC()
	if err := st.UpdateRuntime(t.Context(), accs[0].ID, 199, domain.StatusRunning, prevMonth); err != nil {
		t.Fatal(err)
	}
	loaded, _ := st.GetAccount(t.Context(), accs[0].ID)

	eng := New(st, provider.NewRegistry(failingTrafficProvider{}), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	got, err := eng.refreshTrafficForReport(t.Context(), loaded, nowCST, time.Minute)
	if err == nil {
		t.Fatal("expected error from failing provider")
	}
	if got.TrafficUsed != 0 || !got.UpdatedAt.IsZero() {
		t.Fatalf("expected prior-month stale counter to be cleared on rollover failure, got used=%v updated=%v", got.TrafficUsed, got.UpdatedAt)
	}
}

func TestReportWindowWinnerIsOrderIndependent(t *testing.T) {
	base := time.Now().UTC()
	// With windowLatest at base+180s and cutoff base+60s: both B (base+90s, tier 2) and C (base+180s, tier 1)
	// are fresh, so B wins consistently on higher baselineTier across every permutation.
	latest := base.Add(180 * time.Second)
	cutoff := latest.Add(-2 * time.Minute)
	makeAgg := func(consumed float64, tier int, offset time.Duration) reportWindowAgg {
		ts := base.Add(offset)
		return reportWindowAgg{
			consumed:     consumed,
			baselineTier: tier,
			updatedAt:    ts,
			timeRank:     2,
			isFresh:      !ts.Before(cutoff),
		}
	}
	a := makeAgg(5, 3, 0)
	b := makeAgg(7, 2, 90*time.Second)
	c := makeAgg(12, 1, 180*time.Second)
	perms := [][]reportWindowAgg{
		{a, b, c}, {a, c, b}, {b, a, c}, {b, c, a}, {c, a, b}, {c, b, a},
	}
	for i, perm := range perms {
		best := perm[0]
		for _, cand := range perm[1:] {
			if betterPoolReportSample(cand, best) {
				best = cand
			}
		}
		if best.consumed != 7 {
			t.Fatalf("perm %d: expected winner consumed=7, got %v", i, best.consumed)
		}
	}
}

func TestSummaryMonitoredPoolAggregation(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetSetting(t.Context(), provider.ExtensionSettingKey(domain.ProviderAWSLightsail), "true"); err != nil {
		t.Fatal(err)
	}

	const (
		akPool  = "AKIA-REAL-POOL-SECRET-1"
		akOther = "AKIA-OTHER-SECRET-2"
	)
	cfg := domain.Config{
		AdminPassword:    "Strong-Password-42!",
		TrafficThreshold: 95,
		ShutdownMode:     "KeepCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      600,
		Timezone:         "UTC",
		Accounts: []domain.Account{
			// 0 & 1: 同 AK 同区，双栈 nano_3_0 与纯 IPv6 nano_ipv6_3_0 -> 合并为 2 台。
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: akPool, AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-dual", Remark: "dual"},
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: akPool, AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-v6", Remark: "v6"},
			// 2: 同 AK 同区同 bundle，但数据已过期 (stale) -> 不计入、无标签。
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: akPool, AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-stale", Remark: "stale"},
			// 3: 同 AK 同区同 bundle，但 bundle_id 为空 -> 不计入、无标签。
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: akPool, AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-nobundle", Remark: "nobundle"},
			// 4: 不同 AK 同区同 bundle -> 不与 0/1 合并，单台无标签。
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: akOther, AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-other-ak", Remark: "other-ak"},
			// 5: 同 AK 同区同额度 (953.674)，但不同 bundle (nano_win_3_0) -> 不与 0/1 合并，单台无标签。
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: akPool, AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-win", Remark: "win"},
			// 6: 同 AK 不同区 (ap-northeast-1) 同 bundle -> 单台无标签。
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: akPool, AccessKeySecret: "s", RegionID: "ap-northeast-1", InstanceID: "web-jp", Remark: "jp"},
			// 7: 重复配置同一 InstanceID (web-dual) -> 不同实例仍为 2 台，不重复计数。
			{Provider: domain.ProviderAWSLightsail, AccessKeyID: akPool, AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "web-dual", Remark: "dual-dup"},
			// 8: 阿里云账号 -> 即使有 bundle_id 也不参与。
			{Provider: domain.ProviderAliyunCDT, AccessKeyID: akPool, AccessKeySecret: "s", RegionID: "us-east-1", InstanceID: "i-ali", MaxTraffic: 200, Remark: "aliyun"},
		},
	}
	if err := st.Setup(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	fresh := time.Now().UTC().Add(-1 * time.Minute)
	staleAt := time.Now().UTC().Add(-2 * time.Hour)

	setRow := func(idx int, used, quota float64, bundle string, at time.Time) {
		t.Helper()
		a := accounts[idx]
		if err := st.UpdateRuntime(t.Context(), a.ID, used, domain.StatusRunning, at); err != nil {
			t.Fatal(err)
		}
		if _, err := st.UpdateAccountRuntimeDerived(t.Context(), a.ID, a.Provider, a.AccessKeyID, a.RegionID, a.InstanceID, quota, false, 0, 0, bundle); err != nil {
			t.Fatal(err)
		}
	}
	setRow(0, 120.50, 953.674, "nano_3_0", fresh)
	setRow(1, 80.25, 953.674, "nano_ipv6_3_0", fresh)
	setRow(2, 50.00, 953.674, "nano_3_0", staleAt)
	setRow(3, 40.00, 953.674, "", fresh)
	setRow(4, 30.00, 953.674, "nano_3_0", fresh)
	setRow(5, 20.00, 953.674, "nano_win_3_0", fresh)
	setRow(6, 15.00, 953.674, "nano_3_0", fresh)
	setRow(7, 110.00, 953.674, "nano_3_0", fresh.Add(-30*time.Second))
	setRow(8, 10.00, 200, "nano_3_0", fresh)

	reg := provider.NewRegistry().WithEnabledCheck(st.IsProviderEnabled)
	eng := New(st, reg, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	summaries, _, err := eng.Summary(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	byRemark := make(map[string]domain.AccountSummary, len(summaries))
	for _, s := range summaries {
		byRemark[s.Remark] = s
		raw, _ := json.Marshal(s)
		if strings.Contains(string(raw), akPool) || strings.Contains(string(raw), akOther) {
			t.Fatalf("summary JSON leaked real AK: %s", raw)
		}
	}

	// 120.50 + 80.25 = 200.75 GB; 953.674 + 953.674 = 1907.348 GiB = 1.86 TB
	wantLabel := "同区同套餐 · 已接入 2 台合计 200.75 GB / 1.86 TB"
	for _, name := range []string{"dual", "v6", "dual-dup"} {
		if got := byRemark[name].MonitoredPool; got != wantLabel {
			t.Fatalf("%s MonitoredPool = %q, want %q", name, got, wantLabel)
		}
	}
	for _, name := range []string{"stale", "nobundle", "other-ak", "win", "jp", "aliyun"} {
		if got := byRemark[name].MonitoredPool; got != "" {
			t.Fatalf("%s MonitoredPool = %q, want empty", name, got)
		}
	}

	// 停用光帆扩展后：所有光帆账号均为 extension_disabled，不参与聚合且无标签。
	if err := st.SetSetting(t.Context(), provider.ExtensionSettingKey(domain.ProviderAWSLightsail), "false"); err != nil {
		t.Fatal(err)
	}
	summaries, _, err = eng.Summary(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range summaries {
		if s.MonitoredPool != "" {
			t.Fatalf("disabled extension account %q must not have MonitoredPool, got %q", s.Remark, s.MonitoredPool)
		}
	}
}
