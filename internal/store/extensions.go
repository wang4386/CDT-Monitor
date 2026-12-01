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
		SELECT id, name, zone_id, api_token, record_type, proxied, ttl, probe_port, account_id, account_ids, active_account_id, enabled, last_ip, last_sync_at, last_error
		FROM ddns_records ORDER BY id ASC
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
		if err := rows.Scan(&r.ID, &r.Name, &r.ZoneID, &encToken, &r.RecordType, &proxied, &r.TTL, &r.ProbePort, &r.AccountID, &accountIDsRaw, &r.ActiveAccountID, &enabled, &r.LastIP, &syncAt, &r.LastError); err != nil {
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
	if rec.Name == "" || rec.ZoneID == "" {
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

	for _, acctID := range rec.AccountIDs {
		var exists int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id=? AND deleted_at=0`, acctID).Scan(&exists); err != nil {
			return 0, err
		}
		if exists == 0 {
			return 0, fmt.Errorf("实例 #%d 不存在", acctID)
		}
	}
	accountIDsBytes, err := json.Marshal(rec.AccountIDs)
	if err != nil {
		return 0, err
	}
	accountIDsJSON := string(accountIDsBytes)

	var dup int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM ddns_records WHERE LOWER(zone_id)=LOWER(?) AND LOWER(name)=LOWER(?) AND UPPER(record_type)=UPPER(?) AND id != ?`,
		rec.ZoneID, rec.Name, rec.RecordType, rec.ID,
	).Scan(&dup); err != nil {
		return 0, err
	}
	if dup > 0 {
		return 0, errors.New("同一 Zone、域名和记录类型已存在 DDNS 配置")
	}

	token := strings.TrimSpace(rec.APIToken)
	if rec.ID > 0 {
		var oldName, oldZone, oldType, oldAcctIDs string
		var oldAcctID int64
		var hasToken int
		err := s.db.QueryRowContext(ctx,
			`SELECT name, zone_id, record_type, account_id, account_ids, api_token != '' FROM ddns_records WHERE id=?`,
			rec.ID,
		).Scan(&oldName, &oldZone, &oldType, &oldAcctID, &oldAcctIDs, &hasToken)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("DDNS 记录 #%d 不存在", rec.ID)
		}
		if err != nil {
			return 0, err
		}
		if rec.Enabled && token == "" && hasToken == 0 {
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
			!strings.EqualFold(oldZone, rec.ZoneID) ||
			!strings.EqualFold(oldType, rec.RecordType) ||
			oldAcctID != rec.AccountID ||
			string(oldBytes) != accountIDsJSON

		var res sql.Result
		if token == "" {
			// Leave api_token untouched in SQL so concurrent token rotations are never overwritten.
			if targetChanged {
				res, err = s.db.ExecContext(ctx, `
					UPDATE ddns_records
					SET name=?, zone_id=?, record_type=?, proxied=?, ttl=?, probe_port=?, account_id=?, account_ids=?, active_account_id=0, enabled=?,
					    last_ip='', last_sync_at=0, last_error='', updated_at=unixepoch()
					WHERE id=?
				`, rec.Name, rec.ZoneID, rec.RecordType, boolInt(rec.Proxied), rec.TTL, rec.ProbePort, rec.AccountID, accountIDsJSON, boolInt(rec.Enabled), rec.ID)
			} else {
				res, err = s.db.ExecContext(ctx, `
					UPDATE ddns_records
					SET name=?, zone_id=?, record_type=?, proxied=?, ttl=?, probe_port=?, account_id=?, account_ids=?, enabled=?, updated_at=unixepoch()
					WHERE id=?
				`, rec.Name, rec.ZoneID, rec.RecordType, boolInt(rec.Proxied), rec.TTL, rec.ProbePort, rec.AccountID, accountIDsJSON, boolInt(rec.Enabled), rec.ID)
			}
		} else {
			encToken, encErr := s.Encrypt(token)
			if encErr != nil {
				return 0, encErr
			}
			if targetChanged {
				res, err = s.db.ExecContext(ctx, `
					UPDATE ddns_records
					SET name=?, zone_id=?, api_token=?, record_type=?, proxied=?, ttl=?, probe_port=?, account_id=?, account_ids=?, active_account_id=0, enabled=?,
					    last_ip='', last_sync_at=0, last_error='', updated_at=unixepoch()
					WHERE id=?
				`, rec.Name, rec.ZoneID, encToken, rec.RecordType, boolInt(rec.Proxied), rec.TTL, rec.ProbePort, rec.AccountID, accountIDsJSON, boolInt(rec.Enabled), rec.ID)
			} else {
				res, err = s.db.ExecContext(ctx, `
					UPDATE ddns_records
					SET name=?, zone_id=?, api_token=?, record_type=?, proxied=?, ttl=?, probe_port=?, account_id=?, account_ids=?, enabled=?, updated_at=unixepoch()
					WHERE id=?
				`, rec.Name, rec.ZoneID, encToken, rec.RecordType, boolInt(rec.Proxied), rec.TTL, rec.ProbePort, rec.AccountID, accountIDsJSON, boolInt(rec.Enabled), rec.ID)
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
		if rec.Enabled {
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
		INSERT INTO ddns_records(name, zone_id, api_token, record_type, proxied, ttl, probe_port, account_id, account_ids, enabled)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, rec.Name, rec.ZoneID, encToken, rec.RecordType, boolInt(rec.Proxied), rec.TTL, rec.ProbePort, rec.AccountID, accountIDsJSON, boolInt(rec.Enabled))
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
