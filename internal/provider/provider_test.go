package provider

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

// 能力矩阵绑定的产品约束：光帆开关机会换动态 IP，所以必须关掉 scheduled_power 与
// spot_keep_alive；且只有 balance_query 为真的厂商才允许查余额与账单。
func TestCapabilityMatrixProductConstraints(t *testing.T) {
	aws := CapabilitiesFor(domain.ProviderAWSLightsail)
	if aws.ScheduledPower || aws.SpotKeepAlive {
		t.Fatalf("lightsail must disable scheduled_power / spot_keep_alive: %+v", aws)
	}
	if aws.BalanceQuery {
		t.Fatal("lightsail must not query billing balance")
	}
	if !aws.IPRotate || !aws.ThresholdStop || !aws.InstancePower || !aws.UsageSplitInOut {
		t.Fatalf("lightsail must keep ip_rotate / threshold_stop / instance_power / usage_split_in_out: %+v", aws)
	}

	aliyun := CapabilitiesFor(domain.ProviderAliyunCDT)
	if !aliyun.ScheduledPower || !aliyun.SpotKeepAlive || !aliyun.BalanceQuery {
		t.Fatalf("aliyun regressed: %+v", aliyun)
	}
	if aliyun.IPRotate || aliyun.UsageSplitInOut {
		t.Fatalf("aliyun must not advertise ip_rotate or usage_split_in_out: %+v", aliyun)
	}
}

// 能力矩阵的字段必须对每个已知厂商都被显式赋值（否则 JSON 里会是零值，前端渲染错乱）。
func TestCapabilityMatrixIsFullyPopulated(t *testing.T) {
	for _, id := range KnownProviders() {
		caps := CapabilitiesFor(id)
		if caps.QuotaScope == "" || caps.PeriodLabel == "" || caps.QuotaUnit == "" {
			t.Errorf("%s: string capability fields must be set: %+v", id, caps)
		}
		if id == domain.ProviderAWSLightsail && caps.QuotaScope != "instance" {
			t.Errorf("lightsail quota scope must be instance, got %q", caps.QuotaScope)
		}
		if id == domain.ProviderAliyunCDT && caps.QuotaScope != "account" {
			t.Errorf("aliyun quota scope must be account, got %q", caps.QuotaScope)
		}
	}
}

// 空 provider 必须兼容为阿里云（老库升级后 provider 列为空的情形）。
func TestNormalizeProviderBackCompat(t *testing.T) {
	if got := NormalizeProvider(""); got != domain.ProviderAliyunCDT {
		t.Fatalf("empty provider normalized to %q", got)
	}
	if got := NormalizeProvider("  "); got != domain.ProviderAliyunCDT {
		t.Fatalf("blank provider normalized to %q", got)
	}
	if got := NormalizeProvider("aws_lightsail"); got != domain.ProviderAWSLightsail {
		t.Fatalf("lightsail provider normalized to %q", got)
	}
	if KnownProvider("gcp") {
		t.Fatal("unknown provider must not be reported as known")
	}
	if !KnownProvider("") {
		t.Fatal("empty provider must be treated as known (aliyun)")
	}
}

// 账期时区：阿里云北京时间、光帆 UTC。跨月边界必须各自独立判定。
func TestBillingLocationPerProvider(t *testing.T) {
	boundary := time.Date(2024, 3, 1, 0, 30, 0, 0, time.UTC)
	// UTC 3 月 1 日 00:30 = 北京时间 3 月 1 日 08:30：两者都属于 3 月。
	if got := BillingMonthStart(domain.ProviderAWSLightsail, boundary); !got.Equal(time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("lightsail month start = %v", got)
	}
	aliyunStart := BillingMonthStart(domain.ProviderAliyunCDT, boundary)
	if !aliyunStart.Equal(time.Date(2024, 2, 29, 16, 0, 0, 0, time.UTC)) {
		t.Fatalf("aliyun month start = %v (expected 2024-02-29T16:00Z = 北京 3 月 1 日零点)", aliyunStart)
	}
	// UTC 2 月 29 23:00 与 3 月 1 00:30 在光帆跨月、在阿里云同月（北京都是 3 月 1 日）。
	before := time.Date(2024, 2, 29, 23, 0, 0, 0, time.UTC)
	if SameBillingMonth(domain.ProviderAWSLightsail, before, boundary) {
		t.Fatal("lightsail: Feb 29 and Mar 1 (UTC) must be different billing months")
	}
	if !SameBillingMonth(domain.ProviderAliyunCDT, before, boundary) {
		t.Fatal("aliyun: Feb 29 23:00 UTC (Mar 1 CST) and Mar 1 00:30 UTC must be the same billing month")
	}
}

// 光帆额度主体必须按实例独立，否则两台同 AK 实例会被误判为共用配额。
func TestTrafficScopeKeyPerProvider(t *testing.T) {
	awsA := domain.Account{ID: 7, Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", RegionID: "us-east-1", InstanceID: "web-1"}
	awsB := domain.Account{ID: 8, Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", RegionID: "us-east-1", InstanceID: "web-2"}
	if TrafficScopeKey(awsA) == TrafficScopeKey(awsB) {
		t.Fatal("different lightsail instances must have different scopes")
	}
	if got := TrafficScopeKey(awsA); got != "instance:7" {
		t.Fatalf("lightsail scope key = %q, want instance:7", got)
	}
	// 阿里云：同 AK 同流量池 -> 同 scope。
	cnA := domain.Account{ID: 1, Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI", RegionID: "cn-hangzhou"}
	cnB := domain.Account{ID: 2, Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI", RegionID: "cn-beijing"}
	overseas := domain.Account{ID: 3, Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI", RegionID: "cn-hongkong"}
	if TrafficScopeKey(cnA) != TrafficScopeKey(cnB) {
		t.Fatal("same aliyun AK in the same pool must share scope")
	}
	if TrafficScopeKey(cnA) == TrafficScopeKey(overseas) {
		t.Fatal("aliyun domestic and international pools must be distinct scopes")
	}
	if scope := TrafficScopeKey(domain.Account{Provider: domain.ProviderAliyunCDT}); scope != "" {
		t.Fatalf("aliyun account without AK should yield empty scope, got %q", scope)
	}
}

// Scope 签名：阿里云同流量池内改地域不清历史（跨池会清）；光帆改实例名必须清历史。
func TestTrafficScopeSignatureDistinguishesProviders(t *testing.T) {
	// 阿里云：cn-hongkong 与 ap-southeast-1 同属海外池，签名相同（不因改地域清历史）。
	aliyunHK := TrafficScopeSignature(domain.ProviderAliyunCDT, "LTAI", "cn-hongkong", "i-1")
	aliyunSG := TrafficScopeSignature(domain.ProviderAliyunCDT, "LTAI", "ap-southeast-1", "i-2")
	if aliyunHK != aliyunSG {
		t.Fatal("aliyun region change inside the same pool must not change scope signature")
	}
	// 但国内池是独立额度主体，签名必须不同。
	aliyunHZ := TrafficScopeSignature(domain.ProviderAliyunCDT, "LTAI", "cn-hangzhou", "i-3")
	if aliyunHK == aliyunHZ {
		t.Fatal("aliyun domestic vs international pools must have different scope signatures")
	}
	aws1 := TrafficScopeSignature(domain.ProviderAWSLightsail, "AKIA", "us-east-1", "web-1")
	aws2 := TrafficScopeSignature(domain.ProviderAWSLightsail, "AKIA", "us-east-1", "web-2")
	if aws1 == aws2 {
		t.Fatal("lightsail instance rename must change scope signature")
	}
	if aws1 == aliyunHK {
		t.Fatal("different providers must never share a scope signature")
	}
	if TrafficScopeSignature("", "LTAI", "cn-hongkong", "i-1") != aliyunHK {
		t.Fatal("empty provider must match aliyun signature")
	}
}

// 注册表：按厂商路由，未知或未注册厂商 fail-closed 返回 nil。
func TestRegistryRouting(t *testing.T) {
	aliyunClient := &fakeClient{id: domain.ProviderAliyunCDT}
	awsClient := &fakeClient{id: domain.ProviderAWSLightsail}
	registry := NewRegistry(aliyunClient, awsClient)

	if got := registry.For(domain.Account{Provider: domain.ProviderAWSLightsail}); got != awsClient {
		t.Fatalf("lightsail routed to %v", got)
	}
	if got := registry.For(domain.Account{Provider: domain.ProviderAliyunCDT}); got != aliyunClient {
		t.Fatalf("aliyun routed to %v", got)
	}
	// 空 provider 兼容为阿里云。
	if got := registry.For(domain.Account{}); got != aliyunClient {
		t.Fatalf("empty provider routed to %v", got)
	}
	// 未知厂商必须 fail-closed 返回 nil，不得回退到阿里云。
	if got := registry.For(domain.Account{Provider: "unknown_provider"}); got != nil {
		t.Fatalf("unknown provider routed to %v, expected nil", got)
	}
	empty := NewRegistry()
	if got := empty.For(domain.Account{Provider: domain.ProviderAWSLightsail}); got != nil {
		t.Fatalf("empty registry must return nil, got %v", got)
	}
	if got := empty.For(domain.Account{Provider: domain.ProviderAliyunCDT}); got != nil {
		t.Fatalf("empty registry must return nil for aliyun, got %v", got)
	}
}

func TestRegistryLookupAndEnabledCheck(t *testing.T) {
	ctx := context.Background()
	aliyunClient := &fakeClient{id: domain.ProviderAliyunCDT}
	awsClient := &fakeClient{id: domain.ProviderAWSLightsail}
	reg := NewRegistry(aliyunClient, awsClient)

	// 未注入谓词时阿里云默认启用，光帆默认关闭（fail-closed）。
	if got, err := reg.Lookup(ctx, domain.Account{}); err != nil || got != aliyunClient {
		t.Fatalf("aliyun lookup = %v, %v", got, err)
	}
	if _, err := reg.Lookup(ctx, domain.Account{Provider: domain.ProviderAWSLightsail}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("default lightsail lookup err = %v, want ErrDisabled", err)
	}
	if _, err := reg.Lookup(ctx, domain.Account{Provider: "unknown_cloud"}); !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("unknown lookup err = %v, want ErrUnknownProvider", err)
	}

	// 注入错误谓词必须向上透传，不得吞错当关闭。
	boom := errors.New("sqlite read error")
	reg.WithEnabledCheck(func(context.Context, string) (bool, error) { return false, boom })
	if _, err := reg.IsEnabled(ctx, domain.ProviderAWSLightsail); !errors.Is(err, boom) {
		t.Fatalf("IsEnabled swallowed error: %v", err)
	}
	if _, err := reg.Lookup(ctx, domain.Account{Provider: domain.ProviderAWSLightsail}); !errors.Is(err, boom) {
		t.Fatalf("Lookup swallowed error: %v", err)
	}

	// 启用后正常路由。
	reg.WithEnabledCheck(func(_ context.Context, id string) (bool, error) {
		return id == domain.ProviderAWSLightsail, nil
	})
	if got, err := reg.Lookup(ctx, domain.Account{Provider: domain.ProviderAWSLightsail}); err != nil || got != awsClient {
		t.Fatalf("enabled lightsail lookup = %v, %v", got, err)
	}
	if got := ExtensionSettingKey(domain.ProviderAWSLightsail); got != "ext_enabled_aws_lightsail" {
		t.Fatalf("ExtensionSettingKey = %q", got)
	}
}

func TestUnknownProviderDefaultsFailClosed(t *testing.T) {
	if caps := CapabilitiesFor("unknown_cloud"); caps != (domain.Capabilities{}) {
		t.Fatalf("unknown provider capabilities must be zero value, got %+v", caps)
	}
	if caps := CapabilitiesFor(""); !caps.ScheduledPower || !caps.BalanceQuery {
		t.Fatalf("empty provider must remain aliyun capabilities, got %+v", caps)
	}
	if regions := Regions("unknown_cloud"); len(regions) != 0 {
		t.Fatalf("unknown provider regions must be empty, got %+v", regions)
	}
	if got := DisplayName("unknown_cloud"); got != "unknown_cloud" {
		t.Fatalf("unknown provider DisplayName = %q, want raw id", got)
	}
	if SupportsShutdownMode("unknown_cloud") {
		t.Fatal("unknown provider must not support shutdown mode")
	}
	if RequiresInstanceName("unknown_cloud") {
		t.Fatal("unknown provider must not require instance name")
	}
	if got := BillingLocation("unknown_cloud"); got != time.UTC {
		t.Fatalf("unknown provider BillingLocation = %v, want UTC", got)
	}
	if err := ValidateAccount(domain.Account{Provider: "unknown_cloud", AccessKeyID: "AK", RegionID: "us-east-1"}); !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("ValidateAccount unknown err = %v, want ErrUnknownProvider", err)
	}
	unknownScope := TrafficScopeKey(domain.Account{ID: 3, Provider: "unknown_cloud", AccessKeyID: "LTAI", RegionID: "cn-hongkong"})
	aliyunScope := TrafficScopeKey(domain.Account{ID: 3, Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI", RegionID: "cn-hongkong"})
	if unknownScope == aliyunScope {
		t.Fatal("unknown provider scope key must not collide with aliyun")
	}
	unknownSig := TrafficScopeSignature("unknown_cloud", "LTAI", "cn-hongkong", "i-1")
	aliyunSig := TrafficScopeSignature(domain.ProviderAliyunCDT, "LTAI", "cn-hongkong", "i-1")
	if unknownSig == aliyunSig {
		t.Fatal("unknown provider scope signature must not collide with aliyun")
	}
}

// 地域：光帆地域表必须包含半额度区域，且中文标签不能退回原始 ID。
func TestRegionMetadata(t *testing.T) {
	regions := Regions(domain.ProviderAWSLightsail)
	if len(regions) == 0 {
		t.Fatal("lightsail regions must not be empty")
	}
	found := false
	for _, region := range regions {
		if region.Label == region.Value {
			t.Errorf("region %q has no localized label", region.Value)
		}
		if region.Value == "ap-east-1" {
			found = true
			if region.Label == "" {
				t.Error("ap-east-1 must have a label")
			}
		}
	}
	if !found {
		t.Fatal("lightsail regions must include ap-east-1")
	}
	if got := RegionName(domain.ProviderAWSLightsail, "ap-northeast-1"); got == "ap-northeast-1" {
		t.Fatalf("lightsail region name not localized: %q", got)
	}
	if got := RegionName(domain.ProviderAWSLightsail, "nowhere-1"); got != "nowhere-1" {
		t.Fatalf("unknown region should echo the raw id, got %q", got)
	}
	// 阿里云地域表保持原有中文名。
	if got := RegionName(domain.ProviderAliyunCDT, "cn-hongkong"); got != "中国香港" {
		t.Fatalf("aliyun hongkong name = %q", got)
	}
}

// Meta 下发给前端：每个厂商都必须带凭据描述、地域表、实例标签与配额模式。
func TestMetaIsCompleteForFrontend(t *testing.T) {
	metas := Meta()
	if len(metas) != len(KnownProviders()) {
		t.Fatalf("Meta() has %d entries, KnownProviders has %d", len(metas), len(KnownProviders()))
	}
	for _, meta := range metas {
		if meta.Name == "" || meta.InstanceLabel == "" || meta.InstancePlaceholder == "" {
			t.Errorf("%s: missing display strings: %+v", meta.ID, meta)
		}
		if len(meta.Credentials) < 2 {
			t.Errorf("%s: expected access key + secret fields, got %d", meta.ID, len(meta.Credentials))
		}
		if len(meta.Regions) == 0 {
			t.Errorf("%s: no regions", meta.ID)
		}
		if meta.QuotaMode != "manual" && meta.QuotaMode != "auto" {
			t.Errorf("%s: unexpected quota mode %q", meta.ID, meta.QuotaMode)
		}
		if meta.ID == domain.ProviderAWSLightsail && meta.SiteTypeEnabled {
			t.Error("lightsail has no CN/international site distinction")
		}
		if meta.ID == domain.ProviderAWSLightsail && meta.ShutdownModeEnabled {
			t.Error("lightsail has a single stop action, no shutdown mode")
		}
	}
}

// 阿里云流量池判定（CDT 只按国内 / 海外分池）。
func TestAliyunTrafficClass(t *testing.T) {
	for region, want := range map[string]string{
		"cn-hangzhou":    "china",
		"cn-beijing":     "china",
		"cn-hongkong":    "international",
		"ap-southeast-1": "international",
		"us-east-1":      "international",
	} {
		if got := AliyunTrafficClass(region); got != want {
			t.Errorf("AliyunTrafficClass(%q) = %q, want %q", region, got, want)
		}
	}
}

type fakeClient struct {
	id string
}

func (f *fakeClient) ID() string { return f.id }

func (f *fakeClient) GetUsage(context.Context, domain.Account, string, UsageOptions) (domain.UsageReading, error) {
	return domain.UsageReading{}, nil
}

func (f *fakeClient) GetInstanceStatus(context.Context, domain.Account, string) (string, error) {
	return domain.StatusRunning, nil
}

func (f *fakeClient) GetInstanceDetails(context.Context, domain.Account, string) (domain.InstanceDetails, error) {
	return domain.InstanceDetails{}, nil
}

func (f *fakeClient) ControlInstance(context.Context, domain.Account, string, string, string) error {
	return nil
}

func (f *fakeClient) GetAccountBalance(context.Context, domain.Account, string) (domain.BillingBalance, error) {
	return domain.BillingBalance{}, nil
}

func (f *fakeClient) GetInstanceBill(context.Context, domain.Account, string, string) (domain.BillingBill, error) {
	return domain.BillingBill{}, nil
}

func (f *fakeClient) RotateIP(context.Context, domain.Account, string) (domain.RotatedIP, error) {
	return domain.RotatedIP{}, ErrUnsupported
}

// 账号校验规则：两类厂商的必填项不同（光帆必须有实例名称，阿里云可以留空）。
func TestValidateAccountRules(t *testing.T) {
	aliyun := domain.Account{Provider: domain.ProviderAliyunCDT, AccessKeyID: "LTAI", RegionID: "cn-hongkong"}
	if err := ValidateAccount(aliyun); err != nil {
		t.Fatalf("aliyun account without instance id must be valid: %v", err)
	}
	aws := domain.Account{Provider: domain.ProviderAWSLightsail, AccessKeyID: "AKIA", RegionID: "us-east-1", InstanceID: "web-1"}
	if err := ValidateAccount(aws); err != nil {
		t.Fatalf("valid lightsail account rejected: %v", err)
	}
	noName := aws
	noName.InstanceID = ""
	if err := ValidateAccount(noName); err == nil {
		t.Fatal("lightsail account without instance name must be rejected")
	}
	for _, bad := range []string{"a", "-web", "web-", "we b", "web/1", strings.Repeat("x", 256)} {
		candidate := aws
		candidate.InstanceID = bad
		if err := ValidateAccount(candidate); err == nil {
			t.Errorf("instance name %q must be rejected", bad)
		}
	}
	missingKey := aws
	missingKey.AccessKeyID = "  "
	if err := ValidateAccount(missingKey); err == nil {
		t.Fatal("missing access key must be rejected")
	}
	missingRegion := aws
	missingRegion.RegionID = ""
	if err := ValidateAccount(missingRegion); err == nil {
		t.Fatal("missing region must be rejected")
	}
	badRegion := aws
	badRegion.RegionID = "US EAST 1"
	if err := ValidateAccount(badRegion); err == nil {
		t.Fatal("malformed region must be rejected")
	}
	// 大写区域会被归一化后通过（前端可能回显大写）。
	upper := aws
	upper.RegionID = " US-EAST-1 "
	if err := ValidateAccount(upper); err != nil {
		t.Fatalf("uppercase region should normalize: %v", err)
	}
}

// 能力矩阵 JSON 字段集合完整，前端按字段名读取。
func TestCapabilityMatrixMatchesExpectedKeySet(t *testing.T) {
	for _, id := range KnownProviders() {
		caps := CapabilitiesFor(id)
		raw, err := json.Marshal(caps)
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err = json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{
			"traffic_monitor", "quota_scope", "balance_query",
			"instance_power", "scheduled_power", "spot_keep_alive", "threshold_stop",
			"dns_linkage", "usage_split_in_out", "ip_rotate",
			"period_label", "quota_unit",
		} {
			if _, ok := decoded[key]; !ok {
				t.Errorf("%s: capability key %q missing from JSON", id, key)
			}
		}
	}
}
