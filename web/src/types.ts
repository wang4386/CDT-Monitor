export type ProviderCapabilities = {
  traffic_monitor: boolean
  quota_scope: 'account' | 'instance'
  balance_query: boolean
  instance_power: boolean
  scheduled_power: boolean
  spot_keep_alive: boolean
  threshold_stop: boolean
  dns_linkage: boolean
  usage_split_in_out: boolean
  ip_rotate: boolean
  period_label: string
  quota_unit: string
}

export type ProviderRegion = { value: string; label: string }

export type ProviderMeta = {
  id: string
  name: string
  enabled?: boolean
  capabilities: ProviderCapabilities
  credentials: { key: string; label: string; secret: boolean; placeholder?: string }[]
  regions: ProviderRegion[]
  instance_label: string
  instance_placeholder: string
  site_type_enabled: boolean
  shutdown_mode_enabled: boolean
  quota_mode: 'manual' | 'auto'
}

export type Account = {
  id: number
  provider?: string
  access_key_id: string
  access_key_secret?: string
  secret_configured: boolean
  region_id: string
  instance_id: string
  static_ip?: boolean
  auto_quota?: number
  traffic_in?: number
  traffic_out?: number
  public_ip?: string
  public_ipv6?: string
  max_traffic: number
  schedule_enabled: boolean
  schedule_mode?: 'simple' | 'advanced'
  start_time: string
  stop_time: string
  remark: string
  site_type: 'china' | 'international'
  keep_alive?: boolean | null
  shutdown_mode?: '' | 'KeepCharging' | 'StopCharging'
  daily_report?: boolean | null
  daily_report_time?: string
  start_cron?: string
  stop_cron?: string
}

export type BackupConfig = {
  webdav_enabled: boolean
  webdav_url: string
  webdav_dir: string
  webdav_username: string
  webdav_password?: string
  webdav_password_configured: boolean
  ftp_enabled: boolean
  ftp_host: string
  ftp_dir: string
  ftp_username: string
  ftp_password?: string
  ftp_password_configured: boolean
  schedule_enabled: boolean
  schedule_time: string
  retention: number
}

export type Config = {
  admin_password?: string
  traffic_threshold: number
  enable_schedule_notification: boolean
  shutdown_mode: 'KeepCharging' | 'StopCharging'
  threshold_action: 'stop_and_notify' | 'notify_only'
  keep_alive: boolean
  api_interval: number
  enable_billing: boolean
  timezone: string
  enable_daily_report: boolean
  daily_report_time: string
  notifications: {
    email: { enabled: boolean; to: string; host: string; port: number; username: string; password?: string; password_configured: boolean; security: string }
    wxpusher: { enabled: boolean; mode: 'spt' | 'app'; spt?: string; spt_configured: boolean; app_token?: string; app_token_configured: boolean; uids: string }
    gotify: { enabled: boolean; server_url: string; token?: string; token_configured: boolean; priority?: number }
    bark: { enabled: boolean; server_url: string; device_key?: string; device_key_configured: boolean; group: string; sound: string; level: string }
    dingtalk: { enabled: boolean; access_token?: string; access_token_configured: boolean; secret?: string; secret_configured: boolean }
    wecom: { enabled: boolean; key?: string; key_configured: boolean }
    telegram: { enabled: boolean; token?: string; token_configured: boolean; chat_id: string; proxy_type: string; proxy_url: string; proxy_ip: string; proxy_port: string; proxy_user: string; proxy_pass?: string; proxy_password_configured: boolean }
    webhook: { enabled: boolean; url: string; method: string; request_type: string; headers?: string; body: string; provider?: string; secret?: string; secret_configured?: boolean }
  }
  backup: BackupConfig
  accounts: Account[]
}

export type AccountSummary = {
  id: number
  provider?: string
  capabilities?: ProviderCapabilities
  account: string
  traffic_scope?: string
  remark: string
  region: string
  region_name: string
  flow_total: number
  flow_used: number
  traffic_in?: number
  traffic_out?: number
  static_ip?: boolean
  monitored_pool?: string
  percentage: number
  threshold: number
  over_threshold: boolean
  instance_status: string
  public_ip?: string
  public_ipv6?: string
  os_name?: string
  os_detected?: string
  ip_updated_at?: string
  last_updated: string
  stale: boolean
  extension_disabled?: boolean
  monthly_cost?: number
  balance?: number
  currency?: string
  billing_error?: string
  keep_alive?: boolean | null
  shutdown_mode?: string
  schedule_enabled?: boolean
  schedule_mode?: 'simple' | 'advanced'
  start_time?: string
  stop_time?: string
  daily_report?: boolean | null
  daily_report_time?: string
}

export type StatusResponse = { accounts: AccountSummary[]; system_last_run: string; total_flow_used?: number; total_flow_total?: number }
export type Job = { id: string; status: 'queued' | 'running' | 'completed' | 'failed'; result?: string; error?: string }
export type History = { hourly: { at: string; traffic: number }[]; daily: { at: string; traffic: number }[] }
export type LogEntry = { id: number; type: string; message: string; created_at: string }
export type APIKeyRecord = { id: number; name: string; scopes: string[]; created_at: string; last_used_at?: string; expires_at?: string; revoked_at?: string }
export type PasskeyRecord = { id: number; name: string; created_at: string; last_used_at?: string }
export type SystemInfo = { version: string; commit: string; built_at: string; repository: string; release_url: string; latest_version?: string; check_error?: string }

export const emptyAccount = (): Account => ({
  id: 0,
  provider: 'aliyun_cdt',
  access_key_id: '',
  access_key_secret: '',
  secret_configured: false,
  region_id: 'cn-hongkong',
  instance_id: '',
  max_traffic: 200,
  schedule_enabled: false,
  schedule_mode: 'simple',
  start_time: '08:00',
  stop_time: '23:30',
  remark: '',
  site_type: 'china',
  keep_alive: undefined,
  shutdown_mode: '',
  daily_report: undefined,
  daily_report_time: "00:00",
})

export const defaultConfig = (): Config => ({
  traffic_threshold: 95,
  enable_schedule_notification: false,
  shutdown_mode: 'KeepCharging',
  threshold_action: 'stop_and_notify',
  keep_alive: false,
  api_interval: 600,
  enable_billing: false,
  timezone: 'Asia/Shanghai',
  enable_daily_report: false,
  daily_report_time: '22:00',
  notifications: {
    email: { enabled: false, to: '', host: '', port: 465, username: '', password: '', password_configured: false, security: 'ssl' },
    wxpusher: { enabled: false, mode: 'spt', spt: '', spt_configured: false, app_token: '', app_token_configured: false, uids: '' },
    gotify: { enabled: false, server_url: '', token: '', token_configured: false, priority: undefined },
    bark: { enabled: false, server_url: '', device_key: '', device_key_configured: false, group: 'CDT Monitor', sound: '', level: '' },
    dingtalk: { enabled: false, access_token: '', access_token_configured: false, secret: '', secret_configured: false },
    wecom: { enabled: false, key: '', key_configured: false },
    telegram: { enabled: false, token: '', token_configured: false, chat_id: '', proxy_type: 'none', proxy_url: '', proxy_ip: '', proxy_port: '', proxy_user: '', proxy_pass: '', proxy_password_configured: false },
    webhook: { enabled: false, url: '', method: 'GET', request_type: 'JSON', headers: '', body: '', provider: 'generic', secret: '', secret_configured: false },
  },
  backup: { webdav_enabled: false, webdav_url: '', webdav_dir: 'cdt-monitor', webdav_username: '', webdav_password: '', webdav_password_configured: false, ftp_enabled: false, ftp_host: '', ftp_dir: 'cdt-monitor', ftp_username: '', ftp_password: '', ftp_password_configured: false, schedule_enabled: false, schedule_time: '03:30', retention: 7 },
  accounts: [],
})

export type StorageInfo = {
  data_dir: string
  database_bytes: number
  wal_bytes: number
  master_key_present: boolean
  total_bytes: number
  pending_import: boolean
}

export type RemoteBackupFile = {
  name: string
  size: number
  modified: string
}
