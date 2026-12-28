package domain

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	StatusUnknown  = "Unknown"
	StatusRunning  = "Running"
	StatusStopped  = "Stopped"
	StatusStarting = "Starting"
	StatusStopping = "Stopping"
	StatusPending  = "Pending"
)

// 云厂商标识（与数据库 accounts.provider、前端 DTO 一致）。
const (
	ProviderAliyunCDT    = "aliyun_cdt"
	ProviderAWSLightsail = "aws_lightsail"
)

// Capabilities 云厂商能力矩阵。下发给前端驱动渲染，
// 后端在发起任何网络请求前也按它拦截不支持的操作。
// 新增能力字段时必须补齐两个厂商分支，否则编译失败（见 provider.CapabilitiesFor）。
type Capabilities struct {
	TrafficMonitor  bool   `json:"traffic_monitor"`
	QuotaScope      string `json:"quota_scope"` // account | instance
	BalanceQuery    bool   `json:"balance_query"`
	InstancePower   bool   `json:"instance_power"`
	ScheduledPower  bool   `json:"scheduled_power"`
	SpotKeepAlive   bool   `json:"spot_keep_alive"`
	ThresholdStop   bool   `json:"threshold_stop"`
	DNSLinkage      bool   `json:"dns_linkage"`
	UsageSplitInOut bool   `json:"usage_split_in_out"`
	IPRotate        bool   `json:"ip_rotate"`
	PeriodLabel     string `json:"period_label"`
	QuotaUnit       string `json:"quota_unit"`
}

// InstanceDetails 实例详情（Provider 中立）。
// IPv6Error 是可选的 ENI 查询失败说明：它不得丢弃状态与 IPv4。
type InstanceDetails struct {
	Status     string
	PublicIP   string
	PublicIPv6 string
	// OSName is the raw OSName reported by DescribeInstances (e.g.
	// "Debian 12.5 64位"); generic for custom images ("Others Linux").
	OSName string
	// An optional ENI lookup failure must not discard the instance status or IPv4.
	IPv6Error error
	// StaticIP 公网 IPv4 是否为静态 IP（仅 AWS 光帆有意义：只有静态 IP 停机再开机后不变）。
	StaticIP bool
	// BundleID 实例套餐规格标识（仅 AWS 光帆有意义，如 nano_3_0 / nano_ipv6_3_0）。
	BundleID string
	// QuotaGB 由 Provider 推导的月度套餐额度（GiB），nil 表示未识别套餐。
	QuotaGB *float64
}

// BillingBalance 账户余额。仅 balance_query 为真的厂商提供。
type BillingBalance struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

// BillingBill 实例账单。仅 balance_query 为真的厂商提供。
type BillingBill struct {
	TotalCost float64 `json:"total_cost"`
}

// UsageReading 一次用量读数（Provider 中立，单位 GiB）。
// Daily / Hourly 为可选的回填序列（账期累计值），AWS 光帆用它刷新图表。
// QuotaGB 为 Provider 推导的当前额度（GiB），nil 表示未识别。
type UsageReading struct {
	UsedGB  float64
	InGB    float64
	OutGB   float64
	QuotaGB *float64
	At      time.Time
	Daily   []TrafficPoint
	Hourly  []TrafficPoint
}

// RotatedIP 一次换 IP 的结果。
type RotatedIP struct {
	OldIP string
	NewIP string
}

type Account struct {
	ID                int64     `json:"id"`
	Provider          string    `json:"provider"`
	AccessKeyID       string    `json:"access_key_id"`
	AccessKeySecret   string    `json:"access_key_secret,omitempty"`
	SecretConfigured  bool      `json:"secret_configured"`
	RegionID          string    `json:"region_id"`
	InstanceID        string    `json:"instance_id"`
	PublicIP          string    `json:"-"`
	PublicIPv6        string    `json:"-"`
	PublicIPUpdatedAt time.Time `json:"-"`
	// OSName is the raw OSName reported by DescribeInstances (refreshed
	// with the IPs); OSDetected is the /etc/os-release ID probed over an
	// established terminal session (Plan 07). Both only feed the card icon.
	OSName           string    `json:"-"`
	OSDetected       string    `json:"-"`
	MaxTraffic       float64   `json:"max_traffic"`
	ScheduleEnabled  bool      `json:"schedule_enabled"`
	ScheduleMode     string    `json:"schedule_mode"`
	StartTime        string    `json:"start_time"`
	StopTime         string    `json:"stop_time"`
	Remark           string    `json:"remark"`
	SiteType         string    `json:"site_type"`
	TrafficUsed      float64   `json:"traffic_used"`
	InstanceStatus   string    `json:"instance_status"`
	UpdatedAt        time.Time `json:"updated_at"`
	LastKeepAliveAt  time.Time `json:"last_keep_alive_at,omitempty"`
	MonthlyCost      *float64  `json:"monthly_cost,omitempty"`
	Balance          *float64  `json:"balance,omitempty"`
	Currency         string    `json:"currency,omitempty"`
	BillingError     string    `json:"billing_error,omitempty"`
	BillingUpdatedAt time.Time `json:"billing_updated_at,omitempty"`
	KeepAlive        *bool     `json:"keep_alive"`
	ShutdownMode     string    `json:"shutdown_mode"`
	DailyReport      *bool     `json:"daily_report"`
	DailyReportTime  string    `json:"daily_report_time"`
	StartCron        string    `json:"start_cron,omitempty"`
	StopCron         string    `json:"stop_cron,omitempty"`
	// 以下为运行期测量/派生字段，由引擎写入，不参与用户配置。
	StaticIP   bool    `json:"static_ip,omitempty"`
	AutoQuota  float64 `json:"auto_quota,omitempty"`
	BundleID   string  `json:"bundle_id,omitempty"`
	TrafficIn  float64 `json:"traffic_in,omitempty"`
	TrafficOut float64 `json:"traffic_out,omitempty"`
}

type EmailConfig struct {
	Enabled            bool   `json:"enabled"`
	To                 string `json:"to"`
	Host               string `json:"host"`
	Port               int    `json:"port"`
	Username           string `json:"username"`
	Password           string `json:"password,omitempty"`
	PasswordConfigured bool   `json:"password_configured"`
	Security           string `json:"security"`
}

type TelegramConfig struct {
	Enabled         bool   `json:"enabled"`
	Token           string `json:"token,omitempty"`
	TokenConfigured bool   `json:"token_configured"`
	ChatID          string `json:"chat_id"`
	ProxyType       string `json:"proxy_type"`
	ProxyURL        string `json:"proxy_url"`
	ProxyIP         string `json:"proxy_ip"`
	ProxyPort       string `json:"proxy_port"`
	ProxyUser       string `json:"proxy_user"`
	ProxyPass       string `json:"proxy_pass,omitempty"`
	ProxyConfigured bool   `json:"proxy_password_configured"`
}

type WebhookConfig struct {
	Enabled          bool   `json:"enabled"`
	URL              string `json:"url"`
	Method           string `json:"method"`
	Type             string `json:"request_type"`
	Headers          string `json:"headers,omitempty"`
	Body             string `json:"body"`
	Provider         string `json:"provider,omitempty"`
	Secret           string `json:"secret,omitempty"`
	SecretConfigured bool   `json:"secret_configured"`
}

const (
	WxPusherModeSPT = "spt"
	WxPusherModeApp = "app"
)

type WxPusherConfig struct {
	Enabled            bool   `json:"enabled"`
	Mode               string `json:"mode"`
	SPT                string `json:"spt,omitempty"`
	SPTConfigured      bool   `json:"spt_configured"`
	AppToken           string `json:"app_token,omitempty"`
	AppTokenConfigured bool   `json:"app_token_configured"`
	UIDs               string `json:"uids"`
}

var (
	wxPusherToken = regexp.MustCompile(`^SPT_[A-Za-z0-9_-]{8,240}$`)
	wxPusherUID   = regexp.MustCompile(`^UID_[A-Za-z0-9_-]+$`)
)

func (c WxPusherConfig) EffectiveMode() string {
	mode := strings.TrimSpace(c.Mode)
	if mode == "" {
		return WxPusherModeSPT
	}
	return mode
}

func (c WxPusherConfig) ValidMode() bool {
	switch strings.TrimSpace(c.Mode) {
	case "", WxPusherModeSPT, WxPusherModeApp:
		return true
	default:
		return false
	}
}

func (c WxPusherConfig) ValidSPT() bool {
	return wxPusherToken.MatchString(strings.TrimSpace(c.SPT))
}

func (c WxPusherConfig) ParseUIDs() []string {
	parts := strings.FieldsFunc(c.UIDs, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == '，'
	})
	seen := make(map[string]struct{}, len(parts))
	uids := make([]string, 0, len(parts))
	for _, part := range parts {
		uid := strings.TrimSpace(part)
		if uid == "" {
			continue
		}
		if _, dup := seen[uid]; dup {
			continue
		}
		seen[uid] = struct{}{}
		uids = append(uids, uid)
	}
	return uids
}

func (c WxPusherConfig) ValidUIDs() bool {
	for _, uid := range c.ParseUIDs() {
		if !wxPusherUID.MatchString(uid) {
			return false
		}
	}
	return true
}

// ValidateFormat rejects invalid modes, malformed non-empty SPT tokens, and
// malformed UIDs in app mode without echoing credentials or raw input.
func (c WxPusherConfig) ValidateFormat() error {
	if !c.ValidMode() {
		return errors.New("invalid WxPusher mode")
	}
	if strings.TrimSpace(c.SPT) != "" && !c.ValidSPT() {
		return errors.New("invalid WxPusher SPT")
	}
	if c.EffectiveMode() == WxPusherModeApp && !c.ValidUIDs() {
		return errors.New("invalid WxPusher UID")
	}
	return nil
}

type GotifyConfig struct {
	Enabled         bool   `json:"enabled"`
	ServerURL       string `json:"server_url"`
	Token           string `json:"token,omitempty"`
	TokenConfigured bool   `json:"token_configured"`
	Priority        *int   `json:"priority,omitempty"`
}

// validHTTPBaseURL accepts http/https base URLs including LAN/loopback addresses.
func validHTTPBaseURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Opaque != "" || parsed.Host == "" || parsed.Hostname() == "" {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	if p := parsed.Port(); p != "" {
		port, convErr := strconv.Atoi(p)
		if convErr != nil || port < 1 || port > 65535 {
			return false
		}
	}
	return true
}

// ValidServerURL accepts http/https Gotify base URLs including LAN/loopback addresses.
func (c GotifyConfig) ValidServerURL() bool {
	return validHTTPBaseURL(c.ServerURL)
}

func (c GotifyConfig) ValidPriority() bool {
	return c.Priority == nil || (*c.Priority >= 0 && *c.Priority <= 10)
}

// ValidateFormat rejects malformed non-empty URLs or out-of-range priorities without
// echoing credentials or raw server URLs in the returned error.
func (c GotifyConfig) ValidateFormat() error {
	if strings.TrimSpace(c.ServerURL) != "" && !c.ValidServerURL() {
		return errors.New("invalid Gotify server URL")
	}
	if !c.ValidPriority() {
		return errors.New("Gotify priority must be between 0 and 10")
	}
	return nil
}

const (
	DefaultBarkServerURL = "https://api.day.app"
	DefaultBarkGroup     = "CDT Monitor"
)

type BarkConfig struct {
	Enabled             bool   `json:"enabled"`
	ServerURL           string `json:"server_url"`
	DeviceKey           string `json:"device_key,omitempty"`
	DeviceKeyConfigured bool   `json:"device_key_configured"`
	Group               string `json:"group"`
	Sound               string `json:"sound"`
	Level               string `json:"level"`
}

func (c BarkConfig) EffectiveServerURL() string {
	raw := strings.TrimSpace(c.ServerURL)
	if raw == "" {
		return DefaultBarkServerURL
	}
	return raw
}

func (c BarkConfig) EffectiveGroup() string {
	group := strings.TrimSpace(c.Group)
	if group == "" {
		return DefaultBarkGroup
	}
	return group
}

// ValidServerURL accepts empty (defaults to DefaultBarkServerURL) or http/https
// Bark base URLs including LAN/loopback addresses.
func (c BarkConfig) ValidServerURL() bool {
	return validHTTPBaseURL(c.EffectiveServerURL())
}

func (c BarkConfig) ValidLevel() bool {
	switch strings.TrimSpace(c.Level) {
	case "", "active", "timeSensitive", "passive":
		return true
	default:
		return false
	}
}

// ValidateFormat rejects malformed non-empty URLs or unsupported levels without
// echoing credentials or raw server URLs in the returned error.
func (c BarkConfig) ValidateFormat() error {
	if strings.TrimSpace(c.ServerURL) != "" && !c.ValidServerURL() {
		return errors.New("invalid Bark server URL")
	}
	if !c.ValidLevel() {
		return errors.New("invalid Bark level")
	}
	return nil
}

type DingTalkConfig struct {
	Enabled               bool   `json:"enabled"`
	AccessToken           string `json:"access_token,omitempty"`
	AccessTokenConfigured bool   `json:"access_token_configured"`
	Secret                string `json:"secret,omitempty"`
	SecretConfigured      bool   `json:"secret_configured"`
}

type WeComConfig struct {
	Enabled       bool   `json:"enabled"`
	Key           string `json:"key,omitempty"`
	KeyConfigured bool   `json:"key_configured"`
}

type NotificationConfig struct {
	Email    EmailConfig    `json:"email"`
	Telegram TelegramConfig `json:"telegram"`
	Webhook  WebhookConfig  `json:"webhook"`
	WxPusher WxPusherConfig `json:"wxpusher"`
	Gotify   GotifyConfig   `json:"gotify"`
	Bark     BarkConfig     `json:"bark"`
	DingTalk DingTalkConfig `json:"dingtalk"`
	WeCom    WeComConfig    `json:"wecom"`
}

type Config struct {
	AdminPassword      string             `json:"admin_password,omitempty"`
	TrafficThreshold   int                `json:"traffic_threshold"`
	EnableScheduleMail bool               `json:"enable_schedule_notification"`
	ShutdownMode       string             `json:"shutdown_mode"`
	ThresholdAction    string             `json:"threshold_action"`
	KeepAlive          bool               `json:"keep_alive"`
	APIInterval        int                `json:"api_interval"`
	EnableBilling      bool               `json:"enable_billing"`
	Timezone           string             `json:"timezone"`
	EnableDailyReport  bool               `json:"enable_daily_report"`
	DailyReportTime    string             `json:"daily_report_time"`
	Notifications      NotificationConfig `json:"notifications"`
	Backup             BackupConfig       `json:"backup"`
	Accounts           []Account          `json:"accounts"`
}

// BackupConfig holds the cloud-backup (WebDAV) settings shown in the
// backup settings tab. The password is stored encrypted and never
// returned to clients (see scrubConfig); PasswordConfigured mirrors the
// notification-secret pattern.
type BackupConfig struct {
	WebDAVEnabled            bool   `json:"webdav_enabled"`
	WebDAVURL                string `json:"webdav_url"`
	WebDAVDir                string `json:"webdav_dir"`
	WebDAVUsername           string `json:"webdav_username"`
	WebDAVPassword           string `json:"webdav_password,omitempty"`
	WebDAVPasswordConfigured bool   `json:"webdav_password_configured"`
	FTPEnabled               bool   `json:"ftp_enabled"`
	FTPHost                  string `json:"ftp_host"`
	FTPDir                   string `json:"ftp_dir"`
	FTPUsername              string `json:"ftp_username"`
	FTPPassword              string `json:"ftp_password,omitempty"`
	FTPPasswordConfigured    bool   `json:"ftp_password_configured"`
	ScheduleEnabled          bool   `json:"schedule_enabled"`
	ScheduleTime             string `json:"schedule_time"`
	Retention                int    `json:"retention"`
}

type AccountSummary struct {
	ID                int64        `json:"id"`
	Provider          string       `json:"provider"`
	Capabilities      Capabilities `json:"capabilities"`
	Account           string       `json:"account"`
	TrafficScope      string       `json:"traffic_scope,omitempty"`
	Remark            string       `json:"remark"`
	Region            string       `json:"region"`
	RegionName        string       `json:"region_name"`
	FlowTotal         float64      `json:"flow_total"`
	FlowUsed          float64      `json:"flow_used"`
	TrafficIn         float64      `json:"traffic_in,omitempty"`
	TrafficOut        float64      `json:"traffic_out,omitempty"`
	StaticIP          bool         `json:"static_ip,omitempty"`
	MonitoredPool     string       `json:"monitored_pool,omitempty"`
	Percentage        float64      `json:"percentage"`
	Threshold         int          `json:"threshold"`
	OverThreshold     bool         `json:"over_threshold"`
	InstanceStatus    string       `json:"instance_status"`
	PublicIP          string       `json:"public_ip,omitempty"`
	PublicIPv6        string       `json:"public_ipv6,omitempty"`
	OSName            string       `json:"os_name,omitempty"`
	OSDetected        string       `json:"os_detected,omitempty"`
	IPUpdatedAt       *time.Time   `json:"ip_updated_at,omitempty"`
	LastUpdated       time.Time    `json:"last_updated"`
	Stale             bool         `json:"stale"`
	ExtensionDisabled bool         `json:"extension_disabled,omitempty"`
	MonthlyCost       *float64     `json:"monthly_cost,omitempty"`
	Balance           *float64     `json:"balance,omitempty"`
	Currency          string       `json:"currency,omitempty"`
	BillingError      string       `json:"billing_error,omitempty"`
	KeepAlive         *bool        `json:"keep_alive"`
	ShutdownMode      string       `json:"shutdown_mode"`
	ScheduleEnabled   bool         `json:"schedule_enabled"`
	ScheduleMode      string       `json:"schedule_mode"`
	StartTime         string       `json:"start_time,omitempty"`
	StopTime          string       `json:"stop_time,omitempty"`
	DailyReport       *bool        `json:"daily_report"`
	DailyReportTime   string       `json:"daily_report_time,omitempty"`
}

type Job struct {
	ID          string    `json:"id"`
	Type        string    `json:"type"`
	AccountID   int64     `json:"account_id,omitempty"`
	Payload     string    `json:"-"`
	Status      string    `json:"status"`
	Result      string    `json:"result,omitempty"`
	Error       string    `json:"error,omitempty"`
	Attempts    int       `json:"attempts"`
	MaxAttempts int       `json:"max_attempts"`
	AvailableAt time.Time `json:"available_at"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type APIKey struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Scopes     []string   `json:"scopes"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
}

type Passkey struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

type LogEntry struct {
	ID        int64     `json:"id"`
	Type      string    `json:"type"`
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"created_at"`
}

type TrafficPoint struct {
	At      time.Time `json:"at"`
	Traffic float64   `json:"traffic"`
}

type History struct {
	Hourly []TrafficPoint `json:"hourly"`
	Daily  []TrafficPoint `json:"daily"`
}

type NotificationEvent struct {
	ID        string            `json:"id"`
	Type      string            `json:"type"`
	Title     string            `json:"title"`
	Summary   string            `json:"summary"`
	AccountID int64             `json:"account_id,omitempty"`
	Fields    map[string]string `json:"fields"`
	CreatedAt time.Time         `json:"created_at"`
}

// StorageInfo describes the on-disk footprint of the data directory.
// Returned by GET /api/v1/system/storage (admin only).
type StorageInfo struct {
	DataDir          string `json:"data_dir"`
	DatabaseBytes    int64  `json:"database_bytes"`
	WALBytes         int64  `json:"wal_bytes"`
	MasterKeyPresent bool   `json:"master_key_present"`
	TotalBytes       int64  `json:"total_bytes"`
	PendingImport    bool   `json:"pending_import"`
}

// BackupManifest is stored as manifest.json inside every backup zip.
// Format is versioned so future releases can reject or migrate old packs.
type BackupManifest struct {
	Format     int       `json:"format"`
	App        string    `json:"app"`
	Version    string    `json:"version"`
	ExportedAt time.Time `json:"exported_at"`
}
