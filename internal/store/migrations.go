package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/wang4386/CDT-Monitor/internal/security"
)

const schema = `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER PRIMARY KEY,
    applied_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS accounts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    provider TEXT NOT NULL DEFAULT 'aliyun_cdt',
    access_key_id TEXT NOT NULL DEFAULT '',
    access_key_secret TEXT NOT NULL DEFAULT '',
    region_id TEXT NOT NULL DEFAULT '',
    instance_id TEXT NOT NULL DEFAULT '',
	    public_ip TEXT NOT NULL DEFAULT '',
    public_ipv6 TEXT NOT NULL DEFAULT '',
	    ip_updated_at INTEGER NOT NULL DEFAULT 0,
    max_traffic REAL NOT NULL DEFAULT 0,
    schedule_enabled INTEGER NOT NULL DEFAULT 0,
    start_time TEXT NOT NULL DEFAULT '',
    stop_time TEXT NOT NULL DEFAULT '',
    traffic_used REAL NOT NULL DEFAULT 0,
    instance_status TEXT NOT NULL DEFAULT 'Unknown',
    updated_at INTEGER NOT NULL DEFAULT 0,
    last_keep_alive_at INTEGER NOT NULL DEFAULT 0,
    remark TEXT NOT NULL DEFAULT '',
    site_type TEXT NOT NULL DEFAULT 'china',
    deleted_at INTEGER NOT NULL DEFAULT 0,
	    daily_report_time TEXT NOT NULL DEFAULT '00:00',
	    start_cron TEXT NOT NULL DEFAULT '',
	    stop_cron TEXT NOT NULL DEFAULT '',
    static_ip INTEGER NOT NULL DEFAULT 0,
    auto_quota REAL NOT NULL DEFAULT 0,
    bundle_id TEXT NOT NULL DEFAULT '',
    traffic_in REAL NOT NULL DEFAULT 0,
    traffic_out REAL NOT NULL DEFAULT 0,
    last_hourly_at INTEGER NOT NULL DEFAULT 0,
    sort_order INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    type TEXT NOT NULL,
    message TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_logs_type_created ON logs(type, created_at DESC);
CREATE TABLE IF NOT EXISTS login_attempts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    ip TEXT NOT NULL,
    attempt_time INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_login_attempts_ip_time ON login_attempts(ip, attempt_time DESC);
CREATE TABLE IF NOT EXISTS traffic_hourly (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL,
    traffic REAL NOT NULL,
    recorded_at INTEGER NOT NULL,
    UNIQUE(account_id, recorded_at)
);
CREATE TABLE IF NOT EXISTS traffic_daily (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL,
    traffic REAL NOT NULL,
    recorded_at INTEGER NOT NULL,
    UNIQUE(account_id, recorded_at)
);
CREATE TABLE IF NOT EXISTS billing_cache (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL,
    cache_type TEXT NOT NULL,
    billing_cycle TEXT NOT NULL DEFAULT '',
    data TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE(account_id, cache_type, billing_cycle)
);
CREATE TABLE IF NOT EXISTS sessions (
    token_hash TEXT PRIMARY KEY,
    ip TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions(expires_at);
CREATE TABLE IF NOT EXISTS api_keys (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    scopes TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    last_used_at INTEGER,
    expires_at INTEGER,
    revoked_at INTEGER
);
CREATE TABLE IF NOT EXISTS passkeys (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    credential_id BLOB NOT NULL UNIQUE,
    credential_json TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    last_used_at INTEGER
);
CREATE TABLE IF NOT EXISTS jobs (
    id TEXT PRIMARY KEY,
    type TEXT NOT NULL,
    account_id INTEGER NOT NULL DEFAULT 0,
    payload TEXT NOT NULL DEFAULT '{}',
    unique_key TEXT UNIQUE,
    status TEXT NOT NULL DEFAULT 'queued',
    result TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 3,
    available_at INTEGER NOT NULL,
    locked_at INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_jobs_claim ON jobs(status, available_at, created_at);
CREATE TABLE IF NOT EXISTS action_events (
    event_key TEXT PRIMARY KEY,
    account_id INTEGER NOT NULL,
    type TEXT NOT NULL,
    status TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS scheduler_leases (
    name TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    expires_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS notification_outbox (
    id TEXT PRIMARY KEY,
    event_id TEXT NOT NULL,
    channel TEXT NOT NULL,
    payload TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'queued',
    attempts INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 5,
    available_at INTEGER NOT NULL,
    last_error TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE(event_id, channel)
);
CREATE INDEX IF NOT EXISTS idx_outbox_claim ON notification_outbox(status, available_at, created_at);
CREATE TABLE IF NOT EXISTS daily_traffic_snapshots (
    account_id INTEGER NOT NULL,
    date_str TEXT NOT NULL,
    start_traffic REAL NOT NULL DEFAULT -1,
    stop_traffic REAL NOT NULL DEFAULT -1,
    start_time TEXT NOT NULL DEFAULT '',
    stop_time TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY(account_id, date_str)
);
CREATE TABLE IF NOT EXISTS ddns_records (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL DEFAULT '',
    zone_id TEXT NOT NULL DEFAULT '',
    api_token TEXT NOT NULL DEFAULT '',
    record_type TEXT NOT NULL DEFAULT 'A',
    proxied INTEGER NOT NULL DEFAULT 0,
    ttl INTEGER NOT NULL DEFAULT 60,
    probe_port INTEGER NOT NULL DEFAULT 0,
    account_id INTEGER NOT NULL DEFAULT 0,
    account_ids TEXT NOT NULL DEFAULT '',
    active_account_id INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    last_ip TEXT NOT NULL DEFAULT '',
    last_sync_at INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_ddns_records_target ON ddns_records(LOWER(zone_id), LOWER(name), UPPER(record_type));
CREATE TABLE IF NOT EXISTS ddns_provider_accounts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL DEFAULT '',
    provider TEXT NOT NULL DEFAULT '',
    credentials TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE TABLE IF NOT EXISTS terminal_profiles (
    account_id INTEGER PRIMARY KEY,
    host TEXT NOT NULL DEFAULT '',
    port INTEGER NOT NULL DEFAULT 22,
    username TEXT NOT NULL DEFAULT '',
    auth_type TEXT NOT NULL DEFAULT 'password',
    secret TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS terminal_host_trust (
    account_id INTEGER NOT NULL,
    host TEXT NOT NULL DEFAULT '',
    port INTEGER NOT NULL DEFAULT 22,
    fingerprint TEXT NOT NULL DEFAULT '',
    host_key TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, host, port)
);
CREATE TABLE IF NOT EXISTS terminal_audit (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    session_hash TEXT NOT NULL DEFAULT '',
    host TEXT NOT NULL DEFAULT '',
    port INTEGER NOT NULL DEFAULT 0,
    username TEXT NOT NULL DEFAULT '',
    client_ip TEXT NOT NULL DEFAULT '',
    started_at INTEGER NOT NULL DEFAULT 0,
    ended_at INTEGER NOT NULL DEFAULT 0,
    end_reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_terminal_audit_started ON terminal_audit(started_at DESC);
`

func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("apply base schema: %w", err)
	}
	for _, col := range []struct{ name, definition string }{
		{"remark", "TEXT NOT NULL DEFAULT ''"},
		{"site_type", "TEXT NOT NULL DEFAULT 'china'"},
		{"deleted_at", "INTEGER NOT NULL DEFAULT 0"},
		{"public_ip", "TEXT NOT NULL DEFAULT ''"},
		{"public_ipv6", "TEXT NOT NULL DEFAULT ''"},
		{"os_name", "TEXT NOT NULL DEFAULT ''"},
		{"os_detected", "TEXT NOT NULL DEFAULT ''"},
		{"ip_updated_at", "INTEGER NOT NULL DEFAULT 0"},
		{"ipv6_verified", "INTEGER NOT NULL DEFAULT 0"},
		{"keep_alive", "INTEGER"},
		{"shutdown_mode", "TEXT NOT NULL DEFAULT ''"},
		{"daily_report", "INTEGER"},
		{"daily_report_time", "TEXT NOT NULL DEFAULT '00:00'"},
		{"start_cron", "TEXT NOT NULL DEFAULT ''"},
		{"stop_cron", "TEXT NOT NULL DEFAULT ''"},
		{"schedule_mode", "TEXT NOT NULL DEFAULT ''"},
		{"provider", "TEXT NOT NULL DEFAULT 'aliyun_cdt'"},
		{"static_ip", "INTEGER NOT NULL DEFAULT 0"},
		{"auto_quota", "REAL NOT NULL DEFAULT 0"},
		{"bundle_id", "TEXT NOT NULL DEFAULT ''"},
		{"traffic_in", "REAL NOT NULL DEFAULT 0"},
		{"traffic_out", "REAL NOT NULL DEFAULT 0"},
		// 上次成功回填近 24 小时小时桶的时刻（UTC 秒）。
		// 0 表示从未回填 —— 下一轮必须拉小时桶，避免图表长期空着。
		{"last_hourly_at", "INTEGER NOT NULL DEFAULT 0"},
		// 设置页拖拽排序的位置（保存配置时按数组下标写入）。
		// 存量行默认 0，读取时以 id 兜底，保持升级前的顺序。
		{"sort_order", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := s.ensureColumn(ctx, "accounts", col.name, col.definition); err != nil {
			return err
		}
	}
	for _, col := range []struct{ name, definition string }{
		{"account_ids", "TEXT NOT NULL DEFAULT ''"},
		{"active_account_id", "INTEGER NOT NULL DEFAULT 0"},
		{"provider_account_id", "INTEGER NOT NULL DEFAULT 0"},
		{"color", "TEXT NOT NULL DEFAULT ''"},
		{"strategy", "TEXT NOT NULL DEFAULT 'priority'"},
		{"balance_threshold_gb", "REAL NOT NULL DEFAULT 10"},
		{"exhaust_percent", "REAL NOT NULL DEFAULT 95"},
	} {
		if err := s.ensureColumn(ctx, "ddns_records", col.name, col.definition); err != nil {
			return err
		}
	}
	// The uniqueness target gains provider_account_id so the same FQDN can be
	// hosted on two different provider accounts (e.g. during a migration).
	if _, err := s.db.ExecContext(ctx, `DROP INDEX IF EXISTS idx_ddns_records_target`); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_ddns_records_target ON ddns_records(LOWER(zone_id), LOWER(name), UPPER(record_type), provider_account_id)`); err != nil {
		return err
	}
	if err := s.migrateLegacyStats(ctx); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(1, unixepoch())`)
	return err
}

func (s *Store) migrateLegacyStats(ctx context.Context) error {
	for _, table := range []string{"traffic_hourly", "traffic_daily"} {
		columns, err := s.tableColumns(ctx, table)
		if err != nil {
			return err
		}
		if columns["account_id"] || !columns["access_key_id"] {
			continue
		}
		legacyTable := table + "_legacy_v1"
		if err = s.WithTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE `+table+` RENAME TO `+legacyTable); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `CREATE TABLE `+table+` (id INTEGER PRIMARY KEY AUTOINCREMENT, account_id INTEGER NOT NULL, traffic REAL NOT NULL, recorded_at INTEGER NOT NULL, UNIQUE(account_id, recorded_at))`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO `+table+`(account_id,traffic,recorded_at) SELECT a.id,t.traffic,t.recorded_at FROM `+legacyTable+` t JOIN accounts a ON a.access_key_id=t.access_key_id WHERE a.deleted_at=0`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DROP TABLE `+legacyTable); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_`+table+`_unique ON `+table+`(account_id,recorded_at)`)
			return err
		}); err != nil {
			return fmt.Errorf("migrate legacy %s: %w", table, err)
		}
	}
	return nil
}

func (s *Store) tableColumns(ctx context.Context, table string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, pk int
		var name, dataType string
		var defaultValue sql.NullString
		if err = rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &pk); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

func (s *Store) ensureColumn(ctx context.Context, table, column, definition string) error {
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, dataType string
		var notNull, pk int
		var defaultValue sql.NullString
		if err = rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	_, err = s.db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, definition))
	return err
}

func (s *Store) migratePlaintextSecrets(ctx context.Context) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		for _, key := range []string{"notify_password", "notify_tg_token", "notify_tg_proxy_pass", "notify_wh_headers"} {
			var value string
			err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&value)
			if err == sql.ErrNoRows || value == "" || security.IsEncrypted(value) {
				continue
			}
			if err != nil {
				return err
			}
			encrypted, err := s.Encrypt(value)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE settings SET value=? WHERE key=?`, encrypted, key); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, access_key_secret FROM accounts WHERE access_key_secret != ''`)
		if err != nil {
			return err
		}
		type item struct {
			id     int64
			secret string
		}
		var items []item
		for rows.Next() {
			var it item
			if err = rows.Scan(&it.id, &it.secret); err != nil {
				rows.Close()
				return err
			}
			items = append(items, it)
		}
		rows.Close()
		for _, it := range items {
			if security.IsEncrypted(it.secret) {
				continue
			}
			encrypted, err := s.Encrypt(it.secret)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE accounts SET access_key_secret=? WHERE id=?`, encrypted, it.id); err != nil {
				return err
			}
		}
		return nil
	})
}
