package ddns

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// aliyunProvider implements the Provider interface against the Aliyun DNS
// (Alidns) RPC API, signed with HMAC-SHA1 as documented for API version
// 2015-01-09.
type aliyunProvider struct {
	baseURL string
	http    *http.Client
}

func (p *aliyunProvider) ID() string { return "aliyun" }

// aliyunPercentEncode follows Aliyun's RFC 3986 percent-encoding rules.
func aliyunPercentEncode(s string) string {
	enc := url.QueryEscape(s)
	enc = strings.ReplaceAll(enc, "+", "%20")
	enc = strings.ReplaceAll(enc, "*", "%2A")
	enc = strings.ReplaceAll(enc, "%7E", "~")
	return enc
}

func (p *aliyunProvider) call(ctx context.Context, creds map[string]string, action string, params map[string]string) ([]byte, error) {
	akID, err := requireCreds("aliyun", creds, "access_key_id")
	if err != nil {
		return nil, err
	}
	akSecret, err := requireCreds("aliyun", creds, "access_key_secret")
	if err != nil {
		return nil, err
	}
	all := map[string]string{
		"Format":           "JSON",
		"Version":          "2015-01-09",
		"AccessKeyId":      akID,
		"SignatureMethod":  "HMAC-SHA1",
		"SignatureVersion": "1.0",
		"Timestamp":        time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"SignatureNonce":   fmt.Sprintf("%d", time.Now().UnixNano()),
		"Action":           action,
	}
	for k, v := range params {
		all[k] = v
	}
	keys := sortedKeys(all)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, aliyunPercentEncode(k)+"="+aliyunPercentEncode(all[k]))
	}
	canonical := strings.Join(pairs, "&")
	stringToSign := "GET&%2F&" + aliyunPercentEncode(canonical)
	mac := hmac.New(sha1.New, []byte(akSecret+"&"))
	mac.Write([]byte(stringToSign))
	signature := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	endpoint := strings.TrimRight(p.baseURL, "/") + "/?Signature=" + url.QueryEscape(signature) + "&" + canonical
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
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
			Code    string `json:"Code"`
			Message string `json:"Message"`
		}
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Code != "" {
			return nil, fmt.Errorf("aliyun dns %s error: %s (%s)", action, apiErr.Message, apiErr.Code)
		}
		return nil, fmt.Errorf("aliyun dns %s failed (HTTP %d): %s", action, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

type aliyunDomain struct {
	DomainID   string `json:"DomainId"`
	DomainName string `json:"DomainName"`
}

type aliyunDomainList struct {
	TotalCount int `json:"TotalCount"`
	Domains    struct {
		Domain []aliyunDomain `json:"Domain"`
	} `json:"Domains"`
}

func (p *aliyunProvider) listDomains(ctx context.Context, creds map[string]string) ([]aliyunDomain, int, error) {
	body, err := p.call(ctx, creds, "DescribeDomains", map[string]string{"PageNumber": "1", "PageSize": "100"})
	if err != nil {
		return nil, 0, err
	}
	var parsed aliyunDomainList
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, 0, err
	}
	return parsed.Domains.Domain, parsed.TotalCount, nil
}

func (p *aliyunProvider) Validate(ctx context.Context, creds map[string]string) (string, error) {
	domains, total, err := p.listDomains(ctx, creds)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(domains))
	for _, d := range domains {
		names = append(names, d.DomainName)
	}
	return summarizeZones(names, total), nil
}

func (p *aliyunProvider) ResolveZone(ctx context.Context, creds map[string]string, fqdn string) (Zone, error) {
	domains, _, err := p.listDomains(ctx, creds)
	if err != nil {
		return Zone{}, err
	}
	byName := make(map[string]aliyunDomain, len(domains))
	for _, d := range domains {
		byName[strings.ToLower(d.DomainName)] = d
	}
	for _, candidate := range zoneCandidates(fqdn) {
		if d, ok := byName[candidate]; ok {
			return Zone{ID: d.DomainID, Name: d.DomainName}, nil
		}
	}
	return Zone{}, fmt.Errorf("阿里云 DNS 账号下未找到 %s 所属的域名", fqdn)
}

type aliyunRecord struct {
	RecordID string `json:"RecordId"`
	RR       string `json:"RR"`
	Type     string `json:"Type"`
	Value    string `json:"Value"`
	TTL      int    `json:"TTL"`
}

type aliyunRecordList struct {
	DomainRecords struct {
		Record []aliyunRecord `json:"Record"`
	} `json:"DomainRecords"`
}

func (p *aliyunProvider) SyncRecord(ctx context.Context, creds map[string]string, zone Zone, fqdn, recordType, ip string, ttl int, _ bool) (bool, error) {
	if err := validateIPForType(ip, recordType); err != nil {
		return false, err
	}
	if zone.Name == "" {
		return false, fmt.Errorf("阿里云 DNS Zone 信息不完整")
	}
	if ttl <= 0 {
		ttl = 600
	}
	rr := relativeName(fqdn, zone.Name)
	body, err := p.call(ctx, creds, "DescribeDomainRecords", map[string]string{
		"DomainName":  zone.Name,
		"TypeKeyWord": recordType,
		"PageNumber":  "1",
		"PageSize":    "500",
	})
	if err != nil {
		return false, err
	}
	var list aliyunRecordList
	if err := json.Unmarshal(body, &list); err != nil {
		return false, err
	}
	var existing *aliyunRecord
	for i := range list.DomainRecords.Record {
		r := &list.DomainRecords.Record[i]
		if strings.EqualFold(r.RR, rr) && strings.EqualFold(r.Type, recordType) {
			if existing != nil {
				return false, fmt.Errorf("阿里云 DNS 上 %s 存在多条 %s 记录，拒绝自动覆盖", fqdn, recordType)
			}
			existing = r
		}
	}
	if existing != nil {
		if equalIP(existing.Value, ip) && existing.TTL == ttl {
			return false, nil
		}
		_, err = p.call(ctx, creds, "UpdateDomainRecord", map[string]string{
			"RecordId": existing.RecordID,
			"RR":       rr,
			"Type":     recordType,
			"Value":    ip,
			"TTL":      strconv.Itoa(ttl),
		})
		return err == nil, err
	}
	_, err = p.call(ctx, creds, "AddDomainRecord", map[string]string{
		"DomainName": zone.Name,
		"RR":         rr,
		"Type":       recordType,
		"Value":      ip,
		"TTL":        strconv.Itoa(ttl),
	})
	return err == nil, err
}
