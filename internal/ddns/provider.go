package ddns

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

// Zone identifies a hosted zone at a provider. ID is the provider-specific
// zone identifier (Cloudflare zone id, DNSPod domain id, Aliyun domain id,
// Huawei zone id); Name is the zone's domain name.
type Zone struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Provider is a DNS provider engine used by provider-account backed DDNS
// records. Credentials are plain key/value pairs whose schema is defined by
// CredentialFields for each provider id.
type Provider interface {
	ID() string
	// Validate checks the credentials against the provider API and returns a
	// short human-readable summary (zone count and sample names).
	Validate(ctx context.Context, creds map[string]string) (string, error)
	// ResolveZone finds the zone that owns fqdn by walking suffixes.
	ResolveZone(ctx context.Context, creds map[string]string, fqdn string) (Zone, error)
	// SyncRecord makes the fqdn record of recordType point at ip and reports
	// whether the provider state changed.
	SyncRecord(ctx context.Context, creds map[string]string, zone Zone, fqdn, recordType, ip string, ttl int, proxied bool) (bool, error)
}

// CredentialField describes one credential input of a provider account.
type CredentialField struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Required bool   `json:"required"`
	Secret   bool   `json:"secret"`
	Hint     string `json:"hint,omitempty"`
}

// ProviderMeta describes a provider for the account UI.
type ProviderMeta struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Fields []CredentialField `json:"fields"`
}

var providerMetas = []ProviderMeta{
	{
		ID:   "cloudflare",
		Name: "Cloudflare",
		Fields: []CredentialField{
			{Key: "api_token", Label: "API Token", Required: true, Secret: true, Hint: "权限需包含 Zone:DNS:Edit"},
		},
	},
	{
		ID:   "dnspod",
		Name: "DNSPod",
		Fields: []CredentialField{
			{Key: "token_id", Label: "Token ID", Required: true},
			{Key: "token", Label: "Token", Required: true, Secret: true, Hint: "DNSPod 控制台「密钥管理」生成的 API Token"},
		},
	},
	{
		ID:   "tencent",
		Name: "腾讯云 DNSPod",
		Fields: []CredentialField{
			{Key: "secret_id", Label: "SecretId", Required: true},
			{Key: "secret_key", Label: "SecretKey", Required: true, Secret: true, Hint: "腾讯云 CAM 密钥，需具备 DNSPod 读写权限"},
		},
	},
	{
		ID:   "aliyun",
		Name: "阿里云 DNS",
		Fields: []CredentialField{
			{Key: "access_key_id", Label: "AccessKey ID", Required: true},
			{Key: "access_key_secret", Label: "AccessKey Secret", Required: true, Secret: true, Hint: "需具备 AliDNS 读写权限"},
		},
	},
	{
		ID:   "huawei",
		Name: "华为云 DNS",
		Fields: []CredentialField{
			{Key: "access_key_id", Label: "Access Key ID (AK)", Required: true},
			{Key: "secret_access_key", Label: "Secret Access Key (SK)", Required: true, Secret: true},
			{Key: "region", Label: "区域", Required: false, Hint: "默认 cn-north-4（华北-北京四）"},
			{Key: "project_id", Label: "项目 ID（可选）", Required: false, Hint: "个别账号需带 X-Project-Id 时填写"},
		},
	},
}

// Providers returns the static provider catalog for the UI.
func Providers() []ProviderMeta { return providerMetas }

// ProviderMetaByID looks up one provider's metadata.
func ProviderMetaByID(id string) (ProviderMeta, bool) {
	for _, meta := range providerMetas {
		if meta.ID == id {
			return meta, true
		}
	}
	return ProviderMeta{}, false
}

// NewProviders builds the provider engines, honoring base URL overrides from
// the environment (used by tests and private deployments):
// CDT_DDNS_CLOUDFLARE_BASE_URL, CDT_DDNS_DNSPOD_BASE_URL, CDT_DDNS_TENCENT_BASE_URL,
// CDT_DDNS_ALIYUN_BASE_URL, CDT_DDNS_HUAWEI_BASE_URL.
func NewProviders() map[string]Provider {
	cfOpts := []Option{}
	if base := strings.TrimSpace(os.Getenv("CDT_DDNS_CLOUDFLARE_BASE_URL")); base != "" {
		cfOpts = append(cfOpts, WithBaseURL(base))
	}
	return map[string]Provider{
		"cloudflare": &cloudflareProvider{client: NewCloudflareClient(cfOpts...)},
		"dnspod":     &dnspodProvider{baseURL: envOr("CDT_DDNS_DNSPOD_BASE_URL", "https://dnsapi.cn"), http: defaultHTTPClient()},
		"tencent":    &tencentProvider{baseURL: envOr("CDT_DDNS_TENCENT_BASE_URL", "https://dnspod.tencentcloudapi.com"), http: defaultHTTPClient()},
		"aliyun":     &aliyunProvider{baseURL: envOr("CDT_DDNS_ALIYUN_BASE_URL", "https://alidns.cn-hangzhou.aliyuncs.com"), http: defaultHTTPClient()},
		"huawei":     &huaweiProvider{baseTemplate: envOr("CDT_DDNS_HUAWEI_BASE_URL", ""), http: defaultHTTPClient()},
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// requireCreds returns the trimmed credential value or an error naming the field.
func requireCreds(provider string, creds map[string]string, key string) (string, error) {
	v := strings.TrimSpace(creds[key])
	if v == "" {
		meta, _ := ProviderMetaByID(provider)
		for _, f := range meta.Fields {
			if f.Key == key {
				return "", fmt.Errorf("%s 凭据缺少 %s", meta.Name, f.Label)
			}
		}
		return "", fmt.Errorf("凭据缺少 %s", key)
	}
	return v, nil
}

// zoneCandidates returns the suffixes of fqdn that could be a hosted zone,
// longest first: hk.example.com -> [hk.example.com, example.com].
func zoneCandidates(fqdn string) []string {
	labels := strings.Split(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(fqdn)), "."), ".")
	out := make([]string, 0, len(labels))
	for i := 0; i+1 < len(labels); i++ {
		out = append(out, strings.Join(labels[i:], "."))
	}
	return out
}

// relativeName returns fqdn relative to its zone ("@" for the apex).
func relativeName(fqdn, zoneName string) string {
	fqdn = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(fqdn)), ".")
	zoneName = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(zoneName)), ".")
	if fqdn == zoneName {
		return "@"
	}
	return strings.TrimSuffix(fqdn, "."+zoneName)
}

// validateIPForType checks that ip parses and matches the record family.
func validateIPForType(ip, recordType string) error {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return fmt.Errorf("无效的 IP 地址: %s", ip)
	}
	if recordType == "A" && parsed.To4() == nil {
		return fmt.Errorf("A 记录需要 IPv4 地址: %s", ip)
	}
	if recordType == "AAAA" && parsed.To4() != nil {
		return fmt.Errorf("AAAA 记录需要 IPv6 地址: %s", ip)
	}
	return nil
}

// summarizeZones builds the validation summary shown after a credential test.
func summarizeZones(names []string, total int) string {
	if total < 0 {
		total = len(names)
	}
	summary := fmt.Sprintf("连通正常 · 可见域名 %d 个", total)
	if len(names) > 0 {
		shown := names
		if len(shown) > 3 {
			shown = shown[:3]
		}
		summary += "（" + strings.Join(shown, "、") + "）"
	}
	return summary
}

// sortedKeys returns the sorted keys of a string map (for request signing).
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func defaultHTTPClient() *http.Client {
	return &http.Client{Timeout: 15 * time.Second}
}

// ProviderAccount is one saved set of DNS provider credentials. Credentials
// are only populated when a caller explicitly loads secrets; API responses
// carry CredentialsConfigured instead.
type ProviderAccount struct {
	ID                    int64             `json:"id"`
	Name                  string            `json:"name"`
	Provider              string            `json:"provider"`
	Credentials           map[string]string `json:"credentials,omitempty"`
	CredentialsConfigured map[string]bool   `json:"credentials_configured"`
	CreatedAt             time.Time         `json:"created_at,omitempty"`
	UpdatedAt             time.Time         `json:"updated_at,omitempty"`
}
