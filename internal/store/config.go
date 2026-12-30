package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/provider"
	"github.com/wang4386/CDT-Monitor/internal/security"
)

const minAPIIntervalSeconds = 30

var sensitiveSettings = buildSensitiveSettings()

func buildSensitiveSettings() map[string]bool {
	keys := map[string]bool{
		"backup_webdav_password": true,
		"backup_ftp_password":    true,
	}
	for _, spec := range domain.NotificationChannelSpecs() {
		for _, key := range spec.SensitiveKeys {
			keys[key] = true
		}
	}
	return keys
}

func boolSetting(settings map[string]string, key string, fallback bool) bool {
	value, ok := settings[key]
	if !ok {
		return fallback
	}
	return value == "1" || strings.EqualFold(value, "true")
}

func intSetting(settings map[string]string, key string, fallback int) int {
	value, ok := settings[key]
	if !ok {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func optionalIntSetting(settings map[string]string, key string) *int {
	value := strings.TrimSpace(settings[key])
	if value == "" {
		return nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return nil
	}
	return &parsed
}

func formatOptionalInt(value *int) string {
	if value == nil {
		return ""
	}
	return strconv.Itoa(*value)
}

func (s *Store) getSettings(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	settings := make(map[string]string)
	for rows.Next() {
		var key, value string
		if err = rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		if sensitiveSettings[key] {
			value, err = s.Decrypt(value)
			if err != nil {
				return nil, fmt.Errorf("decrypt setting %s: %w", key, err)
			}
		}
		settings[key] = value
	}
	return settings, rows.Err()
}

func (s *Store) GetConfig(ctx context.Context) (domain.Config, error) {
	settings, err := s.getSettings(ctx)
	if err != nil {
		return domain.Config{}, err
	}
	accounts, err := s.ListAccounts(ctx)
	if err != nil {
		return domain.Config{}, err
	}
	if accounts == nil {
		accounts = []domain.Account{}
	}
	apiInterval := intSetting(settings, "api_interval", 600)
	if apiInterval < minAPIIntervalSeconds {
		apiInterval = minAPIIntervalSeconds
	}
	wxPusherMode := strings.TrimSpace(settings["notify_wxpusher_mode"])
	if wxPusherMode == "" {
		wxPusherMode = domain.WxPusherModeSPT
	}
	barkServerURL := strings.TrimSpace(settings["notify_bark_server_url"])
	if barkServerURL == "" {
		barkServerURL = domain.DefaultBarkServerURL
	}
	barkGroup := strings.TrimSpace(settings["notify_bark_group"])
	if barkGroup == "" {
		barkGroup = domain.DefaultBarkGroup
	}
	config := domain.Config{
		TrafficThreshold:   intSetting(settings, "traffic_threshold", 95),
		EnableScheduleMail: boolSetting(settings, "enable_schedule_email", false),
		ShutdownMode:       valueOr(settings, "shutdown_mode", "KeepCharging"),
		ThresholdAction:    valueOr(settings, "threshold_action", "stop_and_notify"),
		KeepAlive:          boolSetting(settings, "keep_alive", false),
		APIInterval:        apiInterval,
		EnableBilling:      boolSetting(settings, "enable_billing", false),
		Timezone:           valueOr(settings, "timezone", "Asia/Shanghai"),
		EnableDailyReport:  boolSetting(settings, "enable_daily_report", false),
		DailyReportTime:    valueOr(settings, "daily_report_time", "22:00"),
		Accounts:           accounts,
		Backup: domain.BackupConfig{
			WebDAVEnabled:            boolSetting(settings, "backup_webdav_enabled", false),
			WebDAVURL:                valueOr(settings, "backup_webdav_url", ""),
			WebDAVDir:                valueOr(settings, "backup_webdav_dir", "cdt-monitor"),
			WebDAVUsername:           valueOr(settings, "backup_webdav_username", ""),
			WebDAVPassword:           valueOr(settings, "backup_webdav_password", ""),
			WebDAVPasswordConfigured: settings["backup_webdav_password"] != "",
			FTPEnabled:               boolSetting(settings, "backup_ftp_enabled", false),
			FTPHost:                  valueOr(settings, "backup_ftp_host", ""),
			FTPDir:                   valueOr(settings, "backup_ftp_dir", "cdt-monitor"),
			FTPUsername:              valueOr(settings, "backup_ftp_username", ""),
			FTPPassword:              valueOr(settings, "backup_ftp_password", ""),
			FTPPasswordConfigured:    settings["backup_ftp_password"] != "",
			ScheduleEnabled:          boolSetting(settings, "backup_schedule_enabled", false),
			ScheduleTime:             valueOr(settings, "backup_schedule_time", "03:30"),
			Retention:                intSetting(settings, "backup_retention", 7),
		},
		Notifications: domain.NotificationConfig{
			Email: domain.EmailConfig{
				// Keep missing notify_email_enabled defaulting to true to preserve
				// legacy databases that configured SMTP before the toggle existed.
				// Fresh installs via the UI explicitly save "false".
				Enabled:            boolSetting(settings, "notify_email_enabled", true),
				To:                 valueOr(settings, "notify_email", ""),
				Host:               valueOr(settings, "notify_host", ""),
				Port:               intSetting(settings, "notify_port", 465),
				Username:           valueOr(settings, "notify_username", ""),
				Password:           valueOr(settings, "notify_password", ""),
				PasswordConfigured: settings["notify_password"] != "",
				Security:           valueOr(settings, "notify_secure", "ssl"),
			},
			Telegram: domain.TelegramConfig{
				Enabled:         boolSetting(settings, "notify_tg_enabled", false),
				Token:           valueOr(settings, "notify_tg_token", ""),
				TokenConfigured: settings["notify_tg_token"] != "",
				ChatID:          valueOr(settings, "notify_tg_chat_id", ""),
				ProxyType:       valueOr(settings, "notify_tg_proxy_type", "none"),
				ProxyURL:        valueOr(settings, "notify_tg_proxy_url", ""),
				ProxyIP:         valueOr(settings, "notify_tg_proxy_ip", ""),
				ProxyPort:       valueOr(settings, "notify_tg_proxy_port", ""),
				ProxyUser:       valueOr(settings, "notify_tg_proxy_user", ""),
				ProxyPass:       valueOr(settings, "notify_tg_proxy_pass", ""),
				ProxyConfigured: settings["notify_tg_proxy_pass"] != "",
			},
			WxPusher: domain.WxPusherConfig{
				Enabled:            boolSetting(settings, "notify_wxpusher_enabled", false),
				Mode:               wxPusherMode,
				SPT:                settings["notify_wxpusher_spt"],
				SPTConfigured:      settings["notify_wxpusher_spt"] != "",
				AppToken:           settings["notify_wxpusher_app_token"],
				AppTokenConfigured: settings["notify_wxpusher_app_token"] != "",
				UIDs:               settings["notify_wxpusher_uids"],
			},
			Gotify: domain.GotifyConfig{
				Enabled:         boolSetting(settings, "notify_gotify_enabled", false),
				ServerURL:       strings.TrimSpace(settings["notify_gotify_server_url"]),
				Token:           settings["notify_gotify_token"],
				TokenConfigured: settings["notify_gotify_token"] != "",
				Priority:        optionalIntSetting(settings, "notify_gotify_priority"),
			},
			Bark: domain.BarkConfig{
				Enabled:             boolSetting(settings, "notify_bark_enabled", false),
				ServerURL:           barkServerURL,
				DeviceKey:           settings["notify_bark_device_key"],
				DeviceKeyConfigured: settings["notify_bark_device_key"] != "",
				Group:               barkGroup,
				Sound:               strings.TrimSpace(settings["notify_bark_sound"]),
				Level:               strings.TrimSpace(settings["notify_bark_level"]),
			},
			DingTalk: domain.DingTalkConfig{
				Enabled:               boolSetting(settings, "notify_dingtalk_enabled", false),
				AccessToken:           settings["notify_dingtalk_access_token"],
				AccessTokenConfigured: settings["notify_dingtalk_access_token"] != "",
				Secret:                settings["notify_dingtalk_secret"],
				SecretConfigured:      settings["notify_dingtalk_secret"] != "",
			},
			WeCom: domain.WeComConfig{
				Enabled:       boolSetting(settings, "notify_wecom_enabled", false),
				Key:           settings["notify_wecom_key"],
				KeyConfigured: settings["notify_wecom_key"] != "",
			},
			Webhook: domain.WebhookConfig{
				Enabled:          boolSetting(settings, "notify_wh_enabled", false),
				URL:              valueOr(settings, "notify_wh_url", ""),
				Method:           valueOr(settings, "notify_wh_method", "GET"),
				Type:             valueOr(settings, "notify_wh_request_type", "JSON"),
				Headers:          valueOr(settings, "notify_wh_headers", ""),
				Body:             valueOr(settings, "notify_wh_body", ""),
				Provider:         valueOr(settings, "notify_wh_provider", "generic"),
				Secret:           valueOr(settings, "notify_wh_secret", ""),
				SecretConfigured: settings["notify_wh_secret"] != "",
			},
		},
	}
	return config, nil
}

func valueOr(values map[string]string, key, fallback string) string {
	if value, ok := values[key]; ok && value != "" {
		return value
	}
	return fallback
}

func (s *Store) IsInitialized(ctx context.Context) (bool, error) {
	var password string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='admin_password'`).Scan(&password)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && password != "", err
}

func (s *Store) Setup(ctx context.Context, config domain.Config) error {
	initialized, err := s.IsInitialized(ctx)
	if err != nil {
		return err
	}
	if initialized {
		return errors.New("system is already initialized")
	}
	return s.saveConfig(ctx, config, true)
}

func (s *Store) SaveConfig(ctx context.Context, config domain.Config) error {
	return s.saveConfig(ctx, config, false)
}

func (s *Store) saveConfig(ctx context.Context, config domain.Config, setup bool) error {
	if config.TrafficThreshold < 1 || config.TrafficThreshold > 100 {
		return errors.New("traffic threshold must be between 1 and 100")
	}
	if config.ShutdownMode != "KeepCharging" && config.ShutdownMode != "StopCharging" {
		return errors.New("invalid shutdown mode")
	}
	if config.ThresholdAction != "stop_and_notify" && config.ThresholdAction != "notify_only" {
		return errors.New("invalid threshold action")
	}
	if config.APIInterval < minAPIIntervalSeconds || config.APIInterval > 86400 {
		return errors.New("api interval must be between 30 and 86400 seconds")
	}
	if config.Timezone == "" {
		config.Timezone = "Asia/Shanghai"
	}
	for _, spec := range domain.NotificationChannelSpecs() {
		if spec.Validate != nil {
			if err := spec.Validate(config.Notifications); err != nil {
				return err
			}
		}
	}
	if setup && len(config.AdminPassword) < 10 {
		return errors.New("administrator password must be at least 10 characters")
	}

	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if config.AdminPassword != "" {
			hash, err := hashOrKeepPassword(config.AdminPassword)
			if err != nil {
				return err
			}
			if err = putSettingTx(ctx, tx, "admin_password", hash); err != nil {
				return err
			}
		} else if setup {
			return errors.New("administrator password is required")
		}

		values := map[string]string{
			"traffic_threshold":        strconv.Itoa(config.TrafficThreshold),
			"enable_schedule_email":    strconv.FormatBool(config.EnableScheduleMail),
			"shutdown_mode":            config.ShutdownMode,
			"threshold_action":         config.ThresholdAction,
			"keep_alive":               strconv.FormatBool(config.KeepAlive),
			"api_interval":             strconv.Itoa(config.APIInterval),
			"enable_billing":           strconv.FormatBool(config.EnableBilling),
			"timezone":                 config.Timezone,
			"enable_daily_report":      strconv.FormatBool(config.EnableDailyReport),
			"daily_report_time":        config.DailyReportTime,
			"notify_email_enabled":     strconv.FormatBool(config.Notifications.Email.Enabled),
			"notify_email":             config.Notifications.Email.To,
			"notify_host":              config.Notifications.Email.Host,
			"notify_port":              strconv.Itoa(config.Notifications.Email.Port),
			"notify_username":          config.Notifications.Email.Username,
			"notify_secure":            config.Notifications.Email.Security,
			"notify_tg_enabled":        strconv.FormatBool(config.Notifications.Telegram.Enabled),
			"notify_tg_chat_id":        config.Notifications.Telegram.ChatID,
			"notify_tg_proxy_type":     config.Notifications.Telegram.ProxyType,
			"notify_tg_proxy_url":      config.Notifications.Telegram.ProxyURL,
			"notify_tg_proxy_ip":       config.Notifications.Telegram.ProxyIP,
			"notify_tg_proxy_port":     config.Notifications.Telegram.ProxyPort,
			"notify_tg_proxy_user":     config.Notifications.Telegram.ProxyUser,
			"notify_wxpusher_enabled":  strconv.FormatBool(config.Notifications.WxPusher.Enabled),
			"notify_wxpusher_mode":     config.Notifications.WxPusher.EffectiveMode(),
			"notify_wxpusher_uids":     strings.TrimSpace(config.Notifications.WxPusher.UIDs),
			"notify_gotify_enabled":    strconv.FormatBool(config.Notifications.Gotify.Enabled),
			"notify_gotify_server_url": strings.TrimSpace(config.Notifications.Gotify.ServerURL),
			"notify_gotify_priority":   formatOptionalInt(config.Notifications.Gotify.Priority),
			"notify_bark_enabled":      strconv.FormatBool(config.Notifications.Bark.Enabled),
			"notify_bark_server_url":   strings.TrimSpace(config.Notifications.Bark.ServerURL),
			"notify_bark_group":        strings.TrimSpace(config.Notifications.Bark.Group),
			"notify_bark_sound":        strings.TrimSpace(config.Notifications.Bark.Sound),
			"notify_bark_level":        strings.TrimSpace(config.Notifications.Bark.Level),
			"notify_dingtalk_enabled":  strconv.FormatBool(config.Notifications.DingTalk.Enabled),
			"notify_wecom_enabled":     strconv.FormatBool(config.Notifications.WeCom.Enabled),
			"notify_wh_enabled":        strconv.FormatBool(config.Notifications.Webhook.Enabled),
			"notify_wh_url":            config.Notifications.Webhook.URL,
			"notify_wh_method":         config.Notifications.Webhook.Method,
			"notify_wh_request_type":   config.Notifications.Webhook.Type,
			"notify_wh_body":           config.Notifications.Webhook.Body,
			"notify_wh_provider":       config.Notifications.Webhook.Provider,
			"backup_webdav_enabled":    strconv.FormatBool(config.Backup.WebDAVEnabled),
			"backup_webdav_url":        config.Backup.WebDAVURL,
			"backup_webdav_dir":        config.Backup.WebDAVDir,
			"backup_webdav_username":   config.Backup.WebDAVUsername,
			"backup_ftp_enabled":       strconv.FormatBool(config.Backup.FTPEnabled),
			"backup_ftp_host":          config.Backup.FTPHost,
			"backup_ftp_dir":           config.Backup.FTPDir,
			"backup_ftp_username":      config.Backup.FTPUsername,
			"backup_schedule_enabled":  strconv.FormatBool(config.Backup.ScheduleEnabled),
			"backup_schedule_time":     config.Backup.ScheduleTime,
			"backup_retention":         strconv.Itoa(config.Backup.Retention),
		}
		for key, value := range values {
			if err := putSettingTx(ctx, tx, key, value); err != nil {
				return err
			}
		}
		for key, value := range map[string]string{
			"notify_password":              config.Notifications.Email.Password,
			"notify_tg_token":              config.Notifications.Telegram.Token,
			"notify_tg_proxy_pass":         config.Notifications.Telegram.ProxyPass,
			"notify_wh_headers":            config.Notifications.Webhook.Headers,
			"notify_wh_secret":             config.Notifications.Webhook.Secret,
			"notify_wxpusher_spt":          strings.TrimSpace(config.Notifications.WxPusher.SPT),
			"notify_wxpusher_app_token":    strings.TrimSpace(config.Notifications.WxPusher.AppToken),
			"notify_gotify_token":          strings.TrimSpace(config.Notifications.Gotify.Token),
			"notify_bark_device_key":       strings.TrimSpace(config.Notifications.Bark.DeviceKey),
			"notify_dingtalk_access_token": strings.TrimSpace(config.Notifications.DingTalk.AccessToken),
			"notify_dingtalk_secret":       strings.TrimSpace(config.Notifications.DingTalk.Secret),
			"notify_wecom_key":             strings.TrimSpace(config.Notifications.WeCom.Key),
			"backup_webdav_password":       config.Backup.WebDAVPassword,
			"backup_ftp_password":          config.Backup.FTPPassword,
		} {
			if value == "" {
				continue
			}
			encrypted, err := s.Encrypt(value)
			if err != nil {
				return err
			}
			if err = putSettingTx(ctx, tx, key, encrypted); err != nil {
				return err
			}
		}

		if err := saveAccountsTx(ctx, tx, s, config.Accounts); err != nil {
			return err
		}
		return nil
	})
}

func hashOrKeepPassword(password string) (string, error) {
	if len(password) > 14 && strings.HasPrefix(password, "$argon2id$") {
		return password, nil
	}
	return hashPassword(password)
}

// Kept in this file to make password migration explicit at the storage boundary.
func hashPassword(password string) (string, error) {
	return security.HashPassword(password)
}

func putSettingTx(ctx context.Context, tx *sql.Tx, key, value string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func nullBoolInt(value *bool) any {
	if value == nil {
		return nil
	}
	if *value {
		return 1
	}
	return 0
}

type settingQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func queryProviderEnabled(ctx context.Context, q settingQuerier, providerID string) (bool, error) {
	id := provider.NormalizeProvider(providerID)
	if !provider.KnownProvider(id) {
		return false, fmt.Errorf("%w: %s", provider.ErrUnknownProvider, id)
	}
	if id == domain.ProviderAliyunCDT {
		return true, nil
	}
	var value string
	err := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, provider.ExtensionSettingKey(id)).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return value == "1" || strings.EqualFold(value, "true"), nil
}

// IsProviderEnabled 直读 SQLite settings 表判断厂商扩展是否启用；出错向上返回。
func (s *Store) IsProviderEnabled(ctx context.Context, providerID string) (bool, error) {
	return queryProviderEnabled(ctx, s.db, providerID)
}

// HasProviderAccount 判断库内是否存在未删除的指定厂商账号（不解密 Secret）。
func (s *Store) HasProviderAccount(ctx context.Context, providerID string) (bool, error) {
	id := provider.NormalizeProvider(providerID)
	var marker int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM accounts WHERE deleted_at=0 AND (CASE WHEN TRIM(provider)='' THEN 'aliyun_cdt' ELSE TRIM(provider) END)=? LIMIT 1`, id).Scan(&marker)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func providerAKKey(providerID, accessKeyID string) string {
	return provider.NormalizeProvider(providerID) + "\x00" + strings.TrimSpace(accessKeyID)
}

func saveAccountsTx(ctx context.Context, tx *sql.Tx, s *Store, accounts []domain.Account) error {
	activeRows, err := tx.QueryContext(ctx, `SELECT id, provider, access_key_id, region_id, instance_id, public_ip, public_ipv6, ip_updated_at, ipv6_verified, traffic_used, updated_at, access_key_secret, os_name, os_detected, static_ip, auto_quota, bundle_id, traffic_in, traffic_out, last_hourly_at FROM accounts WHERE deleted_at=0`)
	if err != nil {
		return err
	}
	type existing struct {
		id, provider, key, region, instance, publicIP, publicIPv6 string
		ipUpdatedAt                                               int64
		ipv6Verified                                              int
		trafficUsed                                               float64
		updatedAt                                                 int64
		secret                                                    string
		osName, osDetected                                        string
		staticIP                                                  int
		autoQuota, trafficIn, trafficOut                          float64
		bundleID                                                  string
		lastHourlyAt                                              int64
	}
	byID := map[int64]existing{}
	byComposite := map[string]existing{}
	byAKSecret := map[string]string{}
	for activeRows.Next() {
		var id int64
		var row existing
		if err = activeRows.Scan(&id, &row.provider, &row.key, &row.region, &row.instance, &row.publicIP, &row.publicIPv6, &row.ipUpdatedAt, &row.ipv6Verified, &row.trafficUsed, &row.updatedAt, &row.secret, &row.osName, &row.osDetected, &row.staticIP, &row.autoQuota, &row.bundleID, &row.trafficIn, &row.trafficOut, &row.lastHourlyAt); err != nil {
			activeRows.Close()
			return err
		}
		row.id = fmt.Sprint(id)
		byID[id] = row
		byComposite[provider.NormalizeProvider(row.provider)+"|"+row.key+"|"+row.region+"|"+row.instance] = row
		akKey := providerAKKey(row.provider, row.key)
		if row.secret != "" && byAKSecret[akKey] == "" {
			byAKSecret[akKey] = row.secret
		}
	}
	activeRows.Close()

	plainAKSecret := map[string]string{}
	for _, acc := range accounts {
		trimmedSecret := strings.TrimSpace(acc.AccessKeySecret)
		akKey := providerAKKey(acc.Provider, acc.AccessKeyID)
		if trimmedSecret != "" && plainAKSecret[akKey] == "" {
			plainAKSecret[akKey] = trimmedSecret
		}
	}

	enabledByProvider := map[string]bool{}
	kept := make(map[int64]bool)
	for sortOrder, account := range accounts {
		account.Provider = provider.NormalizeProvider(account.Provider)
		if !provider.KnownProvider(account.Provider) {
			return fmt.Errorf("%w: %s", provider.ErrUnknownProvider, account.Provider)
		}
		enabled, cached := enabledByProvider[account.Provider]
		if !cached {
			enabled, err = queryProviderEnabled(ctx, tx, account.Provider)
			if err != nil {
				return err
			}
			enabledByProvider[account.Provider] = enabled
		}
		// 事务内守卫：在 id=0 复合匹配之前拦截未启用厂商的新增与覆盖。
		if !enabled && account.ID == 0 {
			return fmt.Errorf("%w: %s 扩展已停用，不允许新增该厂商实例", provider.ErrDisabled, provider.DisplayName(account.Provider))
		}
		if strings.TrimSpace(account.AccessKeyID) == "" || strings.TrimSpace(account.RegionID) == "" {
			return errors.New("account access_key_id and region_id are required")
		}
		// 实例级配额的厂商（如 AWS 光帆）无法离开实例标识：实例名必填。
		if provider.RequiresInstanceName(account.Provider) && strings.TrimSpace(account.InstanceID) == "" {
			return fmt.Errorf("%s必须填写实例名称", provider.DisplayName(account.Provider))
		}
		// 能力闸门：保存前把厂商不支持的能力字段清归零，避免残余值
		// （例如从阿里云改成光帆后遗留的 schedule_enabled）在下次读取时
		// 又被当成用户意图。
		caps := provider.CapabilitiesForAccount(account)
		if !caps.ScheduledPower {
			account.ScheduleEnabled = false
			account.StartCron, account.StopCron = "", ""
		}
		if !caps.SpotKeepAlive {
			account.KeepAlive = nil
		}
		if !provider.SupportsShutdownMode(account.Provider) {
			account.ShutdownMode = ""
		}
		row, found := byID[account.ID]
		if !found && account.ID == 0 {
			compRow, compFound := byComposite[account.Provider+"|"+account.AccessKeyID+"|"+account.RegionID+"|"+account.InstanceID]
			if compFound {
				compID, _ := strconv.ParseInt(compRow.id, 10, 64)
				if !kept[compID] {
					row = compRow
					found = true
				}
			}
		}
		if !enabled && !found {
			return fmt.Errorf("%w: %s 扩展已停用，不允许新增该厂商实例", provider.ErrDisabled, provider.DisplayName(account.Provider))
		}
		providerChanged := found && provider.NormalizeProvider(row.provider) != account.Provider
		identityChanged := found && (providerChanged || strings.TrimSpace(row.key) != strings.TrimSpace(account.AccessKeyID) || row.region != account.RegionID || row.instance != account.InstanceID)
		if !enabled {
			if providerChanged {
				return fmt.Errorf("%w: %s 扩展已停用，不允许从其他厂商切入", provider.ErrDisabled, provider.DisplayName(account.Provider))
			}
			if identityChanged {
				return fmt.Errorf("%w: %s 扩展已停用，不允许修改实例身份信息", provider.ErrDisabled, provider.DisplayName(account.Provider))
			}
			if strings.TrimSpace(account.AccessKeySecret) != "" {
				return fmt.Errorf("%w: %s 扩展已停用，不允许修改密钥", provider.ErrDisabled, provider.DisplayName(account.Provider))
			}
		}
		if found && providerChanged && strings.TrimSpace(account.AccessKeySecret) == "" {
			return fmt.Errorf("切换云厂商必须重新填写 %s 的 Secret", provider.DisplayName(account.Provider))
		}
		akKey := providerAKKey(account.Provider, account.AccessKeyID)
		secret := strings.TrimSpace(account.AccessKeySecret)
		if secret == "" {
			if plain, ok := plainAKSecret[akKey]; ok && plain != "" {
				secret = plain
			} else if found && row.secret != "" {
				secret, err = s.Decrypt(row.secret)
				if err != nil {
					return err
				}
			} else if enc, ok := byAKSecret[akKey]; ok && enc != "" {
				secret, err = s.Decrypt(enc)
				if err != nil {
					return err
				}
			}
		}
		if secret == "" {
			return fmt.Errorf("account %s is missing access key secret", account.AccessKeyID)
		}
		encryptedSecret, err := s.Encrypt(secret)
		if err != nil {
			return err
		}
		siteType := account.SiteType
		if siteType != "international" {
			siteType = "china"
		}
		dailyReportTime := account.DailyReportTime
		if dailyReportTime == "" {
			dailyReportTime = "00:00"
		}
		if found {
			id, _ := strconv.ParseInt(row.id, 10, 64)
			publicIP, publicIPv6, ipUpdatedAt, ipv6Verified := row.publicIP, row.publicIPv6, row.ipUpdatedAt, row.ipv6Verified
			osName, osDetected := row.osName, row.osDetected
			staticIP, autoQuota, bundleID, trafficIn, trafficOut, lastHourlyAt := row.staticIP, row.autoQuota, row.bundleID, row.trafficIn, row.trafficOut, row.lastHourlyAt
			if identityChanged {
				publicIP, publicIPv6, ipUpdatedAt, ipv6Verified = "", "", 0, 0
				osName, osDetected = "", ""
				staticIP, autoQuota, bundleID = 0, 0, ""
			}
			trafficUsed, updatedAt := row.trafficUsed, row.updatedAt
			scopeChanged := provider.TrafficScopeSignature(provider.NormalizeProvider(row.provider), row.key, row.region, row.instance) != provider.TrafficScopeSignature(account.Provider, account.AccessKeyID, account.RegionID, account.InstanceID)
			if scopeChanged {
				trafficUsed, updatedAt = 0, 0
				trafficIn, trafficOut = 0, 0
				lastHourlyAt = 0
			}
			_, err = tx.ExecContext(ctx, `UPDATE accounts SET provider=?, access_key_id=?, access_key_secret=?, region_id=?, instance_id=?, public_ip=?, public_ipv6=?, ip_updated_at=?, ipv6_verified=?, traffic_used=?, updated_at=?, max_traffic=?, schedule_enabled=?, schedule_mode=?, start_time=?, stop_time=?, remark=?, site_type=?, keep_alive=?, shutdown_mode=?, daily_report=?, daily_report_time=?, start_cron=?, stop_cron=?, os_name=?, os_detected=?, static_ip=?, auto_quota=?, bundle_id=?, traffic_in=?, traffic_out=?, last_hourly_at=?, sort_order=?, deleted_at=0 WHERE id=?`,
				account.Provider, account.AccessKeyID, encryptedSecret, account.RegionID, account.InstanceID, publicIP, publicIPv6, ipUpdatedAt, ipv6Verified, trafficUsed, updatedAt, account.MaxTraffic, boolInt(account.ScheduleEnabled), scheduleMode(account), account.StartTime, account.StopTime, account.Remark, siteType, nullBoolInt(account.KeepAlive), account.ShutdownMode, nullBoolInt(account.DailyReport), dailyReportTime, account.StartCron, account.StopCron, osName, osDetected, staticIP, autoQuota, bundleID, trafficIn, trafficOut, lastHourlyAt, sortOrder, id)
			if err != nil {
				return err
			}
			if scopeChanged {
				for _, table := range []string{"traffic_hourly", "traffic_daily", "daily_traffic_snapshots"} {
					if _, err = tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE account_id=?`, table), id); err != nil {
						return err
					}
				}
			}
			// A different provider, AK, region or instance under the same row id is a
			// different machine: saved terminal credentials and host trust
			// must not carry over to it (Plan 05 §11-4).
			if identityChanged {
				if err = purgeTerminalDataTx(ctx, tx, id); err != nil {
					return err
				}
			}
			kept[id] = true
		} else {
			ipUpdatedAt := int64(0)
			if !account.PublicIPUpdatedAt.IsZero() {
				ipUpdatedAt = account.PublicIPUpdatedAt.Unix()
			}
			result, err := tx.ExecContext(ctx, `INSERT INTO accounts(provider,access_key_id,access_key_secret,region_id,instance_id,public_ip,public_ipv6,ip_updated_at,max_traffic,schedule_enabled,schedule_mode,start_time,stop_time,remark,site_type,instance_status,keep_alive,shutdown_mode,daily_report,daily_report_time,start_cron,stop_cron,os_name,os_detected,static_ip,auto_quota,bundle_id,traffic_in,traffic_out,sort_order) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				account.Provider, account.AccessKeyID, encryptedSecret, account.RegionID, account.InstanceID, account.PublicIP, account.PublicIPv6, ipUpdatedAt, account.MaxTraffic, boolInt(account.ScheduleEnabled), scheduleMode(account), account.StartTime, account.StopTime, account.Remark, siteType, domain.StatusUnknown, nullBoolInt(account.KeepAlive), account.ShutdownMode, nullBoolInt(account.DailyReport), dailyReportTime, account.StartCron, account.StopCron, account.OSName, account.OSDetected, boolInt(account.StaticIP), account.AutoQuota, account.BundleID, account.TrafficIn, account.TrafficOut, sortOrder)
			if err != nil {
				return err
			}
			id, err := result.LastInsertId()
			if err != nil {
				return err
			}
			kept[id] = true
		}
	}
	if len(accounts) == 0 {
		if _, err = tx.ExecContext(ctx, `DELETE FROM terminal_profiles`); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM terminal_host_trust`); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE accounts SET deleted_at=unixepoch() WHERE deleted_at=0`)
		return err
	}
	for id := range byID {
		if !kept[id] {
			if _, err = tx.ExecContext(ctx, `UPDATE accounts SET deleted_at=unixepoch() WHERE id=?`, id); err != nil {
				return err
			}
			if err = purgeTerminalDataTx(ctx, tx, id); err != nil {
				return err
			}
		}
	}
	return nil
}

func scheduleMode(account domain.Account) string {
	if account.ScheduleMode == "advanced" || account.ScheduleMode == "simple" {
		return account.ScheduleMode
	}
	if account.StartCron != "" || account.StopCron != "" {
		return "advanced"
	}
	return "simple"
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (s *Store) ListAccounts(ctx context.Context) ([]domain.Account, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,provider,access_key_id,access_key_secret,region_id,instance_id,public_ip,public_ipv6,ip_updated_at,max_traffic,schedule_enabled,schedule_mode,start_time,stop_time,traffic_used,instance_status,updated_at,last_keep_alive_at,remark,site_type,keep_alive,shutdown_mode,daily_report,daily_report_time,start_cron,stop_cron,os_name,os_detected,static_ip,auto_quota,bundle_id,traffic_in,traffic_out FROM accounts WHERE deleted_at=0 ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var accounts []domain.Account
	for rows.Next() {
		var a domain.Account
		var secret string
		var schedule, updated, lastKeepAlive, ipUpdatedAt int64
		var keepAliveCol, dailyReportCol sql.NullInt64
		var shutdownModeCol, dailyReportTimeCol sql.NullString
		var staticIP int
		if err = rows.Scan(&a.ID, &a.Provider, &a.AccessKeyID, &secret, &a.RegionID, &a.InstanceID, &a.PublicIP, &a.PublicIPv6, &ipUpdatedAt, &a.MaxTraffic, &schedule, &a.ScheduleMode, &a.StartTime, &a.StopTime, &a.TrafficUsed, &a.InstanceStatus, &updated, &lastKeepAlive, &a.Remark, &a.SiteType, &keepAliveCol, &shutdownModeCol, &dailyReportCol, &dailyReportTimeCol, &a.StartCron, &a.StopCron, &a.OSName, &a.OSDetected, &staticIP, &a.AutoQuota, &a.BundleID, &a.TrafficIn, &a.TrafficOut); err != nil {
			return nil, err
		}
		a.Provider = provider.NormalizeProvider(a.Provider)
		a.StaticIP = staticIP == 1
		secret, err = s.Decrypt(secret)
		if err != nil {
			return nil, err
		}
		a.SecretConfigured = secret != ""
		a.ScheduleEnabled = schedule == 1
		if a.ScheduleMode == "" {
			a.ScheduleMode = "simple"
			if a.StartCron != "" || a.StopCron != "" {
				a.ScheduleMode = "advanced"
			}
		}
		if updated > 0 {
			a.UpdatedAt = time.Unix(updated, 0).UTC()
		}
		if ipUpdatedAt > 0 {
			a.PublicIPUpdatedAt = time.Unix(ipUpdatedAt, 0).UTC()
		}
		if lastKeepAlive > 0 {
			a.LastKeepAliveAt = time.Unix(lastKeepAlive, 0).UTC()
		}
		if keepAliveCol.Valid {
			v := keepAliveCol.Int64 == 1
			a.KeepAlive = &v
		}
		a.ShutdownMode = shutdownModeCol.String
		if dailyReportCol.Valid {
			v := dailyReportCol.Int64 == 1
			a.DailyReport = &v
		}
		if dailyReportTimeCol.Valid && dailyReportTimeCol.String != "" {
			a.DailyReportTime = dailyReportTimeCol.String
		} else {
			a.DailyReportTime = "00:00"
		}
		accounts = append(accounts, a)
	}
	return accounts, rows.Err()
}

func (s *Store) UpdateAccountSettings(ctx context.Context, id int64, keepAlive *bool, shutdownMode string, scheduleEnabled bool, startTime, stopTime string, dailyReport *bool, dailyReportTime string) error {
	return s.UpdateAccountSettingsWithCron(ctx, id, keepAlive, shutdownMode, scheduleEnabled, startTime, stopTime, dailyReport, dailyReportTime, "", "", false)
}

func (s *Store) UpdateAccountSettingsWithCron(ctx context.Context, id int64, keepAlive *bool, shutdownMode string, scheduleEnabled bool, startTime, stopTime string, dailyReport *bool, dailyReportTime, startCron, stopCron string, replaceCron bool) error {
	mode := scheduleMode(domain.Account{StartCron: startCron, StopCron: stopCron})
	return s.UpdateAccountSettingsWithScheduleMode(ctx, id, keepAlive, shutdownMode, scheduleEnabled, mode, startTime, stopTime, dailyReport, dailyReportTime, startCron, stopCron, replaceCron)
}

func (s *Store) UpdateAccountSettingsWithScheduleMode(ctx context.Context, id int64, keepAlive *bool, shutdownMode string, scheduleEnabled bool, mode, startTime, stopTime string, dailyReport *bool, dailyReportTime, startCron, stopCron string, replaceCron bool) error {
	if dailyReportTime == "" {
		dailyReportTime = "00:00"
	}
	query := `UPDATE accounts SET keep_alive=?, shutdown_mode=?, schedule_enabled=?, schedule_mode=?, start_time=?, stop_time=?, daily_report=?, daily_report_time=?`
	args := []any{nullBoolInt(keepAlive), shutdownMode, boolInt(scheduleEnabled), mode, startTime, stopTime, nullBoolInt(dailyReport), dailyReportTime}
	if replaceCron {
		query += `, start_cron=?, stop_cron=?`
		args = append(args, startCron, stopCron)
	}
	query += ` WHERE id=? AND deleted_at=0`
	args = append(args, id)
	_, err := s.db.ExecContext(ctx, query, args...)
	return err
}

func (s *Store) GetAccount(ctx context.Context, id int64) (domain.Account, error) {
	accounts, err := s.ListAccounts(ctx)
	if err != nil {
		return domain.Account{}, err
	}
	for _, account := range accounts {
		if account.ID == id {
			return account, nil
		}
	}
	return domain.Account{}, sql.ErrNoRows
}

func (s *Store) AccountSecret(ctx context.Context, id int64) (string, error) {
	var encrypted string
	err := s.db.QueryRowContext(ctx, `SELECT access_key_secret FROM accounts WHERE id=? AND deleted_at=0`, id).Scan(&encrypted)
	if err != nil {
		return "", err
	}
	return s.Decrypt(encrypted)
}

func (s *Store) updateRuntime(ctx context.Context, id int64, traffic float64, status string, updatedAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE accounts SET traffic_used=?,instance_status=?,updated_at=? WHERE id=? AND deleted_at=0`, traffic, status, updatedAt.Unix(), id)
	return err
}

func (s *Store) UpdateRuntime(ctx context.Context, id int64, traffic float64, status string, updatedAt time.Time) error {
	return s.updateRuntime(ctx, id, traffic, status, updatedAt)
}

func (s *Store) UpdateRuntimeWithIP(ctx context.Context, id int64, traffic float64, status, publicIP string, ipUpdatedAt, updatedAt time.Time) error {
	return s.UpdateRuntimeWithIPs(ctx, id, traffic, status, publicIP, "", ipUpdatedAt, updatedAt)
}

func (s *Store) UpdateRuntimeWithIPs(ctx context.Context, id int64, traffic float64, status, publicIP, publicIPv6 string, ipUpdatedAt, updatedAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE accounts SET traffic_used=?,instance_status=?,updated_at=?,public_ip=?,public_ipv6=?,ip_updated_at=? WHERE id=? AND deleted_at=0`, traffic, status, updatedAt.Unix(), publicIP, publicIPv6, ipUpdatedAt.Unix(), id)
	return err
}

func (s *Store) UpdateRuntimeForAccount(ctx context.Context, id int64, accessKeyID, regionID, instanceID string, traffic float64, status string, updatedAt time.Time, resetIPv6 ...bool) (bool, error) {
	query := `UPDATE accounts SET traffic_used=?,instance_status=?,updated_at=? WHERE id=? AND deleted_at=0 AND access_key_id=? AND region_id=? AND instance_id=?`
	if len(resetIPv6) > 0 && resetIPv6[0] {
		query = `UPDATE accounts SET traffic_used=?,instance_status=?,updated_at=?,ipv6_verified=0 WHERE id=? AND deleted_at=0 AND access_key_id=? AND region_id=? AND instance_id=?`
	}
	res, err := s.db.ExecContext(ctx, query, traffic, status, updatedAt.Unix(), id, accessKeyID, regionID, instanceID)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return err == nil && affected > 0, err
}

func (s *Store) UpdateRuntimeWithIPsForAccount(ctx context.Context, id int64, accessKeyID, regionID, instanceID string, traffic float64, status, publicIP, publicIPv6 string, ipv6Verified bool, ipUpdatedAt, updatedAt time.Time, osName string) (bool, error) {
	verifiedVal := 0
	if ipv6Verified {
		verifiedVal = 1
	}
	// An empty osName keeps the stored value: one API response without an
	// OSName must not blank the card icon (Plan 07).
	res, err := s.db.ExecContext(ctx, `UPDATE accounts SET traffic_used=?,instance_status=?,updated_at=?,public_ip=?,public_ipv6=?,ipv6_verified=?,ip_updated_at=?,os_name=CASE WHEN ?='' THEN os_name ELSE ? END WHERE id=? AND deleted_at=0 AND access_key_id=? AND region_id=? AND instance_id=?`, traffic, status, updatedAt.Unix(), publicIP, publicIPv6, verifiedVal, ipUpdatedAt.Unix(), osName, osName, id, accessKeyID, regionID, instanceID)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return err == nil && affected > 0, err
}

// SetAccountOSDetected records the distro ID probed from a live terminal
// session (Plan 07). The update only lands when the value actually
// changed, so repeat probes cost no write.
func (s *Store) SetAccountOSDetected(ctx context.Context, id int64, osID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE accounts SET os_detected=? WHERE id=? AND deleted_at=0 AND os_detected<>?`, osID, id, osID)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return err == nil && affected > 0, err
}

func (s *Store) UpdateTrafficForAccount(ctx context.Context, id int64, accessKeyID, regionID, instanceID string, traffic float64, updatedAt time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE accounts SET traffic_used=?,updated_at=? WHERE id=? AND deleted_at=0 AND access_key_id=? AND region_id=? AND instance_id=?`, traffic, updatedAt.Unix(), id, accessKeyID, regionID, instanceID)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return err == nil && affected > 0, err
}

// UpdatePublicIP 仅在账号身份未变时更新公网 IPv4（换 IP 后写回）。
// 不动 public_ipv6 / traffic / status，避免覆盖并发监控写入的新值。
func (s *Store) UpdatePublicIP(ctx context.Context, id int64, providerID, accessKeyID, regionID, instanceID, publicIP string, ipUpdatedAt time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE accounts SET public_ip=?, ip_updated_at=? WHERE id=? AND deleted_at=0 AND (CASE WHEN TRIM(provider)='' THEN 'aliyun_cdt' ELSE TRIM(provider) END)=? AND access_key_id=? AND region_id=? AND instance_id=?`,
		publicIP, ipUpdatedAt.Unix(), id, provider.NormalizeProvider(providerID), accessKeyID, regionID, instanceID)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return err == nil && affected > 0, err
}

func (s *Store) UpdateKeepAliveAt(ctx context.Context, id int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE accounts SET last_keep_alive_at=? WHERE id=?`, at.Unix(), id)
	return err
}
