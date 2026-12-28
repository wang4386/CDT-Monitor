package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/ddns"
	"github.com/wang4386/CDT-Monitor/internal/provider"
)

const defaultDDNSTokenSettingKey = "ext_ddns_default_api_token"

func (s *Store) GetSetting(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		key, value,
	)
	return err
}

func (s *Store) SetAccountIPv6Verified(ctx context.Context, id int64, verified bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE accounts SET ipv6_verified=? WHERE id=? AND deleted_at=0`, boolInt(verified), id)
	return err
}

func (s *Store) IsAccountIPv6Verified(ctx context.Context, id int64) (bool, error) {
	var verified int
	err := s.db.QueryRowContext(ctx, `SELECT ipv6_verified FROM accounts WHERE id=? AND deleted_at=0`, id).Scan(&verified)
	if err != nil {
		return false, err
	}
	return verified == 1, nil
}

func (s *Store) HasDefaultDDNSToken(ctx context.Context) (bool, error) {
	val, ok, err := s.GetSetting(ctx, defaultDDNSTokenSettingKey)
	if err != nil {
		return false, err
	}
	return ok && strings.TrimSpace(val) != "", nil
}

func (s *Store) GetDefaultDDNSToken(ctx context.Context) (string, error) {
	enc, ok, err := s.GetSetting(ctx, defaultDDNSTokenSettingKey)
	if err != nil || !ok || strings.TrimSpace(enc) == "" {
		return "", err
	}
	return s.Decrypt(enc)
}

func (s *Store) SetDefaultDDNSToken(ctx context.Context, token string) error {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return s.SetSetting(ctx, defaultDDNSTokenSettingKey, "")
	}
	enc, err := s.Encrypt(trimmed)
	if err != nil {
		return err
	}
	return s.SetSetting(ctx, defaultDDNSTokenSettingKey, enc)
}

func normalizeDDNSAccountIDs(ids []int64, fallback int64) []int64 {
	src := ids
	if len(src) == 0 && fallback > 0 {
		src = []int64{fallback}
	}
	out := make([]int64, 0, len(src))
	seen := make(map[int64]struct{}, len(src))
	for _, id := range src {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func decodeDDNSAccountIDs(raw string, fallback int64) []int64 {
	var ids []int64
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &ids)
	}
	return normalizeDDNSAccountIDs(ids, fallback)
}

func (s *Store) ListDDNSRecords(ctx context.Context, includeSecret bool) ([]ddns.RecordConfig, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT d.id, d.name, d.zone_id, d.api_token, d.record_type, d.proxied, d.ttl, d.probe_port, d.account_id, d.account_ids, d.active_account_id, d.enabled, d.last_ip, d.last_sync_at, d.last_error, d.provider_account_id, d.color, COALESCE(pa.provider, ''), d.strategy, d.balance_threshold_gb, d.exhaust_percent
		FROM ddns_records d LEFT JOIN ddns_provider_accounts pa ON pa.id = d.provider_account_id ORDER BY d.id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []ddns.RecordConfig
	for rows.Next() {
		var r ddns.RecordConfig
		var encToken, accountIDsRaw string
		var proxied, enabled int
		var syncAt int64
		if err := rows.Scan(&r.ID, &r.Name, &r.ZoneID, &encToken, &r.RecordType, &proxied, &r.TTL, &r.ProbePort, &r.AccountID, &accountIDsRaw, &r.ActiveAccountID, &enabled, &r.LastIP, &syncAt, &r.LastError, &r.ProviderAccountID, &r.Color, &r.Provider, &r.Strategy, &r.BalanceThresholdGB, &r.ExhaustPercent); err != nil {
			return nil, err
		}
		r.Proxied = proxied == 1
		r.Enabled = enabled == 1
		r.AccountIDs = decodeDDNSAccountIDs(accountIDsRaw, r.AccountID)
		if len(r.AccountIDs) > 0 && r.AccountID <= 0 {
			r.AccountID = r.AccountIDs[0]
		}
		if syncAt > 0 {
			r.LastSyncAt = time.Unix(syncAt, 0).UTC()
		}
		r.TokenConfigured = encToken != ""
		if includeSecret && encToken != "" {
			plain, err := s.Decrypt(encToken)
			if err != nil {
				return nil, err
			}
			r.APIToken = plain
		}
		list = append(list, r)
	}
	if list == nil {
		list = []ddns.RecordConfig{}
	}
	return list, rows.Err()
}

func (s *Store) SaveDDNSRecord(ctx context.Context, rec ddns.RecordConfig) (int64, error) {
	rec.Name = strings.TrimSpace(rec.Name)
	rec.ZoneID = strings.TrimSpace(rec.ZoneID)
	rec.RecordType = strings.ToUpper(strings.TrimSpace(rec.RecordType))
	rec.Color = strings.TrimSpace(rec.Color)
	if rec.Color != "" && !validDDNSColor(rec.Color) {
		return 0, errors.New("颜色必须是 #RRGGBB 格式")
	}
	switch rec.Strategy {
	case "", "priority":
		rec.Strategy = "priority"
	case "balance", "exhaust":
	default:
		return 0, fmt.Errorf("不支持的切换策略: %s", rec.Strategy)
	}
	if rec.BalanceThresholdGB <= 0 {
		rec.BalanceThresholdGB = 10
	}
	if rec.BalanceThresholdGB > 100000 {
		return 0, errors.New("差值阈值需在 0–100000 GB 之间")
	}
	if rec.ExhaustPercent <= 0 {
		rec.ExhaustPercent = 95
	}
	if rec.ExhaustPercent < 50 || rec.ExhaustPercent > 100 {
		return 0, errors.New("耗尽百分比需在 50–100 之间")
	}
	if rec.Name == "" {
		return 0, errors.New("域名不能为空")
	}
	if rec.ProviderAccountID > 0 {
		var acctExists int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ddns_provider_accounts WHERE id=?`, rec.ProviderAccountID).Scan(&acctExists); err != nil {
			return 0, err
		}
		if acctExists == 0 {
			return 0, fmt.Errorf("DNS 账号 #%d 不存在", rec.ProviderAccountID)
		}
	} else if rec.ZoneID == "" {
		return 0, errors.New("域名和 Zone ID 不能为空")
	}
	if rec.RecordType != "A" && rec.RecordType != "AAAA" {
		return 0, fmt.Errorf("不支持的记录类型: %s", rec.RecordType)
	}
	rec.AccountIDs = normalizeDDNSAccountIDs(rec.AccountIDs, rec.AccountID)
	if len(rec.AccountIDs) == 0 {
		return 0, errors.New("请选择至少一个绑定实例")
	}
	rec.AccountID = rec.AccountIDs[0]
	if rec.ProbePort < 0 || rec.ProbePort > 65535 {
		return 0, errors.New("探活端口必须在 0 到 65535 之间")
	}
	ttl, err := ddns.ValidateTTL(rec.TTL)
	if err != nil {
		return 0, err
	}
	if rec.Proxied {
		ttl = 1
	}
	rec.TTL = ttl

	boundProviders := make(map[int64]string, len(rec.AccountIDs))
	for _, acctID := range rec.AccountIDs {
		var prov string
		if err := s.db.QueryRowContext(ctx, `SELECT provider FROM accounts WHERE id=? AND deleted_at=0`, acctID).Scan(&prov); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return 0, fmt.Errorf("实例 #%d 不存在", acctID)
			}
			return 0, err
		}
		boundProviders[acctID] = provider.NormalizeProvider(prov)
	}
	existingBound := map[int64]bool{}
	var oldName, oldZone, oldType, oldAcctIDs string
	var oldAcctID, oldProviderAccountID int64
	var hasToken int
	var oldStrategy string
	var oldBalance, oldExhaust float64
	if rec.ID > 0 {
		err := s.db.QueryRowContext(ctx,
			`SELECT name, zone_id, record_type, account_id, account_ids, api_token != '', provider_account_id, strategy, balance_threshold_gb, exhaust_percent FROM ddns_records WHERE id=?`,
			rec.ID,
		).Scan(&oldName, &oldZone, &oldType, &oldAcctID, &oldAcctIDs, &hasToken, &oldProviderAccountID, &oldStrategy, &oldBalance, &oldExhaust)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("DDNS 记录 #%d 不存在", rec.ID)
		}
		if err != nil {
			return 0, err
		}
		for _, id := range decodeDDNSAccountIDs(oldAcctIDs, oldAcctID) {
			existingBound[id] = true
		}
	}
	for _, acctID := range rec.AccountIDs {
		if existingBound[acctID] {
			continue
		}
		enabled, enErr := s.IsProviderEnabled(ctx, boundProviders[acctID])
		if enErr != nil {
			return 0, enErr
		}
		if !enabled {
			return 0, fmt.Errorf("%w: %s 扩展已停用，无法新增绑定实例 #%d", provider.ErrDisabled, provider.DisplayName(boundProviders[acctID]), acctID)
		}
	}
	accountIDsBytes, err := json.Marshal(rec.AccountIDs)
	if err != nil {
		return 0, err
	}
	accountIDsJSON := string(accountIDsBytes)

	var dup int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM ddns_records WHERE LOWER(zone_id)=LOWER(?) AND LOWER(name)=LOWER(?) AND UPPER(record_type)=UPPER(?) AND provider_account_id=? AND id != ?`,
		rec.ZoneID, rec.Name, rec.RecordType, rec.ProviderAccountID, rec.ID,
	).Scan(&dup); err != nil {
		return 0, err
	}
	if dup > 0 {
		return 0, errors.New("同一 Zone、域名和记录类型已存在 DDNS 配置")
	}

	token := strings.TrimSpace(rec.APIToken)
	if rec.ID > 0 {
		if rec.Enabled && rec.ProviderAccountID == 0 && token == "" && hasToken == 0 {
			hasDefault, defErr := s.HasDefaultDDNSToken(ctx)
			if defErr != nil {
				return 0, defErr
			}
			if !hasDefault {
				return 0, errors.New("请先配置全局 Cloudflare API Token 或为此记录单独填写 Token")
			}
		}
		oldNormalized := decodeDDNSAccountIDs(oldAcctIDs, oldAcctID)
		oldBytes, _ := json.Marshal(oldNormalized)
		targetChanged := !strings.EqualFold(oldName, rec.Name) ||
			(rec.ZoneID != "" && !strings.EqualFold(oldZone, rec.ZoneID)) ||
			!strings.EqualFold(oldType, rec.RecordType) ||
			oldAcctID != rec.AccountID ||
			oldProviderAccountID != rec.ProviderAccountID ||
			oldStrategy != rec.Strategy ||
			oldBalance != rec.BalanceThresholdGB ||
			oldExhaust != rec.ExhaustPercent ||
			string(oldBytes) != accountIDsJSON

		var res sql.Result
		if token == "" {
			// Leave api_token untouched in SQL so concurrent token rotations are never overwritten.
			if targetChanged {
				res, err = s.db.ExecContext(ctx, `
					UPDATE ddns_records
					SET name=?, zone_id=?, record_type=?, proxied=?, ttl=?, probe_port=?, account_id=?, account_ids=?, provider_account_id=?, color=?, strategy=?, balance_threshold_gb=?, exhaust_percent=?, active_account_id=0, enabled=?,
					    last_ip='', last_sync_at=0, last_error='', updated_at=unixepoch()
					WHERE id=?
				`, rec.Name, rec.ZoneID, rec.RecordType, boolInt(rec.Proxied), rec.TTL, rec.ProbePort, rec.AccountID, accountIDsJSON, rec.ProviderAccountID, rec.Color, rec.Strategy, rec.BalanceThresholdGB, rec.ExhaustPercent, boolInt(rec.Enabled), rec.ID)
			} else {
				res, err = s.db.ExecContext(ctx, `
					UPDATE ddns_records
					SET name=?, zone_id=?, record_type=?, proxied=?, ttl=?, probe_port=?, account_id=?, account_ids=?, provider_account_id=?, color=?, strategy=?, balance_threshold_gb=?, exhaust_percent=?, enabled=?, updated_at=unixepoch()
					WHERE id=?
				`, rec.Name, rec.ZoneID, rec.RecordType, boolInt(rec.Proxied), rec.TTL, rec.ProbePort, rec.AccountID, accountIDsJSON, rec.ProviderAccountID, rec.Color, rec.Strategy, rec.BalanceThresholdGB, rec.ExhaustPercent, boolInt(rec.Enabled), rec.ID)
			}
		} else {
			encToken, encErr := s.Encrypt(token)
			if encErr != nil {
				return 0, encErr
			}
			if targetChanged {
				res, err = s.db.ExecContext(ctx, `
					UPDATE ddns_records
					SET name=?, zone_id=?, api_token=?, record_type=?, proxied=?, ttl=?, probe_port=?, account_id=?, account_ids=?, provider_account_id=?, color=?, strategy=?, balance_threshold_gb=?, exhaust_percent=?, active_account_id=0, enabled=?,
					    last_ip='', last_sync_at=0, last_error='', updated_at=unixepoch()
					WHERE id=?
				`, rec.Name, rec.ZoneID, encToken, rec.RecordType, boolInt(rec.Proxied), rec.TTL, rec.ProbePort, rec.AccountID, accountIDsJSON, rec.ProviderAccountID, rec.Color, rec.Strategy, rec.BalanceThresholdGB, rec.ExhaustPercent, boolInt(rec.Enabled), rec.ID)
			} else {
				res, err = s.db.ExecContext(ctx, `
					UPDATE ddns_records
					SET name=?, zone_id=?, api_token=?, record_type=?, proxied=?, ttl=?, probe_port=?, account_id=?, account_ids=?, provider_account_id=?, color=?, strategy=?, balance_threshold_gb=?, exhaust_percent=?, enabled=?, updated_at=unixepoch()
					WHERE id=?
				`, rec.Name, rec.ZoneID, encToken, rec.RecordType, boolInt(rec.Proxied), rec.TTL, rec.ProbePort, rec.AccountID, accountIDsJSON, rec.ProviderAccountID, rec.Color, rec.Strategy, rec.BalanceThresholdGB, rec.ExhaustPercent, boolInt(rec.Enabled), rec.ID)
			}
		}
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE constraint failed") {
				return 0, errors.New("同一 Zone、域名和记录类型已存在 DDNS 配置")
			}
			return 0, err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return 0, fmt.Errorf("DDNS 记录 #%d 不存在", rec.ID)
		}
		return rec.ID, nil
	}

	var encToken string
	if token == "" {
		if rec.Enabled && rec.ProviderAccountID == 0 {
			hasDefault, defErr := s.HasDefaultDDNSToken(ctx)
			if defErr != nil {
				return 0, defErr
			}
			if !hasDefault {
				return 0, errors.New("请先配置全局 Cloudflare API Token 或为此记录单独填写 Token")
			}
		}
	} else {
		encToken, err = s.Encrypt(token)
		if err != nil {
			return 0, err
		}
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO ddns_records(name, zone_id, api_token, record_type, proxied, ttl, probe_port, account_id, account_ids, enabled, provider_account_id, color, strategy, balance_threshold_gb, exhaust_percent)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, rec.Name, rec.ZoneID, encToken, rec.RecordType, boolInt(rec.Proxied), rec.TTL, rec.ProbePort, rec.AccountID, accountIDsJSON, boolInt(rec.Enabled), rec.ProviderAccountID, rec.Color, rec.Strategy, rec.BalanceThresholdGB, rec.ExhaustPercent)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return 0, errors.New("同一 Zone、域名和记录类型已存在 DDNS 配置")
		}
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) DeleteDDNSRecord(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM ddns_records WHERE id=?`, id)
	return err
}

func (s *Store) UpdateDDNSStatus(ctx context.Context, id int64, activeAccountID int64, lastIP, lastErr string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE ddns_records SET active_account_id=?, last_ip=?, last_sync_at=unixepoch(), last_error=?, updated_at=unixepoch() WHERE id=?`,
		activeAccountID, lastIP, lastErr, id,
	)
	return err
}

// --- DNS provider accounts (DDNS extension, phase A) ---

func validDDNSColor(color string) bool {
	if len(color) != 7 || color[0] != '#' {
		return false
	}
	for _, r := range color[1:] {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

// UpdateDDNSZone persists a zone id resolved during sync so later syncs and
// the UI can show which zone a record landed in.
func (s *Store) UpdateDDNSZone(ctx context.Context, id int64, zoneID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE ddns_records SET zone_id=?, updated_at=unixepoch() WHERE id=?`, zoneID, id)
	return err
}

func (s *Store) decodeProviderCredentials(enc string) (map[string]string, error) {
	creds := map[string]string{}
	if strings.TrimSpace(enc) == "" {
		return creds, nil
	}
	plain, err := s.Decrypt(enc)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(plain), &creds); err != nil {
		return nil, err
	}
	return creds, nil
}

func providerCredentialsConfigured(creds map[string]string) map[string]bool {
	out := make(map[string]bool, len(creds))
	for k, v := range creds {
		if strings.TrimSpace(v) != "" {
			out[k] = true
		}
	}
	return out
}

func (s *Store) ListProviderAccounts(ctx context.Context, includeSecret bool) ([]ddns.ProviderAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, provider, credentials, created_at, updated_at FROM ddns_provider_accounts ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []ddns.ProviderAccount{}
	for rows.Next() {
		var acct ddns.ProviderAccount
		var enc string
		var createdAt, updatedAt int64
		if err := rows.Scan(&acct.ID, &acct.Name, &acct.Provider, &enc, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		creds, err := s.decodeProviderCredentials(enc)
		if err != nil {
			return nil, err
		}
		acct.CredentialsConfigured = providerCredentialsConfigured(creds)
		if includeSecret {
			acct.Credentials = creds
		}
		if createdAt > 0 {
			acct.CreatedAt = time.Unix(createdAt, 0).UTC()
		}
		if updatedAt > 0 {
			acct.UpdatedAt = time.Unix(updatedAt, 0).UTC()
		}
		list = append(list, acct)
	}
	return list, rows.Err()
}

func (s *Store) GetProviderAccount(ctx context.Context, id int64, includeSecret bool) (*ddns.ProviderAccount, error) {
	accounts, err := s.ListProviderAccounts(ctx, includeSecret)
	if err != nil {
		return nil, err
	}
	for i := range accounts {
		if accounts[i].ID == id {
			return &accounts[i], nil
		}
	}
	return nil, fmt.Errorf("DNS 账号 #%d 不存在", id)
}

// SaveProviderAccount creates or updates a provider account. Credential
// values left blank keep the stored value for that key (per-key merge), so
// the UI never has to round-trip secrets.
func (s *Store) SaveProviderAccount(ctx context.Context, acct ddns.ProviderAccount) (int64, error) {
	acct.Name = strings.TrimSpace(acct.Name)
	acct.Provider = strings.TrimSpace(acct.Provider)
	if acct.Name == "" {
		return 0, errors.New("账号名称不能为空")
	}
	meta, ok := ddns.ProviderMetaByID(acct.Provider)
	if !ok {
		return 0, fmt.Errorf("不支持的 DNS 供应商: %s", acct.Provider)
	}
	merged := map[string]string{}
	if acct.ID > 0 {
		var enc string
		err := s.db.QueryRowContext(ctx, `SELECT credentials FROM ddns_provider_accounts WHERE id=?`, acct.ID).Scan(&enc)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("DNS 账号 #%d 不存在", acct.ID)
		}
		if err != nil {
			return 0, err
		}
		existing, err := s.decodeProviderCredentials(enc)
		if err != nil {
			return 0, err
		}
		merged = existing
	}
	allowed := make(map[string]bool, len(meta.Fields))
	for _, f := range meta.Fields {
		allowed[f.Key] = true
	}
	for key, value := range acct.Credentials {
		if !allowed[key] {
			continue
		}
		if strings.TrimSpace(value) == "" {
			continue // blank = keep stored value
		}
		merged[key] = strings.TrimSpace(value)
	}
	for _, f := range meta.Fields {
		if f.Required && strings.TrimSpace(merged[f.Key]) == "" {
			return 0, fmt.Errorf("%s 还缺少 %s", meta.Name, f.Label)
		}
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return 0, err
	}
	enc, err := s.Encrypt(string(raw))
	if err != nil {
		return 0, err
	}
	if acct.ID > 0 {
		_, err = s.db.ExecContext(ctx, `UPDATE ddns_provider_accounts SET name=?, credentials=?, updated_at=unixepoch() WHERE id=?`, acct.Name, enc, acct.ID)
		if err != nil {
			return 0, err
		}
		return acct.ID, nil
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO ddns_provider_accounts(name, provider, credentials) VALUES(?, ?, ?)`, acct.Name, acct.Provider, enc)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) DeleteProviderAccount(ctx context.Context, id int64) error {
	var refs int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ddns_records WHERE provider_account_id=?`, id).Scan(&refs); err != nil {
		return err
	}
	if refs > 0 {
		return fmt.Errorf("该账号仍被 %d 条 DDNS 记录使用，请先改绑或删除记录", refs)
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM ddns_provider_accounts WHERE id=?`, id)
	return err
}
