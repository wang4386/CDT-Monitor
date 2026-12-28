package lightsail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/provider"
)

// 用独立实现（Python hashlib/hmac）算出的签名基线，锁定 SigV4 的每一步：
// 规范请求、待签字符串、最终签名。任何改动破坏了格式都会被这条测试挡住。
func TestSignV4KnownVector(t *testing.T) {
	headers := [][2]string{
		{"Host", "lightsail.us-east-1.amazonaws.com"},
		{"Content-Type", "application/x-amz-json-1.1"},
		{"X-Amz-Target", "Lightsail_20161128.GetInstance"},
		{"X-Amz-Date", "20240115T120000Z"},
	}
	parts := signV4(
		"POST", "/", "",
		headers,
		[]byte(`{"instanceName":"web-1"}`),
		"AKIAIOSFODNN7EXAMPLE",
		"wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
		"us-east-1", "lightsail", "20240115T120000Z",
	)
	wantCanonical := "POST\n/\n\ncontent-type:application/x-amz-json-1.1\nhost:lightsail.us-east-1.amazonaws.com\nx-amz-date:20240115T120000Z\nx-amz-target:Lightsail_20161128.GetInstance\n\ncontent-type;host;x-amz-date;x-amz-target\ne50d2579b3a7e4158c60c83fd08cec18e47ca6d1a18214b435436c8294bd18c5"
	if parts.CanonicalRequest != wantCanonical {
		t.Fatalf("canonical request mismatch:\ngot  %q\nwant %q", parts.CanonicalRequest, wantCanonical)
	}
	wantStringToSign := "AWS4-HMAC-SHA256\n20240115T120000Z\n20240115/us-east-1/lightsail/aws4_request\nef6dbd5012d6dc04b558846bb67aa3d9d79b59b86776b7f4af6ce21cc1ae8985"
	if parts.StringToSign != wantStringToSign {
		t.Fatalf("string to sign mismatch:\ngot  %q\nwant %q", parts.StringToSign, wantStringToSign)
	}
	if parts.Signature != "7c7c692e8d1b906164d5920735e5d18fbd77ac4fff3bc8365166f8c164854ee0" {
		t.Fatalf("signature mismatch: %s", parts.Signature)
	}
	if parts.SignedHeaders != "content-type;host;x-amz-date;x-amz-target" {
		t.Fatalf("signed headers mismatch: %s", parts.SignedHeaders)
	}
	if !strings.Contains(parts.Authorization, "Credential=AKIAIOSFODNN7EXAMPLE/20240115/us-east-1/lightsail/aws4_request") {
		t.Fatalf("authorization credential scope missing: %s", parts.Authorization)
	}
}

// 头顺序、大小写与多余空格不得影响签名结果。
func TestSignV4HeaderNormalization(t *testing.T) {
	base := signV4("POST", "/", "", [][2]string{
		{"host", "lightsail.eu-west-1.amazonaws.com"},
		{"x-amz-date", "20240302T000000Z"},
	}, []byte(`{}`), "AKIA", "secret", "eu-west-1", "lightsail", "20240302T000000Z")
	messy := signV4("POST", "/", "", [][2]string{
		{"X-Amz-Date", "  20240302T000000Z  "},
		{"Host", "lightsail.eu-west-1.amazonaws.com"},
	}, []byte(`{}`), "AKIA", "secret", "eu-west-1", "lightsail", "20240302T000000Z")
	if base.Signature != messy.Signature {
		t.Fatalf("normalization changed signature: %s vs %s", base.Signature, messy.Signature)
	}
	if base.CanonicalRequest != messy.CanonicalRequest {
		t.Fatalf("normalization changed canonical request")
	}
}

// 能力矩阵：光帆不开放定时开关机与保活（开关机会换动态 IP），
// 也不查余额；支持换 IP 与入/出向拆分。
func TestLightsailCapabilities(t *testing.T) {
	caps := provider.CapabilitiesFor(domain.ProviderAWSLightsail)
	if caps.ScheduledPower {
		t.Fatal("lightsail must not support scheduled_power")
	}
	if caps.SpotKeepAlive {
		t.Fatal("lightsail must not support spot_keep_alive")
	}
	if caps.BalanceQuery {
		t.Fatal("lightsail must not support balance_query")
	}
	if !caps.InstancePower || !caps.ThresholdStop || !caps.IPRotate || !caps.UsageSplitInOut {
		t.Fatalf("unexpected lightsail capabilities: %+v", caps)
	}
	if caps.QuotaScope != "instance" {
		t.Fatalf("lightsail quota scope = %q, want instance", caps.QuotaScope)
	}
}

// 账单类接口必须在不发网络请求的前提下返回 ErrUnsupported。
func TestLightsailBillingUnsupported(t *testing.T) {
	client := NewClient()
	account := domain.Account{Provider: domain.ProviderAWSLightsail, RegionID: "us-east-1", InstanceID: "web-1"}
	if _, err := client.GetAccountBalance(t.Context(), account, "secret"); err != provider.ErrUnsupported {
		t.Fatalf("GetAccountBalance err = %v, want ErrUnsupported", err)
	}
	if _, err := client.GetInstanceBill(t.Context(), account, "secret", "2024-01"); err != provider.ErrUnsupported {
		t.Fatalf("GetInstanceBill err = %v, want ErrUnsupported", err)
	}
}

// 额度口径：AWS 十进制 GB 先转字节再转 GiB，与本项目口径一致。
func TestQuotaConversionToGiB(t *testing.T) {
	// Nano 套餐 1024 GB（十进制）= 953.674 GiB。
	quota := bundleQuotaGBForRegion("nano_1_0", "us-east-1")
	if quota == nil {
		t.Fatal("nano_1_0 must map to a quota")
	}
	if got := *quota; got < 953.67 || got > 953.68 {
		t.Fatalf("nano quota = %.4f GiB, want ~953.674", got)
	}
	// 半额度区域：ap-east-1 的 nano 套餐为 512 GB → ~476.84 GiB。
	half := bundleQuotaGBForRegion("nano_1_0", "ap-east-1")
	if half == nil || *half < 476.83 || *half > 476.85 {
		t.Fatalf("half-allowance quota = %v, want ~476.837", half)
	}
	// 未知套餐不得猜测。
	if bundleQuotaGBForRegion("mega_9_9", "us-east-1") != nil {
		t.Fatal("unknown bundle must return nil, not a guessed quota")
	}
}

// 从实例响应里读 gbPerMonthAllocated 时，同样转换成 GiB。
func TestParseAllocatedQuotaGB(t *testing.T) {
	item := map[string]any{
		"networking": map[string]any{
			"monthlyTransfer": map[string]any{"gbPerMonthAllocated": float64(1024)},
		},
	}
	got := parseAllocatedQuotaGB(item)
	if got == nil || *got < 953.67 || *got > 953.68 {
		t.Fatalf("allocated quota = %v, want ~953.674 GiB", got)
	}
	if parseAllocatedQuotaGB(map[string]any{}) != nil {
		t.Fatal("missing field must yield nil")
	}
}

// 账期按 UTC 自然月切分，与阿里云北京时间口径不同。
func TestBillingPeriodIsUTC(t *testing.T) {
	// 北京时间 2024-02-01 07:00 = UTC 2024-01-31 23:00，仍属于 1 月。
	at := time.Date(2024, 2, 1, 7, 0, 0, 0, time.FixedZone("CST", 8*3600))
	monthStart := provider.BillingMonthStart(domain.ProviderAWSLightsail, at.UTC())
	want := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	if !monthStart.Equal(want) {
		t.Fatalf("month start = %v, want %v", monthStart, want)
	}
	if !provider.SameBillingMonth(domain.ProviderAWSLightsail, at, time.Date(2024, 1, 20, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("UTC month comparison should treat Jan 31 and Jan 20 as the same month")
	}
}

// 实例级配额主体必须独立，两台同 AK 实例不得被去重合并。
func TestTrafficScopeKeyIsPerInstance(t *testing.T) {
	first := domain.Account{ID: 1, Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", RegionID: "us-east-1", InstanceID: "web-1"}
	second := domain.Account{ID: 2, Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", RegionID: "us-east-1", InstanceID: "web-2"}
	if provider.TrafficScopeKey(first) == provider.TrafficScopeKey(second) {
		t.Fatal("two lightsail instances sharing an AK must not share a traffic scope")
	}
	// 阿里云仍是账号级共享：同 AK 同流量池去重。
	aliyunA := domain.Account{ID: 1, Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI", RegionID: "cn-hangzhou"}
	aliyunB := domain.Account{ID: 2, Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI", RegionID: "cn-beijing"}
	if provider.TrafficScopeKey(aliyunA) != provider.TrafficScopeKey(aliyunB) {
		t.Fatal("aliyun accounts sharing an AK in the same pool must dedupe")
	}
}

// AWS 官方文档的 SigV4 示例向量（IAM ListUsers），用来交叉校验实现与上游一致。
func TestSignV4OfficialExample(t *testing.T) {
	parts := signV4(
		"GET", "/", "Action=ListUsers&Version=2010-05-08",
		[][2]string{
			{"content-type", "application/x-www-form-urlencoded; charset=utf-8"},
			{"host", "iam.amazonaws.com"},
			{"x-amz-date", "20150830T123600Z"},
		},
		nil,
		"AKIDEXAMPLE",
		"wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
		"us-east-1", "iam", "20150830T123600Z",
	)
	if parts.Signature != "5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7" {
		t.Fatalf("official example signature mismatch: %s", parts.Signature)
	}
	if parts.CredentialScope != "20150830/us-east-1/iam/aws4_request" {
		t.Fatalf("scope mismatch: %s", parts.CredentialScope)
	}
}

// 入/出向必须严格 1:1 配对：任一侧缺时间戳就报错，并保留上次数据而不是给出偏低的总量。
func TestPairDailyRequiresCompleteMetrics(t *testing.T) {
	start := int64(0)
	end := int64(3 * 86_400)

	in := []metricPoint{{Timestamp: 0, Sum: 1024}, {Timestamp: 86_400, Sum: 2048}}
	out := []metricPoint{{Timestamp: 0, Sum: 512}, {Timestamp: 86_400, Sum: 256}}
	buckets, err := pairDaily(in, out, start, end)
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 2 {
		t.Fatalf("buckets = %d, want 2", len(buckets))
	}
	if buckets[0].inBytes != 1024 || buckets[0].outBytes != 512 {
		t.Fatalf("first day = %+v", buckets[0])
	}

	// 缺一个出向点：必须报错，而不是返回只有半天数据的总量。
	if _, err := pairDaily(in, out[:1], start, end); err == nil {
		t.Fatal("missing outgoing point must fail pairing")
	}
	// 缺一个入向点同理。
	if _, err := pairDaily(in[:1], out, start, end); err == nil {
		t.Fatal("missing incoming point must fail pairing")
	}
	// 重复时间戳属于数据异常。
	if _, err := pairDaily(append(in, metricPoint{Timestamp: 0, Sum: 1}), out, start, end); err == nil {
		t.Fatal("duplicate timestamp must fail pairing")
	}
}

// 超出窗口的点直接丢弃，不参与配对（月度起点之后的桶才是本月用量）。
func TestPairDailyDropsOutOfWindowPoints(t *testing.T) {
	start := int64(86_400)
	end := int64(3 * 86_400)
	in := []metricPoint{{Timestamp: 0, Sum: 9999}, {Timestamp: 86_400, Sum: 1024}}
	out := []metricPoint{{Timestamp: 0, Sum: 9999}, {Timestamp: 86_400, Sum: 1024}}
	buckets, err := pairDaily(in, out, start, end)
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 1 || buckets[0].inBytes != 1024 {
		t.Fatalf("buckets = %+v", buckets)
	}
}

// 小时序列按「当月累计」倒推：最后一点等于当前月累计总量，向前逐点减去该小时用量。
func TestHourlyCumulativeBackfillsFromMonthTotal(t *testing.T) {
	periodStart := int64(0)
	currentHour := int64(5 * 3600)
	// 当前小时（第 5 小时）用掉 3 GiB，第 4 小时 2 GiB，第 3 小时 1 GiB，
	// 之前用掉 4 GiB，合计 10 GiB。
	buckets := []hourlyBucket{
		{hourSec: 3 * 3600, bytes: 1 << 30},
		{hourSec: 4 * 3600, bytes: 2 << 30},
		{hourSec: 5 * 3600, bytes: 3 << 30},
	}
	points := buildHourlyCumulative(buckets, 10, periodStart, currentHour+60)
	if len(points) < 3 {
		t.Fatalf("expected at least 3 points, got %d", len(points))
	}
	last := points[len(points)-1]
	if last.At.Unix() != currentHour {
		t.Fatalf("last point at %v, want hour %d", last.At, currentHour)
	}
	if last.Traffic != 10 {
		t.Fatalf("last cumulative = %v, want current month total 10", last.Traffic)
	}
	prev := points[len(points)-2]
	if diff := last.Traffic - prev.Traffic; diff < 2.99 || diff > 3.01 {
		t.Fatalf("hour over hour delta = %v, want ~3 GiB (the usage of the latest hour)", diff)
	}
	// 倒推到最早的小时桶处：再往前减掉第 4 小时的 2 GiB。
	first := points[0]
	if first.At.Unix() != 3*3600 {
		t.Fatalf("first point at %v, want hour 3", first.At)
	}
	if first.Traffic < 4.99 || first.Traffic > 5.01 {
		t.Fatalf("first cumulative = %v, want 5 (10 - 3 - 2)", first.Traffic)
	}
}

// 小时桶之和略高于天粒度总计时（CloudWatch 聚合延迟），倒推值不得为负。
func TestHourlyCumulativeClampsNegativeAtZero(t *testing.T) {
	periodStart := int64(0)
	currentHour := int64(2 * 3600)
	buckets := []hourlyBucket{
		{hourSec: 1 * 3600, bytes: 2 << 30},
		{hourSec: 2 * 3600, bytes: 3 << 30},
	}
	points := buildHourlyCumulative(buckets, 1.5, periodStart, currentHour+60)
	for _, point := range points {
		if point.Traffic < 0 {
			t.Fatalf("cumulative traffic went negative: %+v", point)
		}
	}
}

// 时间戳兼容 Unix 毫秒与 ISO8601 两种形态。
func TestParseTimestampFormats(t *testing.T) {
	seconds, ok := parseTimestamp(float64(1_700_000_000))
	if !ok || seconds != 1_700_000_000 {
		t.Fatalf("unix seconds parsed = %v ok=%v", seconds, ok)
	}
	millis, ok := parseTimestamp(float64(1_700_000_000_000))
	if !ok || millis != 1_700_000_000 {
		t.Fatalf("unix millis parsed = %v ok=%v", millis, ok)
	}
	iso, ok := parseTimestamp("2024-01-15T12:00:00Z")
	if !ok || iso != 1_705_320_000 {
		t.Fatalf("iso parsed = %v ok=%v", iso, ok)
	}
	if _, ok := parseTimestamp("not a timestamp"); ok {
		t.Fatal("garbage must fail")
	}
}

// 实例解析：状态映射、静态 IP 标记、IPv6 去前缀、bundle 兜底额度。
func TestParseInstanceFields(t *testing.T) {
	item := map[string]any{
		"state":           map[string]any{"name": "running"},
		"publicIpAddress": "203.0.113.7",
		"isStaticIp":      true,
		"blueprintName":   "debian_12",
		"ipv6Addresses":   []any{"2001:db8::1/128"},
		"bundleId":        "nano_1_0",
		"location":        map[string]any{"regionName": "us-east-1"},
	}
	details := parseInstance(item, "")
	if details.Status != domain.StatusRunning {
		t.Fatalf("status = %q", details.Status)
	}
	if details.PublicIP != "203.0.113.7" || details.PublicIPv6 != "2001:db8::1" {
		t.Fatalf("addresses = %q / %q", details.PublicIP, details.PublicIPv6)
	}
	if !details.StaticIP {
		t.Fatal("isStaticIp must map to StaticIP")
	}
	if details.OSName != "debian_12" {
		t.Fatalf("os = %q", details.OSName)
	}
	if details.BundleID != "nano_1_0" {
		t.Fatalf("bundle_id = %q, want nano_1_0", details.BundleID)
	}
	if details.QuotaGB == nil || *details.QuotaGB < 953.67 || *details.QuotaGB > 953.68 {
		t.Fatalf("quota = %v, want ~953.674 GiB from bundle table", details.QuotaGB)
	}
	// 未知状态不得猜成 Running。
	stopped := parseInstance(map[string]any{"state": map[string]any{"name": "stopped"}}, "us-east-1")
	if stopped.Status != domain.StatusStopped {
		t.Fatalf("stopped status = %q", stopped.Status)
	}
	if stopped.BundleID != "" {
		t.Fatalf("stopped bundle_id = %q, want empty", stopped.BundleID)
	}
}

// 错误脱敏：上游回显的凭据、URL、Signature 一律不能进日志或界面。
func TestSanitizeErrorHidesCredentialMaterial(t *testing.T) {
	raw := newAPIError("AccessDeniedException", "request https://lightsail.us-east-1.amazonaws.com/ Signature=abcdef", 403)
	clean := sanitizeError(raw, "AKIAEXAMPLE", "supersecret")
	if strings.Contains(clean.Error(), "lightsail.us-east-1") || strings.Contains(clean.Error(), "Signature") {
		t.Fatalf("credential material leaked: %v", clean)
	}
	secretErr := sanitizeError(errors.New("failed with key AKIAEXAMPLE in body"), "AKIAEXAMPLE")
	if strings.Contains(secretErr.Error(), "AKIAEXAMPLE") {
		t.Fatalf("access key leaked: %v", secretErr)
	}
	// 超长错误被截断。
	long := strings.Repeat("x", 500)
	if got := sanitizeError(errors.New(long)).Error(); len([]rune(got)) > 301 {
		t.Fatalf("long error not truncated: %d runes", len([]rune(got)))
	}
}

// 换 IP 前置校验：静态 IP / 非运行 / 纯 IPv6 都要在发写请求前拒绝。
func TestDynamicIPv4Guards(t *testing.T) {
	if _, err := dynamicIPv4(map[string]any{
		"state": map[string]any{"name": "stopped"}, "publicIpAddress": "203.0.113.7",
	}); err == nil {
		t.Fatal("stopped instance must reject rotate-ip")
	}
	if _, err := dynamicIPv4(map[string]any{
		"state": map[string]any{"name": "running"}, "isStaticIp": true, "publicIpAddress": "203.0.113.7",
	}); err == nil {
		t.Fatal("static IP must reject rotate-ip")
	}
	if _, err := dynamicIPv4(map[string]any{
		"state": map[string]any{"name": "running"}, "ipAddressType": "ipv6",
	}); err == nil {
		t.Fatal("ipv6-only instance must reject rotate-ip")
	}
	ip, err := dynamicIPv4(map[string]any{
		"state": map[string]any{"name": "running"}, "publicIpAddress": "203.0.113.7",
	})
	if err != nil || ip != "203.0.113.7" {
		t.Fatalf("ip=%q err=%v", ip, err)
	}
}

// operations 数组缺失 / 为空 / 状态未知都必须失败 —— 否则 AWS 的意外响应体
// 会被当成「已受理」，界面显示成功而实例其实没动。
func TestOperationStateIsStrict(t *testing.T) {
	for name, reply := range map[string]map[string]any{
		"no array": {},
		"empty":    {"operations": []any{}},
		"unknown":  {"operations": []any{map[string]any{"status": "Weird"}}},
		"not obj":  {"operations": []any{"Failed"}},
	} {
		if _, err := operationState(reply, "StopInstance"); err == nil {
			t.Errorf("%s: must be rejected", name)
		}
	}
	// Failed 必须带出 OperationFailed。
	_, err := operationState(map[string]any{"operations": []any{map[string]any{"status": "Failed"}}}, "StopInstance")
	if err == nil {
		t.Fatal("Failed operation must surface an error")
	}
	if apiErr, ok := err.(*apiError); !ok || apiErr.Code != "OperationFailed" {
		t.Fatalf("failed operation error = %v, want apiError OperationFailed", err)
	}
	// Succeeded / Completed 且 terminal -> 已结束，不需要轮询。
	if pending, err := operationState(map[string]any{"operations": []any{map[string]any{"status": "Completed", "isTerminal": true}}}, "StopInstance"); err != nil || pending {
		t.Fatalf("Completed terminal: pending=%v err=%v, want done", pending, err)
	}
	// NotStarted / Started / Succeeded-with-isTerminal-false -> 仍在进行。
	for _, op := range []map[string]any{
		{"status": "NotStarted"},
		{"status": "Started"},
		{"status": "Succeeded", "isTerminal": false},
	} {
		pending, err := operationState(map[string]any{"operations": []any{op}}, "StopInstance")
		if err != nil {
			t.Fatalf("%v: unexpected error %v", op, err)
		}
		if !pending {
			t.Errorf("%v: must be treated as pending", op)
		}
	}
}

type mockRoundTripFunc func(*http.Request) (*http.Response, error)

func (f mockRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func mockJSONResponse(status int, payload any) *http.Response {
	raw, _ := json.Marshal(payload)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/x-amz-json-1.1"}},
		Body:       io.NopCloser(bytes.NewReader(raw)),
	}
}

func newMockRotateClient(t *testing.T, handler func(action, body string) *http.Response) (*Client, *[]time.Duration) {
	t.Helper()
	var slept []time.Duration
	c := &Client{
		httpClient: &http.Client{
			Transport: mockRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				target := req.Header.Get("X-Amz-Target")
				action := strings.TrimPrefix(target, targetPrefix+".")
				bodyBytes, _ := io.ReadAll(req.Body)
				return handler(action, string(bodyBytes)), nil
			}),
		},
		sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			return nil
		},
		pollDelays:      []time.Duration{time.Millisecond, time.Millisecond},
		startPollDelays: []time.Duration{time.Millisecond, time.Millisecond},
	}
	return c, &slept
}

func rotateBackoffs(slept []time.Duration) []time.Duration {
	var out []time.Duration
	for _, d := range slept {
		if d >= time.Second {
			out = append(out, d)
		}
	}
	return out
}

func TestRotateIPRetriesStartAfterTransientFailure(t *testing.T) {
	account := domain.Account{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-TEST", RegionID: "us-east-1", InstanceID: "web-1"}
	var actions []string
	var startCalls, stopCalls int
	client, slept := newMockRotateClient(t, func(action, body string) *http.Response {
		actions = append(actions, action)
		switch action {
		case "GetInstance":
			switch startCalls {
			case 0:
				if stopCalls == 0 {
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "running"}, "publicIpAddress": "203.0.113.1"}})
				}
				return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "stopped"}}})
			case 1:
				return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "stopped"}}})
			default:
				return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "running"}, "publicIpAddress": "198.51.100.2"}})
			}
		case "StopInstance":
			stopCalls++
			if strings.Contains(body, "force") {
				t.Fatalf("StopInstance must never send force: %s", body)
			}
			return mockJSONResponse(200, map[string]any{"operations": []any{map[string]any{"status": "Started"}}})
		case "StartInstance":
			startCalls++
			if startCalls == 1 {
				return mockJSONResponse(500, map[string]any{"__type": "ServiceException", "message": "temporary error"})
			}
			return mockJSONResponse(200, map[string]any{"operations": []any{map[string]any{"status": "Started"}}})
		default:
			t.Fatalf("unexpected action: %s", action)
			return nil
		}
	})

	rotated, err := client.RotateIP(t.Context(), account, "secret")
	if err != nil {
		t.Fatalf("RotateIP failed unexpectedly: %v", err)
	}
	if rotated.OldIP != "203.0.113.1" || rotated.NewIP != "198.51.100.2" {
		t.Fatalf("rotated = %+v, want 203.0.113.1 -> 198.51.100.2", rotated)
	}
	if stopCalls != 1 || startCalls != 2 {
		t.Fatalf("calls stop=%d start=%d, want 1 and 2 (actions=%v)", stopCalls, startCalls, actions)
	}
	if got := rotateBackoffs(*slept); !slices.Equal(got, []time.Duration{5 * time.Second}) {
		t.Fatalf("retry backoffs = %v, want [5s]", got)
	}
}

func TestRotateIPStateAwareStartRecoveryAvoidsDuplicateStart(t *testing.T) {
	account := domain.Account{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-TEST", RegionID: "us-east-1", InstanceID: "web-1"}

	t.Run("already running returns new IP without StartInstance", func(t *testing.T) {
		var getCalls, startCalls int
		client, _ := newMockRotateClient(t, func(action, _ string) *http.Response {
			switch action {
			case "GetInstance":
				getCalls++
				switch getCalls {
				case 1:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "running"}, "publicIpAddress": "203.0.113.1"}})
				case 2:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "stopped"}}})
				case 3:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "stopped"}}})
				default:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "running"}, "publicIpAddress": "198.51.100.9"}})
				}
			case "StopInstance":
				return mockJSONResponse(200, map[string]any{"operations": []any{map[string]any{"status": "Started"}}})
			case "StartInstance":
				startCalls++
				return mockJSONResponse(200, map[string]any{"operations": []any{map[string]any{"status": "Failed"}}})
			default:
				t.Fatalf("unexpected action: %s", action)
				return nil
			}
		})
		rotated, err := client.RotateIP(t.Context(), account, "secret")
		if err != nil {
			t.Fatalf("RotateIP failed: %v", err)
		}
		if rotated.NewIP != "198.51.100.9" || startCalls != 1 {
			t.Fatalf("rotated=%+v startCalls=%d, want 198.51.100.9 and 1", rotated, startCalls)
		}
	})

	t.Run("pending polls without duplicate StartInstance", func(t *testing.T) {
		var getCalls, startCalls int
		client, _ := newMockRotateClient(t, func(action, _ string) *http.Response {
			switch action {
			case "GetInstance":
				getCalls++
				switch getCalls {
				case 1:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "running"}, "publicIpAddress": "203.0.113.1"}})
				case 2:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "stopped"}}})
				case 3:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "pending"}}})
				default:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "running"}, "publicIpAddress": "198.51.100.7"}})
				}
			case "StopInstance":
				return mockJSONResponse(200, map[string]any{"operations": []any{map[string]any{"status": "Started"}}})
			case "StartInstance":
				startCalls++
				return mockJSONResponse(200, map[string]any{"operations": []any{map[string]any{"status": "Started"}}})
			default:
				t.Fatalf("unexpected action: %s", action)
				return nil
			}
		})
		rotated, err := client.RotateIP(t.Context(), account, "secret")
		if err != nil {
			t.Fatalf("RotateIP failed: %v", err)
		}
		if rotated.NewIP != "198.51.100.7" || startCalls != 0 {
			t.Fatalf("rotated=%+v startCalls=%d, want 198.51.100.7 and 0", rotated, startCalls)
		}
	})

	t.Run("stopping waits for stopped before StartInstance", func(t *testing.T) {
		var getCalls, startCalls int
		client, slept := newMockRotateClient(t, func(action, _ string) *http.Response {
			switch action {
			case "GetInstance":
				getCalls++
				switch getCalls {
				case 1:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "running"}, "publicIpAddress": "203.0.113.1"}})
				case 2:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "stopped"}}})
				case 3:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "stopping"}}})
				case 4:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "stopped"}}})
				default:
					return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "running"}, "publicIpAddress": "198.51.100.5"}})
				}
			case "StopInstance":
				return mockJSONResponse(200, map[string]any{"operations": []any{map[string]any{"status": "Started"}}})
			case "StartInstance":
				startCalls++
				return mockJSONResponse(200, map[string]any{"operations": []any{map[string]any{"status": "Started"}}})
			default:
				t.Fatalf("unexpected action: %s", action)
				return nil
			}
		})
		rotated, err := client.RotateIP(t.Context(), account, "secret")
		if err != nil {
			t.Fatalf("RotateIP failed: %v", err)
		}
		if rotated.NewIP != "198.51.100.5" || startCalls != 1 {
			t.Fatalf("rotated=%+v startCalls=%d, want 198.51.100.5 and 1", rotated, startCalls)
		}
		if got := rotateBackoffs(*slept); !slices.Equal(got, []time.Duration{5 * time.Second}) {
			t.Fatalf("retry backoffs = %v, want [5s]", got)
		}
	})
}

func TestRotateIPRetryExhaustedReturnsManualStartError(t *testing.T) {
	account := domain.Account{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-TEST", RegionID: "us-east-1", InstanceID: "web-1"}
	var stopCalls, startCalls int
	client, slept := newMockRotateClient(t, func(action, _ string) *http.Response {
		switch action {
		case "GetInstance":
			if stopCalls == 0 {
				return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "running"}, "publicIpAddress": "203.0.113.1"}})
			}
			return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "stopped"}}})
		case "StopInstance":
			stopCalls++
			return mockJSONResponse(200, map[string]any{"operations": []any{map[string]any{"status": "Started"}}})
		case "StartInstance":
			startCalls++
			return mockJSONResponse(200, map[string]any{"operations": []any{map[string]any{"status": "Failed"}}})
		default:
			t.Fatalf("unexpected action: %s", action)
			return nil
		}
	})

	_, err := client.RotateIP(t.Context(), account, "secret")
	if err == nil {
		t.Fatal("expected error when start retries are exhausted")
	}
	if !strings.Contains(err.Error(), "实例可能仍处于停止状态，请立即手动启动") {
		t.Fatalf("unexpected error message: %v", err)
	}
	if startCalls != 3 {
		t.Fatalf("StartInstance calls = %d, want 3", startCalls)
	}
	if got := rotateBackoffs(*slept); !slices.Equal(got, []time.Duration{5 * time.Second, 10 * time.Second}) {
		t.Fatalf("retry backoffs = %v, want [5s 10s]", got)
	}
}

func TestRotateIPStopTimeoutDoesNotForceStop(t *testing.T) {
	account := domain.Account{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA-TEST", RegionID: "us-east-1", InstanceID: "web-1"}
	var stopCalls, startCalls int
	client, _ := newMockRotateClient(t, func(action, body string) *http.Response {
		switch action {
		case "GetInstance":
			if stopCalls == 0 {
				return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "running"}, "publicIpAddress": "203.0.113.1"}})
			}
			return mockJSONResponse(200, map[string]any{"instance": map[string]any{"state": map[string]any{"name": "stopping"}}})
		case "StopInstance":
			stopCalls++
			if strings.Contains(body, "force") {
				t.Fatalf("StopInstance must never send force: %s", body)
			}
			return mockJSONResponse(200, map[string]any{"operations": []any{map[string]any{"status": "Started"}}})
		case "StartInstance":
			startCalls++
			return mockJSONResponse(200, map[string]any{"operations": []any{map[string]any{"status": "Started"}}})
		default:
			t.Fatalf("unexpected action: %s", action)
			return nil
		}
	})

	_, err := client.RotateIP(t.Context(), account, "secret")
	if err == nil {
		t.Fatal("expected stop timeout error")
	}
	if !strings.Contains(err.Error(), "正在停止或已停止") || !strings.Contains(err.Error(), "人工确认") {
		t.Fatalf("stop timeout error must warn user to verify manually: %v", err)
	}
	if stopCalls != 1 || startCalls != 0 {
		t.Fatalf("calls stop=%d start=%d, want 1 and 0", stopCalls, startCalls)
	}
}
