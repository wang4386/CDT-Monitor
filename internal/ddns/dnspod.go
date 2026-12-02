package ddns

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// dnspodProvider implements the Provider interface against the legacy DNSPod
// API (https://dnsapi.cn), authenticated with an API Token (login_token).
type dnspodProvider struct {
	baseURL string
	http    *http.Client
}

func (p *dnspodProvider) ID() string { return "dnspod" }

type dnspodStatus struct {
	Status struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"status"`
}

func (p *dnspodProvider) call(ctx context.Context, creds map[string]string, action string, params url.Values) ([]byte, error) {
	tokenID, err := requireCreds("dnspod", creds, "token_id")
	if err != nil {
		return nil, err
	}
	token, err := requireCreds("dnspod", creds, "token")
	if err != nil {
		return nil, err
	}
	form := url.Values{}
	for k, vs := range params {
		for _, v := range vs {
			form.Add(k, v)
		}
	}
	form.Set("login_token", tokenID+","+token)
	form.Set("format", "json")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(p.baseURL, "/")+"/"+action, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "CDT-Monitor DDNS Extension/1.0")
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
		return nil, fmt.Errorf("dnspod %s failed (HTTP %d): %s", action, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var status dnspodStatus
	if err := json.Unmarshal(body, &status); err != nil {
		return nil, fmt.Errorf("dnspod %s returned invalid JSON: %w", action, err)
	}
	if status.Status.Code != "1" {
		return nil, fmt.Errorf("dnspod %s error: %s (code %s)", action, status.Status.Message, status.Status.Code)
	}
	return body, nil
}

type dnspodDomain struct {
	ID   json.Number `json:"id"`
	Name string      `json:"name"`
}

type dnspodDomainList struct {
	Info struct {
		DomainTotal int `json:"domain_total"`
	} `json:"info"`
	Domains []dnspodDomain `json:"domains"`
}

func (p *dnspodProvider) listDomains(ctx context.Context, creds map[string]string) ([]dnspodDomain, int, error) {
	body, err := p.call(ctx, creds, "Domain.List", url.Values{"length": {"100"}})
	if err != nil {
		return nil, 0, err
	}
	var parsed dnspodDomainList
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, 0, err
	}
	return parsed.Domains, parsed.Info.DomainTotal, nil
}

func (p *dnspodProvider) Validate(ctx context.Context, creds map[string]string) (string, error) {
	domains, total, err := p.listDomains(ctx, creds)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(domains))
	for _, d := range domains {
		names = append(names, d.Name)
	}
	return summarizeZones(names, total), nil
}

func (p *dnspodProvider) ResolveZone(ctx context.Context, creds map[string]string, fqdn string) (Zone, error) {
	domains, _, err := p.listDomains(ctx, creds)
	if err != nil {
		return Zone{}, err
	}
	byName := make(map[string]dnspodDomain, len(domains))
	for _, d := range domains {
		byName[strings.ToLower(d.Name)] = d
	}
	for _, candidate := range zoneCandidates(fqdn) {
		if d, ok := byName[candidate]; ok {
			return Zone{ID: d.ID.String(), Name: d.Name}, nil
		}
	}
	return Zone{}, fmt.Errorf("DNSPod 账号下未找到 %s 所属的域名", fqdn)
}

type dnspodRecord struct {
	ID    json.Number `json:"id"`
	Name  string      `json:"name"`
	Type  string      `json:"type"`
	Value string      `json:"value"`
	TTL   json.Number `json:"ttl"`
}

type dnspodRecordList struct {
	Records []dnspodRecord `json:"records"`
}

func (p *dnspodProvider) SyncRecord(ctx context.Context, creds map[string]string, zone Zone, fqdn, recordType, ip string, ttl int, _ bool) (bool, error) {
	if err := validateIPForType(ip, recordType); err != nil {
		return false, err
	}
	if zone.ID == "" || zone.Name == "" {
		return false, fmt.Errorf("DNSPod Zone 信息不完整")
	}
	if ttl <= 0 {
		ttl = 600
	}
	sub := relativeName(fqdn, zone.Name)
	body, err := p.call(ctx, creds, "Record.List", url.Values{"domain_id": {zone.ID}})
	if err != nil {
		return false, err
	}
	var list dnspodRecordList
	if err := json.Unmarshal(body, &list); err != nil {
		return false, err
	}
	var existing *dnspodRecord
	for i := range list.Records {
		r := &list.Records[i]
		if strings.EqualFold(r.Name, sub) && strings.EqualFold(r.Type, recordType) {
			if existing != nil {
				return false, fmt.Errorf("DNSPod 上 %s 存在多条 %s 记录，拒绝自动覆盖", fqdn, recordType)
			}
			existing = r
		}
	}
	if existing != nil {
		existingTTL, _ := strconv.Atoi(existing.TTL.String())
		if equalIP(existing.Value, ip) && existingTTL == ttl {
			return false, nil
		}
		_, err = p.call(ctx, creds, "Record.Modify", url.Values{
			"domain_id":      {zone.ID},
			"record_id":      {existing.ID.String()},
			"sub_domain":     {sub},
			"record_type":    {recordType},
			"record_line_id": {"0"},
			"value":          {ip},
			"ttl":            {strconv.Itoa(ttl)},
		})
		return err == nil, err
	}
	_, err = p.call(ctx, creds, "Record.Create", url.Values{
		"domain_id":      {zone.ID},
		"sub_domain":     {sub},
		"record_type":    {recordType},
		"record_line_id": {"0"},
		"value":          {ip},
		"ttl":            {strconv.Itoa(ttl)},
	})
	return err == nil, err
}
