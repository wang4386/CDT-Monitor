package ddns

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const defaultCloudflareAPI = "https://api.cloudflare.com/client/v4"

type RecordConfig struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	ZoneID          string `json:"zone_id"`
	APIToken        string `json:"api_token,omitempty"`
	TokenConfigured bool   `json:"token_configured"`
	// ProviderAccountID references a ddns_provider_accounts row; 0 means the
	// legacy Cloudflare path (record token or the global default token).
	ProviderAccountID  int64     `json:"provider_account_id"`
	Provider           string    `json:"provider,omitempty"` // resolved from the account, display only
	Color              string    `json:"color"`
	Strategy           string    `json:"strategy"`
	BalanceThresholdGB float64   `json:"balance_threshold_gb"`
	ExhaustPercent     float64   `json:"exhaust_percent"`
	RecordType         string    `json:"record_type"` // "A" or "AAAA"
	Proxied            bool      `json:"proxied"`
	TTL                int       `json:"ttl"`
	ProbePort          int       `json:"probe_port"`
	AccountID          int64     `json:"account_id"`
	AccountIDs         []int64   `json:"account_ids,omitempty"`
	ActiveAccountID    int64     `json:"active_account_id,omitempty"`
	Enabled            bool      `json:"enabled"`
	LastIP             string    `json:"last_ip,omitempty"`
	LastSyncAt         time.Time `json:"last_sync_at,omitempty"`
	LastError          string    `json:"last_error,omitempty"`
}

type CloudflareClient struct {
	baseURL    string
	httpClient *http.Client
}

type Option func(*CloudflareClient)

func WithBaseURL(u string) Option {
	return func(c *CloudflareClient) {
		c.baseURL = strings.TrimRight(u, "/")
	}
}

func WithHTTPClient(hc *http.Client) Option {
	return func(c *CloudflareClient) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

func NewCloudflareClient(opts ...Option) *CloudflareClient {
	c := &CloudflareClient{
		baseURL:    defaultCloudflareAPI,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// ValidateTTL checks Cloudflare DNS TTL rules: 0 defaults to 60, 1 is Auto, or 60..86400.
func ValidateTTL(ttl int) (int, error) {
	if ttl == 0 {
		return 60, nil
	}
	if ttl == 1 || (ttl >= 60 && ttl <= 86400) {
		return ttl, nil
	}
	return 0, fmt.Errorf("ttl must be 1 (auto) or between 60 and 86400 seconds (got %d)", ttl)
}

type cfRecord struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
}

type cfListResponse struct {
	Success bool       `json:"success"`
	Errors  []cfError  `json:"errors"`
	Result  []cfRecord `json:"result"`
}

type cfSingleResponse struct {
	Success bool      `json:"success"`
	Errors  []cfError `json:"errors"`
	Result  cfRecord  `json:"result"`
}

type cfError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (c *CloudflareClient) SyncRecord(ctx context.Context, token, zoneID, name, recordType, ip string, ttl int, proxied bool) (bool, error) {
	token = strings.TrimSpace(token)
	zoneID = strings.TrimSpace(zoneID)
	name = strings.TrimSpace(name)
	recordType = strings.ToUpper(strings.TrimSpace(recordType))
	ip = strings.TrimSpace(ip)
	if token == "" || zoneID == "" || name == "" || ip == "" {
		return false, errors.New("missing required cloudflare dns parameters")
	}
	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return false, fmt.Errorf("invalid ip address: %s", ip)
	}
	switch recordType {
	case "A":
		if parsedIP.To4() == nil {
			return false, fmt.Errorf("record type A requires IPv4 address, got %s", ip)
		}
	case "AAAA":
		if parsedIP.To4() != nil {
			return false, fmt.Errorf("record type AAAA requires IPv6 address, got %s", ip)
		}
	default:
		return false, fmt.Errorf("unsupported record type: %s", recordType)
	}
	validTTL, err := ValidateTTL(ttl)
	if err != nil {
		return false, err
	}
	// Cloudflare enforces Auto (TTL=1) for all proxied DNS records.
	if proxied {
		validTTL = 1
	}

	existing, err := c.findRecord(ctx, token, zoneID, name, recordType)
	if err != nil {
		return false, err
	}

	payload := map[string]any{
		"type":    recordType,
		"name":    name,
		"content": ip,
		"ttl":     validTTL,
		"proxied": proxied,
	}

	if existing != nil {
		if equalIP(existing.Content, ip) && existing.Proxied == proxied && (existing.TTL == validTTL || (proxied && existing.TTL == 1)) {
			return false, nil
		}
		// Use PATCH rather than PUT so existing Cloudflare metadata (comment/tags) is preserved.
		endpoint := fmt.Sprintf("%s/zones/%s/dns_records/%s", c.baseURL, url.PathEscape(zoneID), url.PathEscape(existing.ID))
		if err := c.writeRecord(ctx, http.MethodPatch, endpoint, token, payload); err != nil {
			return false, err
		}
		return true, nil
	}

	endpoint := fmt.Sprintf("%s/zones/%s/dns_records", c.baseURL, url.PathEscape(zoneID))
	if err := c.writeRecord(ctx, http.MethodPost, endpoint, token, payload); err != nil {
		return false, err
	}
	return true, nil
}

func (c *CloudflareClient) findRecord(ctx context.Context, token, zoneID, name, recordType string) (*cfRecord, error) {
	endpoint := fmt.Sprintf("%s/zones/%s/dns_records?type=%s&name=%s",
		c.baseURL, url.PathEscape(zoneID), url.QueryEscape(recordType), url.QueryEscape(name))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("cloudflare list dns failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed cfListResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	if !parsed.Success {
		return nil, formatCFErrors(parsed.Errors)
	}
	if len(parsed.Result) == 0 {
		return nil, nil
	}
	if len(parsed.Result) > 1 {
		return nil, fmt.Errorf("found %d %s records for %s; refusing to overwrite ambiguous DNS record", len(parsed.Result), recordType, name)
	}
	rec := parsed.Result[0]
	return &rec, nil
}

func (c *CloudflareClient) writeRecord(ctx context.Context, method, endpoint, token string, payload map[string]any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("cloudflare %s dns failed (HTTP %d): %s", method, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed cfSingleResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return err
	}
	if !parsed.Success {
		return formatCFErrors(parsed.Errors)
	}
	return nil
}

func formatCFErrors(errs []cfError) error {
	if len(errs) == 0 {
		return errors.New("cloudflare api returned success=false")
	}
	parts := make([]string, 0, len(errs))
	for _, e := range errs {
		parts = append(parts, fmt.Sprintf("[%d] %s", e.Code, e.Message))
	}
	return errors.New("cloudflare api error: " + strings.Join(parts, "; "))
}

func equalIP(a, b string) bool {
	pa, pb := net.ParseIP(strings.TrimSpace(a)), net.ParseIP(strings.TrimSpace(b))
	if pa != nil && pb != nil {
		return pa.Equal(pb)
	}
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func ProbeTCP(ctx context.Context, ip string, port int, timeout time.Duration) error {
	if port <= 0 || port > 65535 {
		return nil
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(strings.TrimSpace(ip), strconv.Itoa(port)))
	if err != nil {
		return err
	}
	_ = conn.Close()
	return nil
}

// --- Provider interface implementation (account-backed records) ---

type cfZone struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type cfZonesResponse struct {
	Success    bool      `json:"success"`
	Errors     []cfError `json:"errors"`
	Result     []cfZone  `json:"result"`
	ResultInfo struct {
		TotalCount int `json:"total_count"`
	} `json:"result_info"`
}

// ListZones returns zones visible to the token, optionally filtered by an
// exact zone name. It also reports the total count for validation summaries.
func (c *CloudflareClient) ListZones(ctx context.Context, token, name string) ([]cfZone, int, error) {
	endpoint := fmt.Sprintf("%s/zones?per_page=50", c.baseURL)
	if strings.TrimSpace(name) != "" {
		endpoint += "&name=" + url.QueryEscape(strings.TrimSpace(name))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode >= 300 {
		return nil, 0, fmt.Errorf("cloudflare list zones failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed cfZonesResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, 0, err
	}
	if !parsed.Success {
		return nil, 0, formatCFErrors(parsed.Errors)
	}
	return parsed.Result, parsed.ResultInfo.TotalCount, nil
}

type cloudflareProvider struct {
	client *CloudflareClient
}

func (p *cloudflareProvider) ID() string { return "cloudflare" }

func (p *cloudflareProvider) token(creds map[string]string) (string, error) {
	return requireCreds("cloudflare", creds, "api_token")
}

func (p *cloudflareProvider) Validate(ctx context.Context, creds map[string]string) (string, error) {
	token, err := p.token(creds)
	if err != nil {
		return "", err
	}
	zones, total, err := p.client.ListZones(ctx, token, "")
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(zones))
	for _, z := range zones {
		names = append(names, z.Name)
	}
	return summarizeZones(names, total), nil
}

func (p *cloudflareProvider) ResolveZone(ctx context.Context, creds map[string]string, fqdn string) (Zone, error) {
	token, err := p.token(creds)
	if err != nil {
		return Zone{}, err
	}
	for _, candidate := range zoneCandidates(fqdn) {
		zones, _, err := p.client.ListZones(ctx, token, candidate)
		if err != nil {
			return Zone{}, err
		}
		for _, z := range zones {
			if strings.EqualFold(z.Name, candidate) {
				return Zone{ID: z.ID, Name: z.Name}, nil
			}
		}
	}
	return Zone{}, fmt.Errorf("Cloudflare 账号下未找到 %s 所属的 Zone", fqdn)
}

func (p *cloudflareProvider) SyncRecord(ctx context.Context, creds map[string]string, zone Zone, fqdn, recordType, ip string, ttl int, proxied bool) (bool, error) {
	token, err := p.token(creds)
	if err != nil {
		return false, err
	}
	if zone.ID == "" {
		return false, errors.New("Cloudflare Zone ID 为空")
	}
	return p.client.SyncRecord(ctx, token, zone.ID, fqdn, recordType, ip, ttl, proxied)
}
