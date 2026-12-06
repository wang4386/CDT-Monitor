package ddns

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	tencentContentType = "application/json; charset=utf-8"
	tencentPageSize    = 100
)

// tencentProvider uses the DNSPod service of Tencent Cloud API 3.0.
type tencentProvider struct {
	baseURL string
	http    *http.Client
}

func (p *tencentProvider) ID() string { return "tencent" }

func tencentAuthorization(host, action, secretID, secretKey string, timestamp int64, body []byte) string {
	const algorithm = "TC3-HMAC-SHA256"
	const signedHeaders = "content-type;host;x-tc-action"
	const service = "dnspod"
	const terminal = "tc3_request"

	canonical := fmt.Sprintf("POST\n/\n\ncontent-type:%s\nhost:%s\nx-tc-action:%s\n\n%s\n%x",
		tencentContentType, strings.ToLower(host), strings.ToLower(action), signedHeaders, sha256.Sum256(body))
	date := time.Unix(timestamp, 0).UTC().Format("2006-01-02")
	scope := date + "/" + service + "/" + terminal
	stringToSign := fmt.Sprintf("%s\n%d\n%s\n%x", algorithm, timestamp, scope, sha256.Sum256([]byte(canonical)))

	hmacSHA256 := func(key []byte, message string) []byte {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(message))
		return mac.Sum(nil)
	}
	kDate := hmacSHA256([]byte("TC3"+secretKey), date)
	kService := hmacSHA256(kDate, service)
	kSigning := hmacSHA256(kService, terminal)
	return fmt.Sprintf("%s Credential=%s/%s, SignedHeaders=%s, Signature=%x",
		algorithm, secretID, scope, signedHeaders, hmacSHA256(kSigning, stringToSign))
}

type tencentAPIError struct {
	Code      string
	Message   string
	action    string
	requestID string
}

func (e *tencentAPIError) Error() string {
	message := fmt.Sprintf("tencent %s error: %s (code %s)", e.action, e.Message, e.Code)
	if e.requestID != "" {
		message += fmt.Sprintf(" (request ID %s)", e.requestID)
	}
	return message
}

func (p *tencentProvider) call(ctx context.Context, creds map[string]string, action string, params map[string]any, result any) error {
	secretID, err := requireCreds(p.ID(), creds, "secret_id")
	if err != nil {
		return err
	}
	secretKey, err := requireCreds(p.ID(), creds, "secret_key")
	if err != nil {
		return err
	}
	payload, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(p.baseURL, "/")+"/", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	timestamp := time.Now().Unix()
	req.Header.Set("Content-Type", tencentContentType)
	req.Header.Set("User-Agent", "CDT-Monitor DDNS Extension/1.0")
	req.Header.Set("X-TC-Action", action)
	req.Header.Set("X-TC-Version", "2021-03-23")
	req.Header.Set("X-TC-Timestamp", strconv.FormatInt(timestamp, 10))
	req.Header.Set("Authorization", tencentAuthorization(req.URL.Host, action, secretID, secretKey, timestamp, payload))

	resp, err := p.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	var envelope struct {
		Response *json.RawMessage
	}
	var status struct {
		Error     *tencentAPIError
		RequestID string `json:"RequestId"`
	}
	decodeErr := json.Unmarshal(body, &envelope)
	if decodeErr == nil && envelope.Response != nil {
		decodeErr = json.Unmarshal(*envelope.Response, &status)
		if decodeErr == nil && status.Error != nil {
			status.Error.action = action
			status.Error.requestID = status.RequestID
			return status.Error
		}
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("tencent %s failed (HTTP %d): %s", action, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if decodeErr != nil {
		return fmt.Errorf("tencent %s returned invalid JSON: %w", action, decodeErr)
	}
	if envelope.Response == nil {
		return fmt.Errorf("tencent %s response is missing the Response envelope", action)
	}
	if result != nil {
		if err := json.Unmarshal(*envelope.Response, result); err != nil {
			return fmt.Errorf("tencent %s returned invalid JSON: %w", action, err)
		}
	}
	return nil
}

type tencentDomainList struct {
	DomainCountInfo struct {
		TotalCount  *int
		DomainTotal *int
	}
	DomainList []struct {
		Name string
	}
}

func (p *tencentProvider) listDomains(ctx context.Context, creds map[string]string) ([]string, int, error) {
	var names []string
	total := -1
	for offset := 0; ; offset += tencentPageSize {
		var page tencentDomainList
		err := p.call(ctx, creds, "DescribeDomainList", map[string]any{
			"Offset": offset,
			"Limit":  tencentPageSize,
		}, &page)
		if err != nil {
			return nil, 0, err
		}
		if offset == 0 {
			if page.DomainCountInfo.TotalCount != nil {
				total = *page.DomainCountInfo.TotalCount
			} else if page.DomainCountInfo.DomainTotal != nil {
				total = *page.DomainCountInfo.DomainTotal
			}
		}
		for _, d := range page.DomainList {
			names = append(names, d.Name)
		}
		if len(page.DomainList) < tencentPageSize || (total >= 0 && len(names) >= total) {
			return names, total, nil
		}
	}
}

func (p *tencentProvider) Validate(ctx context.Context, creds map[string]string) (string, error) {
	names, total, err := p.listDomains(ctx, creds)
	if err != nil {
		return "", err
	}
	return summarizeZones(names, total), nil
}

func (p *tencentProvider) ResolveZone(ctx context.Context, creds map[string]string, fqdn string) (Zone, error) {
	names, _, err := p.listDomains(ctx, creds)
	if err != nil {
		return Zone{}, err
	}
	byName := make(map[string]string, len(names))
	for _, name := range names {
		byName[strings.ToLower(name)] = name
	}
	for _, candidate := range zoneCandidates(fqdn) {
		if name, ok := byName[candidate]; ok {
			// Tencent record actions address the zone by domain name, not numeric ID.
			return Zone{ID: name, Name: name}, nil
		}
	}
	return Zone{}, fmt.Errorf("腾讯云 DNSPod 账号下未找到 %s 所属的域名", fqdn)
}

type tencentRecord struct {
	ID    uint64 `json:"RecordId"`
	Name  string
	Type  string
	Value string
	TTL   int
	Line  string
}

func (p *tencentProvider) SyncRecord(ctx context.Context, creds map[string]string, zone Zone, fqdn, recordType, ip string, ttl int, _ bool) (bool, error) {
	if err := validateIPForType(ip, recordType); err != nil {
		return false, err
	}
	if zone.ID == "" || zone.Name == "" {
		return false, fmt.Errorf("腾讯云 DNSPod Zone 信息不完整")
	}
	if ttl <= 0 {
		ttl = 600
	}
	sub := relativeName(fqdn, zone.Name)

	var existing *tencentRecord
	for offset := 0; ; offset += tencentPageSize {
		var page struct {
			RecordList []tencentRecord
		}
		err := p.call(ctx, creds, "DescribeRecordList", map[string]any{
			"Domain":     zone.Name,
			"Subdomain":  sub,
			"RecordType": recordType,
			"Offset":     offset,
			"Limit":      tencentPageSize,
		}, &page)
		if err != nil {
			var apiErr *tencentAPIError
			if errors.As(err, &apiErr) && apiErr.Code == "ResourceNotFound.NoDataOfRecord" {
				break // DNSPod can report an empty record list as an API error.
			}
			return false, err
		}
		for i := range page.RecordList {
			r := &page.RecordList[i]
			if strings.EqualFold(r.Name, sub) && strings.EqualFold(r.Type, recordType) {
				if existing != nil {
					return false, fmt.Errorf("腾讯云 DNSPod 上 %s 存在多条 %s 记录，拒绝自动覆盖", fqdn, recordType)
				}
				existing = r
			}
		}
		if len(page.RecordList) < tencentPageSize {
			break
		}
	}

	params := map[string]any{
		"Domain":     zone.Name,
		"SubDomain":  sub,
		"RecordType": recordType,
		"RecordLine": "默认",
		"Value":      ip,
		"TTL":        ttl,
	}
	action := "CreateRecord"
	if existing != nil {
		if equalIP(existing.Value, ip) && existing.TTL == ttl {
			return false, nil
		}
		action = "ModifyRecord"
		params["RecordId"] = existing.ID
	}
	err := p.call(ctx, creds, action, params, nil)
	return err == nil, err
}
