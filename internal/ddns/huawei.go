package ddns

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// huaweiProvider implements the Provider interface against the Huawei Cloud
// DNS API, signed with the SDK-HMAC-SHA256 scheme. baseTemplate, when set
// (tests/private deployments), is used verbatim as the service endpoint;
// otherwise the endpoint is derived from the region credential.
type huaweiProvider struct {
	baseTemplate string
	http         *http.Client
}

func (p *huaweiProvider) ID() string { return "huawei" }

func (p *huaweiProvider) endpoint(creds map[string]string) string {
	if p.baseTemplate != "" {
		return strings.TrimRight(p.baseTemplate, "/")
	}
	region := strings.TrimSpace(creds["region"])
	if region == "" {
		region = "cn-north-4"
	}
	return "https://dns." + region + ".myhuaweicloud.com"
}

func huaweiHashHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func huaweiHmacHex(key, data string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(data))
	return hex.EncodeToString(mac.Sum(nil))
}

// sign applies the SDK-HMAC-SHA256 authorization scheme to the request.
func (p *huaweiProvider) sign(req *http.Request, creds map[string]string, payload []byte) error {
	ak, err := requireCreds("huawei", creds, "access_key_id")
	if err != nil {
		return err
	}
	sk, err := requireCreds("huawei", creds, "secret_access_key")
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format("20060102T150405Z")
	req.Header.Set("X-Sdk-Date", now)
	req.Header.Set("Content-Type", "application/json")
	if pid := strings.TrimSpace(creds["project_id"]); pid != "" {
		req.Header.Set("X-Project-Id", pid)
	}

	signedHeaderNames := []string{"content-type", "host", "x-sdk-date"}
	if req.Header.Get("X-Project-Id") != "" {
		signedHeaderNames = append(signedHeaderNames, "x-project-id")
	}
	sort.Strings(signedHeaderNames)
	headerValues := map[string]string{
		"content-type": req.Header.Get("Content-Type"),
		"host":         req.Host,
		"x-sdk-date":   now,
	}
	if v := req.Header.Get("X-Project-Id"); v != "" {
		headerValues["x-project-id"] = v
	}
	var canonicalHeaders strings.Builder
	for _, name := range signedHeaderNames {
		canonicalHeaders.WriteString(name + ":" + strings.TrimSpace(headerValues[name]) + "\n")
	}
	canonicalURI := req.URL.EscapedPath()
	if !strings.HasSuffix(canonicalURI, "/") {
		canonicalURI += "/"
	}
	canonicalQuery := req.URL.RawQuery
	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders.String(),
		strings.Join(signedHeaderNames, ";"),
		huaweiHashHex(payload),
	}, "\n")
	stringToSign := "SDK-HMAC-SHA256\n" + now + "\n" + huaweiHashHex([]byte(canonicalRequest))
	signature := huaweiHmacHex(sk, stringToSign)
	req.Header.Set("Authorization", fmt.Sprintf("SDK-HMAC-SHA256 Access=%s, SignedHeaders=%s, Signature=%s",
		ak, strings.Join(signedHeaderNames, ";"), signature))
	return nil
}

func (p *huaweiProvider) call(ctx context.Context, creds map[string]string, method, path string, query url.Values, payload any) ([]byte, error) {
	var raw []byte
	if payload != nil {
		var err error
		raw, err = json.Marshal(payload)
		if err != nil {
			return nil, err
		}
	}
	endpoint := p.endpoint(creds) + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if err := p.sign(req, creds, raw); err != nil {
		return nil, err
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		var apiErr struct {
			ErrorCode string `json:"error_code"`
			ErrorMsg  string `json:"error_msg"`
		}
		if json.Unmarshal(body, &apiErr) == nil && apiErr.ErrorCode != "" {
			return nil, fmt.Errorf("huawei dns %s %s error: %s (%s)", method, path, apiErr.ErrorMsg, apiErr.ErrorCode)
		}
		return nil, fmt.Errorf("huawei dns %s %s failed (HTTP %d): %s", method, path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

type huaweiZone struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type huaweiZoneList struct {
	Zones    []huaweiZone `json:"zones"`
	Metadata struct {
		TotalCount int `json:"total_count"`
	} `json:"metadata"`
}

func (p *huaweiProvider) listZones(ctx context.Context, creds map[string]string) ([]huaweiZone, int, error) {
	body, err := p.call(ctx, creds, http.MethodGet, "/v2/zones", url.Values{"limit": {"500"}}, nil)
	if err != nil {
		return nil, 0, err
	}
	var parsed huaweiZoneList
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, 0, err
	}
	return parsed.Zones, parsed.Metadata.TotalCount, nil
}

func (p *huaweiProvider) Validate(ctx context.Context, creds map[string]string) (string, error) {
	zones, total, err := p.listZones(ctx, creds)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(zones))
	for _, z := range zones {
		names = append(names, strings.TrimSuffix(z.Name, "."))
	}
	return summarizeZones(names, total), nil
}

func (p *huaweiProvider) ResolveZone(ctx context.Context, creds map[string]string, fqdn string) (Zone, error) {
	zones, _, err := p.listZones(ctx, creds)
	if err != nil {
		return Zone{}, err
	}
	byName := make(map[string]huaweiZone, len(zones))
	for _, z := range zones {
		byName[strings.TrimSuffix(strings.ToLower(z.Name), ".")] = z
	}
	for _, candidate := range zoneCandidates(fqdn) {
		if z, ok := byName[candidate]; ok {
			return Zone{ID: z.ID, Name: strings.TrimSuffix(z.Name, ".")}, nil
		}
	}
	return Zone{}, fmt.Errorf("华为云 DNS 账号下未找到 %s 所属的公有域名", fqdn)
}

type huaweiRecordset struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	TTL     int      `json:"ttl"`
	Records []string `json:"records"`
}

type huaweiRecordsetList struct {
	Recordsets []huaweiRecordset `json:"recordsets"`
}

func (p *huaweiProvider) SyncRecord(ctx context.Context, creds map[string]string, zone Zone, fqdn, recordType, ip string, ttl int, _ bool) (bool, error) {
	if err := validateIPForType(ip, recordType); err != nil {
		return false, err
	}
	if zone.ID == "" {
		return false, fmt.Errorf("华为云 DNS Zone ID 为空")
	}
	if ttl <= 0 {
		ttl = 300
	}
	dottedName := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(fqdn)), ".") + "."
	query := url.Values{"name": {dottedName}, "type": {recordType}}
	body, err := p.call(ctx, creds, http.MethodGet, "/v2/zones/"+url.PathEscape(zone.ID)+"/recordsets", query, nil)
	if err != nil {
		return false, err
	}
	var list huaweiRecordsetList
	if err := json.Unmarshal(body, &list); err != nil {
		return false, err
	}
	var existing *huaweiRecordset
	for i := range list.Recordsets {
		r := &list.Recordsets[i]
		if strings.EqualFold(r.Name, dottedName) && strings.EqualFold(r.Type, recordType) {
			if existing != nil {
				return false, fmt.Errorf("华为云 DNS 上 %s 存在多条 %s 记录集，拒绝自动覆盖", fqdn, recordType)
			}
			existing = r
		}
	}
	if existing != nil {
		if len(existing.Records) == 1 && equalIP(existing.Records[0], ip) && existing.TTL == ttl {
			return false, nil
		}
		_, err = p.call(ctx, creds, http.MethodPut, "/v2/zones/"+url.PathEscape(zone.ID)+"/recordsets/"+url.PathEscape(existing.ID), nil, map[string]any{
			"name":    dottedName,
			"type":    recordType,
			"ttl":     ttl,
			"records": []string{ip},
		})
		return err == nil, err
	}
	_, err = p.call(ctx, creds, http.MethodPost, "/v2/zones/"+url.PathEscape(zone.ID)+"/recordsets", nil, map[string]any{
		"name":    dottedName,
		"type":    recordType,
		"ttl":     ttl,
		"records": []string{ip},
	})
	return err == nil, err
}
