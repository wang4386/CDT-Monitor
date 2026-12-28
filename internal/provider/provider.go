// Package provider 收敛多云厂商差异。
//
// 上层的引擎、HTTP 路由、DDNS 扩展都只认识三样东西：
// 厂商标识、能力矩阵（domain.Capabilities）、以及配额主体。
// 厂商差异（签名、端点、配额推导、账期时区）必须收敛在各自的 Client 实现里。
//
// 新增厂商时：
//  1. 在 domain 增加 provider 常量；
//  2. 实现 Client 接口；
//  3. 在 CapabilitiesFor 填一张能力表；
//  4. 在 main 里注册到 Registry。
//
// 任何 `if provider == "..."` 出现在本包之外，都是设计事故。
package provider

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

// 哨兵错误：调用方必须用 errors.Is 区分能力不支持、扩展已停用和未知厂商。
var (
	ErrUnsupported     = errors.New("capability unsupported")
	ErrDisabled        = errors.New("provider extension disabled")
	ErrUnknownProvider = errors.New("unknown provider")
)

// ExtensionSettingKey 返回厂商扩展启用状态在 settings 表中的键名。
func ExtensionSettingKey(providerID string) string {
	return "ext_enabled_" + NormalizeProvider(providerID)
}

// UsageOptions 控制用量查询的附加数据。
type UsageOptions struct {
	// IncludeHourly 为真时额外拉取近 24 小时逐小时桶（AWS 光帆用于回填小时图）。
	IncludeHourly bool
}

// Client 是一个云厂商的客户端。所有方法都是无状态的，凭据按调用传入。
type Client interface {
	// ID 返回厂商标识（与 domain.Provider* 常量一致）。
	ID() string
	// GetUsage 读取本账期用量。不支持流量监控时返回 ErrUnsupported。
	GetUsage(ctx context.Context, account domain.Account, secret string, opts UsageOptions) (domain.UsageReading, error)
	// GetInstanceStatus 查询实例状态。
	GetInstanceStatus(ctx context.Context, account domain.Account, secret string) (string, error)
	// GetInstanceDetails 查询实例详情（状态、IP、OS 等）。
	GetInstanceDetails(ctx context.Context, account domain.Account, secret string) (domain.InstanceDetails, error)
	// ControlInstance 开机 / 停机（action 为 start 或 stop）。
	// shutdownMode 仅对阿里云有意义（KeepCharging / StopCharging），其它厂商忽略。
	ControlInstance(ctx context.Context, account domain.Account, secret, action, shutdownMode string) error
	// GetAccountBalance 查询账户余额。不支持余额查询时返回 ErrUnsupported。
	GetAccountBalance(ctx context.Context, account domain.Account, secret string) (domain.BillingBalance, error)
	// GetInstanceBill 查询实例账单。不支持余额查询时返回 ErrUnsupported。
	GetInstanceBill(ctx context.Context, account domain.Account, secret, cycle string) (domain.BillingBill, error)
	// RotateIP 更换公网 IPv4。不支持时返回 ErrUnsupported。
	RotateIP(ctx context.Context, account domain.Account, secret string) (domain.RotatedIP, error)
}

// PowerResultClient 可选接口：由同步轮询至电源终态的厂商实现（如 AWS 光帆），
// 返回终态实例详情（含开机后新分配的动态公网 IPv4），避免引擎写回过时的 Starting / Stopping。
type PowerResultClient interface {
	ControlInstanceWithDetails(ctx context.Context, account domain.Account, secret, action, shutdownMode string) (domain.InstanceDetails, error)
}

// Registry 按厂商标识路由客户端，并可选执行扩展启用状态检查。
type Registry struct {
	clients map[string]Client
	enabled func(context.Context, string) (bool, error)
}

// NewRegistry 构造注册表。未注册厂商 fail-closed 返回 nil。
func NewRegistry(clients ...Client) *Registry {
	reg := &Registry{clients: make(map[string]Client, len(clients))}
	for _, client := range clients {
		if client != nil {
			reg.clients[client.ID()] = client
		}
	}
	return reg
}

// WithEnabledCheck 注入厂商启用状态谓词（如直读 SQLite settings 表）。
// 读设置出错时谓词必须向上返回 error，不得吞错当关闭。
func (r *Registry) WithEnabledCheck(fn func(context.Context, string) (bool, error)) *Registry {
	if r == nil {
		r = NewRegistry()
	}
	r.enabled = fn
	return r
}

// IsEnabled 判断厂商是否启用。空标识按阿里云处理；未知非空厂商返回 ErrUnknownProvider。
// 未注入启用谓词时 fail-closed：仅阿里云默认启用。
func (r *Registry) IsEnabled(ctx context.Context, providerID string) (bool, error) {
	id := NormalizeProvider(providerID)
	if !KnownProvider(id) {
		return false, fmt.Errorf("%w: %s", ErrUnknownProvider, id)
	}
	if id == domain.ProviderAliyunCDT {
		return true, nil
	}
	if r == nil || r.enabled == nil {
		return false, nil
	}
	return r.enabled(ctx, id)
}

// Lookup 校验厂商合法性、启用状态并返回已注册客户端。
func (r *Registry) Lookup(ctx context.Context, account domain.Account) (Client, error) {
	id := NormalizeProvider(account.Provider)
	if !KnownProvider(id) {
		return nil, fmt.Errorf("%w: %s", ErrUnknownProvider, id)
	}
	enabled, err := r.IsEnabled(ctx, id)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, fmt.Errorf("%w: %s", ErrDisabled, DisplayName(id))
	}
	client := r.For(account)
	if client == nil {
		return nil, fmt.Errorf("未配置云厂商客户端: %s", id)
	}
	return client, nil
}

// For 返回 account 对应厂商的客户端。空 provider 视为阿里云（兼容老库升级）。
// 未注册的厂商返回 nil（fail-closed，不得回退到阿里云）。
func (r *Registry) For(account domain.Account) Client {
	id := NormalizeProvider(account.Provider)
	if r == nil {
		return nil
	}
	return r.clients[id]
}

// NormalizeProvider 归一化厂商标识；空值按阿里云处理（老库升级）。
func NormalizeProvider(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return domain.ProviderAliyunCDT
	}
	return trimmed
}

// KnownProviders 返回全部已实现厂商（前端渲染顺序）。
func KnownProviders() []string {
	return []string{domain.ProviderAliyunCDT, domain.ProviderAWSLightsail}
}

// KnownProvider 判断厂商标识是否已实现（未知厂商不得静默回退到阿里云）。
func KnownProvider(providerID string) bool {
	for _, id := range KnownProviders() {
		if id == NormalizeProvider(providerID) {
			return true
		}
	}
	return false
}

// CapabilitiesFor 返回厂商能力矩阵。新增能力字段时必须补齐这里的所有分支。
func CapabilitiesFor(providerID string) domain.Capabilities {
	switch NormalizeProvider(providerID) {
	case domain.ProviderAWSLightsail:
		// AWS 光帆：实例级套餐配额。
		// 支持开机 / 停机与「超限自动停机」—— 光帆额度用完后不会自动停，
		// 而是继续按 GB 计费，所以停机是唯一能真正止损的动作。
		// 不支持：余额查询、定时开关机（光帆没有可靠的定时语义）、抢占式保活。
		// 注意：光帆开机 / 停机都会更换动态公网 IPv4，因此定时开关机会改变 IP，
		// 这正是我们不开放 scheduled_power 的产品原因。
		return domain.Capabilities{
			TrafficMonitor:  true,
			QuotaScope:      "instance",
			BalanceQuery:    false,
			InstancePower:   true,
			ScheduledPower:  false,
			SpotKeepAlive:   false,
			ThresholdStop:   true,
			DNSLinkage:      true,
			UsageSplitInOut: true,
			IPRotate:        true,
			PeriodLabel:     "UTC 自然月",
			QuotaUnit:       "GB",
		}
	case domain.ProviderAliyunCDT:
		// 阿里云 CDT：账号级共享配额，全功能（监控 / 余额 / 启停 / 定时 / 保活）。
		return domain.Capabilities{
			TrafficMonitor:  true,
			QuotaScope:      "account",
			BalanceQuery:    true,
			InstancePower:   true,
			ScheduledPower:  true,
			SpotKeepAlive:   true,
			ThresholdStop:   true,
			DNSLinkage:      true,
			UsageSplitInOut: false,
			IPRotate:        false,
			PeriodLabel:     "北京时间账期",
			QuotaUnit:       "GB",
		}
	default:
		// 未知非空厂商返回零值能力（fail-closed）。空值已在 NormalizeProvider 中归一化为阿里云。
		return domain.Capabilities{}
	}
}

// CapabilitiesForAccount 按账号（空 provider 视为阿里云）返回能力矩阵。
func CapabilitiesForAccount(account domain.Account) domain.Capabilities {
	return CapabilitiesFor(account.Provider)
}

// BillingLocation 返回厂商的账期时区。
//
// 阿里云 CDT 按北京时间自然月计费；AWS 光帆按 UTC 自然月计费。
// 天桶切分与「样本是否属于本月」的判定都必须跟随厂商口径。
func BillingLocation(providerID string) *time.Location {
	switch NormalizeProvider(providerID) {
	case domain.ProviderAWSLightsail:
		return time.UTC
	case domain.ProviderAliyunCDT:
		return time.FixedZone("CST", 8*3600)
	default:
		return time.UTC
	}
}

// SameBillingMonth 判断两个时刻是否属于同一账期月。
func SameBillingMonth(providerID string, a, b time.Time) bool {
	loc := BillingLocation(providerID)
	ta, tb := a.In(loc), b.In(loc)
	return ta.Year() == tb.Year() && ta.Month() == tb.Month()
}

// BillingMonthStart 返回 at 所在账期月的起点（厂商时区零点）。
func BillingMonthStart(providerID string, at time.Time) time.Time {
	loc := BillingLocation(providerID)
	local := at.In(loc)
	return time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, loc)
}

// TrafficScopeSignature 返回用于判断“同一行账号配置的流量池是否变了”的签名。
//
// 阿里云只看 AK + CDT 流量池（同 AK 同池的不同地域共享额度，改地域不清历史）；
// AWS 光帆是实例级额度：AK、区域或实例名任一变化都意味着换了实例，必须清历史。
func TrafficScopeSignature(providerID, accessKeyID, region, instance string) string {
	id := NormalizeProvider(providerID)
	ak := strings.TrimSpace(accessKeyID)
	region = strings.TrimSpace(region)
	instance = strings.TrimSpace(instance)
	switch id {
	case domain.ProviderAWSLightsail:
		return "lightsail\x00" + ak + "\x00" + region + "\x00" + instance
	case domain.ProviderAliyunCDT:
		return "aliyun\x00" + ak + "\x00" + AliyunTrafficClass(region)
	default:
		return "unknown:" + id + "\x00" + ak + "\x00" + region + "\x00" + instance
	}
}

// TrafficScopeKey 返回用于跨账号行去重的流量池键。
//
// 阿里云 CDT 是账号级共享配额：同一 AK 的国内/海外流量池各算一个主体。
// AWS 光帆是实例级套餐配额：每台实例（即每行账号配置）都必须独立，绝不能被去重。
func TrafficScopeKey(account domain.Account) string {
	providerID := NormalizeProvider(account.Provider)
	switch providerID {
	case domain.ProviderAWSLightsail:
		// 实例级主体：使用稳定账号行主键，避免两台同 AK 实例被合并。
		if account.ID > 0 {
			return fmt.Sprintf("instance:%d", account.ID)
		}
		return "instance:" + strings.TrimSpace(account.RegionID) + ":" + strings.TrimSpace(account.InstanceID)
	case domain.ProviderAliyunCDT:
		ak := strings.TrimSpace(account.AccessKeyID)
		if ak == "" {
			return ""
		}
		class := AliyunTrafficClass(strings.TrimSpace(account.RegionID))
		sum := sha256.Sum256([]byte(ak + "\x00" + class))
		return fmt.Sprintf("%s:%x", class, sum[:8])
	default:
		if account.ID > 0 {
			return fmt.Sprintf("unknown:%s:%d", providerID, account.ID)
		}
		return fmt.Sprintf("unknown:%s:%s:%s", providerID, strings.TrimSpace(account.RegionID), strings.TrimSpace(account.InstanceID))
	}
}

// AliyunTrafficClass 把 ECS 地域 ID 映射到共享 CDT 流量池（"china" 或 "international"）。
//
// 只为阿里云的流量池去重和结算端点服务；其它厂商不得调用。
func AliyunTrafficClass(region string) string {
	trimmed := strings.TrimSpace(region)
	if strings.HasPrefix(trimmed, "cn-") && trimmed != "cn-hongkong" {
		return "china"
	}
	return "international"
}

// RegionOption 前端地域下拉项。
type RegionOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

var aliyunRegions = []RegionOption{
	{Value: "cn-hongkong", Label: "中国香港"},
	{Value: "cn-hangzhou", Label: "华东 1（杭州）"},
	{Value: "cn-shanghai", Label: "华东 2（上海）"},
	{Value: "cn-qingdao", Label: "华北 1（青岛）"},
	{Value: "cn-beijing", Label: "华北 2（北京）"},
	{Value: "cn-zhangjiakou", Label: "华北 3（张家口）"},
	{Value: "cn-huhehaote", Label: "华北 5（呼和浩特）"},
	{Value: "cn-wulanchabu", Label: "华北 6（乌兰察布）"},
	{Value: "cn-shenzhen", Label: "华南 1（深圳）"},
	{Value: "cn-heyuan", Label: "华南 2（河源）"},
	{Value: "cn-guangzhou", Label: "华南 3（广州）"},
	{Value: "cn-chengdu", Label: "西南 1（成都）"},
	{Value: "ap-southeast-1", Label: "新加坡"},
	{Value: "ap-northeast-1", Label: "日本（东京）"},
	{Value: "ap-northeast-2", Label: "韩国（首尔）"},
	{Value: "us-west-1", Label: "美国（硅谷）"},
	{Value: "us-east-1", Label: "美国（弗吉尼亚）"},
}

// AWS Lightsail 全部可用区域（标注半额度区域）。
var lightsailRegions = []RegionOption{
	{Value: "us-east-1", Label: "美东 · 弗吉尼亚 (us-east-1)"},
	{Value: "us-east-2", Label: "美东 · 俄亥俄 (us-east-2)"},
	{Value: "us-west-2", Label: "美西 · 俄勒冈 (us-west-2)"},
	{Value: "ca-central-1", Label: "加拿大 · 蒙特利尔 (ca-central-1)"},
	{Value: "eu-west-1", Label: "欧洲 · 爱尔兰 (eu-west-1)"},
	{Value: "eu-west-2", Label: "欧洲 · 伦敦 (eu-west-2)"},
	{Value: "eu-west-3", Label: "欧洲 · 巴黎 (eu-west-3)"},
	{Value: "eu-central-1", Label: "欧洲 · 法兰克福 (eu-central-1)"},
	{Value: "eu-south-2", Label: "欧洲 · 西班牙 (eu-south-2)"},
	{Value: "eu-north-1", Label: "欧洲 · 斯德哥尔摩 (eu-north-1)"},
	{Value: "ap-northeast-1", Label: "亚太 · 东京 (ap-northeast-1)"},
	{Value: "ap-northeast-2", Label: "亚太 · 首尔 (ap-northeast-2)"},
	{Value: "ap-southeast-1", Label: "亚太 · 新加坡 (ap-southeast-1)"},
	{Value: "ap-southeast-2", Label: "亚太 · 悉尼 · 半额度 (ap-southeast-2)"},
	{Value: "ap-southeast-3", Label: "亚太 · 雅加达 · 半额度 (ap-southeast-3)"},
	{Value: "ap-southeast-5", Label: "亚太 · 马来西亚 · 半额度 (ap-southeast-5)"},
	{Value: "ap-south-1", Label: "亚太 · 孟买 · 半额度 (ap-south-1)"},
	{Value: "ap-east-1", Label: "亚太 · 香港 · 半额度 (ap-east-1)"},
	{Value: "sa-east-1", Label: "南美 · 圣保罗 · 半额度 (sa-east-1)"},
}

// Regions 返回厂商可选地域。未知厂商返回 nil。
func Regions(providerID string) []RegionOption {
	switch NormalizeProvider(providerID) {
	case domain.ProviderAWSLightsail:
		return lightsailRegions
	case domain.ProviderAliyunCDT:
		return aliyunRegions
	default:
		return nil
	}
}

// RegionName 返回地域的中文显示名；未知地域原样返回。
func RegionName(providerID, region string) string {
	trimmed := strings.TrimSpace(region)
	for _, option := range Regions(providerID) {
		if option.Value == trimmed {
			return option.Label
		}
	}
	return trimmed
}

// ProviderMeta 下发给前端的厂商标识与配置描述。
type ProviderMeta struct {
	ID                  string              `json:"id"`
	Name                string              `json:"name"`
	Enabled             bool                `json:"enabled"`
	Capabilities        domain.Capabilities `json:"capabilities"`
	Credentials         []CredentialField   `json:"credentials"`
	Regions             []RegionOption      `json:"regions"`
	InstanceLabel       string              `json:"instance_label"`
	InstancePlaceholder string              `json:"instance_placeholder"`
	SiteTypeEnabled     bool                `json:"site_type_enabled"`
	ShutdownModeEnabled bool                `json:"shutdown_mode_enabled"`
	QuotaMode           string              `json:"quota_mode"` // manual | auto
}

// CredentialField 前端凭据字段描述。
type CredentialField struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Secret      bool   `json:"secret"`
	Placeholder string `json:"placeholder,omitempty"`
}

// RequiresInstanceName 该厂商的实例标识是否为必填。
//
// 阿里云 ECS 可以只监控账号级 CDT 用量（instance_id 留空）；
// AWS 光帆是实例级配额，没有实例名就无法定位任何数据，因此必填。
func RequiresInstanceName(providerID string) bool {
	return NormalizeProvider(providerID) == domain.ProviderAWSLightsail
}

// ValidateAccount 按厂商规则校验账号的非敏感配置。
//
// 放在中立包而不是各客户端里，是为了让 HTTP 层、store 层、客户端在
// 未构造客户端实例（如初始化向导、配置保存）时也能用同一套规则。
func ValidateAccount(account domain.Account) error {
	providerID := NormalizeProvider(account.Provider)
	if !KnownProvider(providerID) {
		return fmt.Errorf("%w: %s", ErrUnknownProvider, providerID)
	}
	if strings.TrimSpace(account.AccessKeyID) == "" {
		return fmt.Errorf("请填写 AccessKey ID")
	}
	region := strings.ToLower(strings.TrimSpace(account.RegionID))
	if region == "" {
		return fmt.Errorf("请选择地域")
	}
	for i := 0; i < len(region); i++ {
		b := region[i]
		if !(b >= 'a' && b <= 'z') && !(b >= '0' && b <= '9') && b != '-' {
			return fmt.Errorf("地域标识不合法：%s", account.RegionID)
		}
	}
	if !RequiresInstanceName(providerID) {
		return nil
	}
	name := strings.TrimSpace(account.InstanceID)
	if name == "" {
		return fmt.Errorf("%s必须填写实例名称", DisplayName(providerID))
	}
	if len(name) < 2 || len(name) > 255 || strings.HasPrefix(name, "-") || strings.HasSuffix(name, "-") {
		return fmt.Errorf("实例名称格式不合法")
	}
	for _, ch := range name {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
			return fmt.Errorf("实例名称格式不合法")
		}
	}
	return nil
}

// SupportsShutdownMode 是否支持「普通停机 / 节省停机」二选一。
//
// 这是阿里云 ECS 的 stop 语义（KeepCharging / StopCharging），
// AWS 光帆只有一个停机动作，因此能力表里 shutdown_mode_enabled 为假。
func SupportsShutdownMode(providerID string) bool {
	return NormalizeProvider(providerID) == domain.ProviderAliyunCDT
}

// DisplayName 厂商标识 → 面板展示名。未知厂商原样返回归一化 ID。
func DisplayName(providerID string) string {
	switch NormalizeProvider(providerID) {
	case domain.ProviderAWSLightsail:
		return "AWS 光帆"
	case domain.ProviderAliyunCDT:
		return "阿里云 CDT"
	default:
		return NormalizeProvider(providerID)
	}
}

// Meta 返回全部厂商的配置描述。
func Meta() []ProviderMeta {
	return []ProviderMeta{
		{
			ID:           domain.ProviderAliyunCDT,
			Name:         DisplayName(domain.ProviderAliyunCDT),
			Enabled:      true,
			Capabilities: CapabilitiesFor(domain.ProviderAliyunCDT),
			Credentials: []CredentialField{
				{Key: "access_key_id", Label: "AccessKey ID", Placeholder: "LTAI5t…"},
				{Key: "access_key_secret", Label: "AccessKey Secret", Secret: true, Placeholder: "输入 Secret"},
			},
			Regions:             aliyunRegions,
			InstanceLabel:       "实例 ID",
			InstancePlaceholder: "i-bp…",
			SiteTypeEnabled:     true,
			ShutdownModeEnabled: true,
			QuotaMode:           "manual",
		},
		{
			ID:           domain.ProviderAWSLightsail,
			Name:         DisplayName(domain.ProviderAWSLightsail),
			Enabled:      false,
			Capabilities: CapabilitiesFor(domain.ProviderAWSLightsail),
			Credentials: []CredentialField{
				{Key: "access_key_id", Label: "Access Key ID", Placeholder: "AKIA…"},
				{Key: "access_key_secret", Label: "Secret Access Key", Secret: true, Placeholder: "输入 Secret"},
			},
			Regions:             lightsailRegions,
			InstanceLabel:       "实例名称",
			InstancePlaceholder: "web-1",
			SiteTypeEnabled:     false,
			ShutdownModeEnabled: false,
			QuotaMode:           "auto",
		},
	}
}
