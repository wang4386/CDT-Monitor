/// <reference types="vite/client" />
import { Children, cloneElement, isValidElement, lazy, Suspense, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { CSSProperties, ReactElement, RefObject } from 'react'
import { createPortal } from 'react-dom'
import {
	  Activity, AlertTriangle, Archive, ArrowLeft, ArrowRight, Bell, Blocks, CalendarClock, CalendarDays, Check, ChevronDown, ChevronRight, CircleDollarSign,
	  Clock3, Cloud, Copy, Database, ExternalLink, Eye, EyeOff, FileClock, FileText, Fingerprint, Gauge,
	  Globe2, GripVertical, Heart, History as HistoryIcon, Info, KeyRound, LoaderCircle, LockKeyhole, LogOut, MapPin, Waypoints,
  Mail, Menu, MessageSquare, BellRing, Bot, Building2, Play, Plus, Power, Radio, RefreshCw, Save, Search, Send, Server, Settings, ShieldCheck, SquareTerminal,
  Trash2, UserCog, Webhook, X, Zap,
} from 'lucide-react'
import { APIError, api, fetchLatestReleaseFromGitHub, waitForJob } from './api'
import TimePicker from './TimePicker'
import { ThemeMenu } from './Appearance'
import { BackupSettings } from './BackupSettings'
import { ExtensionsSettings, type ExtensionStatus } from './ExtensionsSettings'
import { TerminalSettings } from './TerminalSettings'
import { decodeCreationOptions, decodeRequestOptions, passkeyAvailable, serializeCredential } from './passkey'
import { Field, Segmented, SelectField, ThresholdSlider, ToggleRow, type SelectOption } from './controls'
import { OSIconGlyph, resolveOSIcon } from './osIcons'
import { AnimatedNumber } from './motion/AnimatedNumber'
import { Presence } from './motion/Presence'
import { useSpotlight } from './motion/useSpotlight'
import { usePrefersReducedMotion } from './motion/usePrefersReducedMotion'
import {
  APIKeyRecord, Account, AccountSummary, Config, History, Job, LogEntry, PasskeyRecord,
  ProviderMeta, StatusResponse, SystemInfo, defaultConfig, emptyAccount,
} from './types'
import {
  LIGHTSAIL_PROVIDER_ID, anyAccountSupports, capabilitiesOf, defaultProviders,
  isLightsailEnabled, isProviderDisabled, providerMetaOf, providerOptions, regionOptions,
} from './providers'
import {
  type LegacyMigrationChannelId,
  type NotificationChannelId,
  detectLegacyWebhookMigration,
  getNotificationChannelMeta,
  getNotificationChannelStatus,
  getNotificationSummary,
  getVisibleNotificationGroups,
  normalizeNotifications,
  parseLegacyWebhookForChannel,
} from './notificationChannels'
import './notifications.css'
import donateQr from './assets/donate-qr.jpg'

type Phase = 'loading' | 'setup' | 'login' | 'dashboard' | 'fatal'
type Toast = { id: number; tone: 'success' | 'error' | 'info'; message: string; leaving?: boolean }
type PasskeyCeremony = { session_id: string; public_key: { publicKey: Record<string, unknown> } }

const HistoryChart = lazy(() => import('./HistoryChart'))
const DDNSExtension = lazy(() => import('./DDNSExtension'))
const TerminalModal = lazy(() => import('./TerminalModal'))

const refreshIntervals: SelectOption[] = [
  { value: '60', label: '1 分钟' }, { value: '300', label: '5 分钟' }, { value: '600', label: '10 分钟' },
  { value: '1800', label: '30 分钟' }, { value: '3600', label: '1 小时' },
]
const minCustomAPIInterval = 30

export default function App() {
  const [phase, setPhase] = useState<Phase>('loading')
  const [status, setStatus] = useState<StatusResponse>({ accounts: [], system_last_run: '' })
  const [config, setConfig] = useState<Config | null>(null)
  const [providers, setProviders] = useState<ProviderMeta[]>(defaultProviders)
  const [extensionsRev, setExtensionsRev] = useState(0)
  const [fatal, setFatal] = useState('')
  const [toasts, setToasts] = useState<Toast[]>([])
  const [settingsOpen, setSettingsOpen] = useState(false)
  const [settingsTab, setSettingsTab] = useState<string>('general')
  const [adminOpen, setAdminOpen] = useState(false)
  const [historyAccount, setHistoryAccount] = useState<AccountSummary | null>(null)

  const notify = useCallback((message: string, tone: Toast['tone'] = 'info') => {
    const id = Date.now() + Math.random()
    setToasts((current) => [...current, { id, message, tone }])
    window.setTimeout(() => setToasts((current) => current.map((item) => item.id === id ? { ...item, leaving: true } : item)), 4000)
  }, [])
  const dismissToast = useCallback((id: number) => {
    setToasts((current) => current.filter((item) => item.id !== id))
  }, [])

  const loadDashboard = useCallback(async () => {
    const [nextStatus, nextConfig, nextProviders] = await Promise.all([
      api<StatusResponse>('/api/v1/status'),
      api<Config>('/api/v1/config'),
      api<{ providers: ProviderMeta[] }>('/api/v1/providers', { cache: 'no-store' }).catch(() => ({ providers: defaultProviders })),
    ])
    setStatus(nextStatus)
    setConfig(nextConfig)
    if (Array.isArray(nextProviders?.providers) && nextProviders.providers.length > 0) setProviders(nextProviders.providers)
    setPhase('dashboard')
  }, [])

  const refreshProviders = useCallback(async () => {
    try {
      const next = await api<{ providers: ProviderMeta[] }>('/api/v1/providers', { cache: 'no-store' })
      if (Array.isArray(next?.providers) && next.providers.length > 0) setProviders(next.providers)
    } catch (error) {
      if (error instanceof APIError && error.status === 401) setPhase('login')
    }
  }, [])

  const refreshStatus = useCallback(async (fresh = false) => {
    try {
      setStatus(await api<StatusResponse>('/api/v1/status', fresh ? { cache: 'no-store' } : {}))
    } catch (error) {
      if (error instanceof APIError && error.status === 401) setPhase('login')
    }
  }, [])

  const handleExtensionsChanged = useCallback(async () => {
    setExtensionsRev((value) => value + 1)
    await Promise.all([refreshProviders(), refreshStatus(true)])
  }, [refreshProviders, refreshStatus])

  useEffect(() => {
    void (async () => {
      try {
        const init = await api<{ initialized: boolean }>('/api/v1/system/init-status')
        if (!init.initialized) {
          setPhase('setup')
          return
        }
        try {
          await loadDashboard()
        } catch (error) {
          if (error instanceof APIError && error.status === 401) setPhase('login')
          else throw error
        }
      } catch (error) {
        setFatal(error instanceof Error ? error.message : '服务初始化失败')
        setPhase('fatal')
      }
    })()
  }, [loadDashboard])

  useEffect(() => {
    if (phase !== 'dashboard') return
    const timer = window.setInterval(() => void refreshStatus(), 30_000)
    return () => window.clearInterval(timer)
  }, [phase, refreshStatus])

  if (phase === 'loading') return <LoadingScreen />
  if (phase === 'fatal') return <FatalScreen message={fatal} />
  if (phase === 'setup') return <SetupWizard onComplete={loadDashboard} notify={notify} />
  if (phase === 'login') return <Login onComplete={loadDashboard} />

  return (
    <>
      <Dashboard
        status={status}
        config={config!}
        providers={providers}
        extensionsRev={extensionsRev}
        onRefresh={refreshStatus}
        onSettings={(tab) => { setSettingsTab(tab ?? 'general'); setSettingsOpen(true) }}
        onAdmin={() => setAdminOpen(true)}
        onHistory={setHistoryAccount}
        onConfigChange={setConfig}
        notify={notify}
        onLogout={() => setPhase('login')}
      />
      <Presence show={settingsOpen && Boolean(config)}>
        {config && settingsOpen && (
        <SettingsPanel
          initial={config}
          initialTab={settingsTab}
          providers={providers}
          onClose={() => setSettingsOpen(false)}
          onSaved={(next) => { setConfig(next); setSettingsOpen(false); void refreshStatus(true) }}
          onExtensionsChanged={handleExtensionsChanged}
          notify={notify}
        />
        )}
      </Presence>
      <Presence show={adminOpen}>
        {adminOpen && <AdminSettingsPanel onClose={() => setAdminOpen(false)} notify={notify} />}
      </Presence>
      <Presence show={Boolean(historyAccount)}>
        {historyAccount && <HistoryModal account={historyAccount} onClose={() => setHistoryAccount(null)} />}
      </Presence>
      <ToastStack items={toasts} onDismiss={dismissToast} />
    </>
  )
}

function LoadingScreen() {
  return (
    <main className="center-stage">
      <div className="brand-lockup brand-lockup--center"><BrandMark /><div><b>CDT MONITOR</b><span>CONTROL PLANE</span></div></div>
      <LoaderCircle className="spin loading-glyph" aria-label="加载中" />
    </main>
  )
}

function FatalScreen({ message }: { message: string }) {
  return (
    <main className="center-stage">
      <section className="glass-card auth-card" role="alert">
        <div className="large-icon large-icon--danger"><AlertTriangle /></div>
        <p className="eyebrow">SERVICE ERROR</p>
        <h1>控制台暂时不可用</h1>
        <p className="muted">{message}</p>
        <button className="button button--primary" onClick={() => location.reload()}><RefreshCw size={18} />重新连接</button>
      </section>
    </main>
  )
}

function SetupWizard({ onComplete, notify }: { onComplete: () => Promise<void>; notify: (message: string, tone?: Toast['tone']) => void }) {
  const [step, setStep] = useState(0)
  const [config, setConfig] = useState<Config>(() => ({ ...defaultConfig(), accounts: [emptyAccount()] }))
  const [providers, setProviders] = useState<ProviderMeta[]>(defaultProviders)
  const [extensionsRev, setExtensionsRev] = useState(0)
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [visible, setVisible] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const strength = Math.min(4, [password.length >= 10, /[A-Z]/.test(password), /[0-9]/.test(password), /[^A-Za-z0-9]/.test(password)].filter(Boolean).length)
  const setupIntervalPreset = refreshIntervals.map((option) => option.value).includes(String(config.api_interval))

  useEffect(() => {
    let cancelled = false
    void api<{ providers: ProviderMeta[] }>('/api/v1/providers')
      .then((res) => { if (!cancelled && Array.isArray(res?.providers) && res.providers.length > 0) setProviders(res.providers) })
      .catch(() => {})
    return () => { cancelled = true }
  }, [])

  const next = () => {
    setError('')
    if (step === 0 && (password.length < 10 || password !== confirm)) {
      setError(password.length < 10 ? '管理员密码至少需要 10 个字符' : '两次输入的密码不一致')
      return
    }
    setStep((value) => Math.min(2, value + 1))
  }
  const finish = async () => {
    setBusy(true); setError('')
    try {
      const cleaned = structuredClone(config)
      cleaned.admin_password = password
      cleaned.accounts = cleaned.accounts.filter((account) => account.access_key_id.trim())
      await api('/api/v1/setup', { method: 'POST', body: JSON.stringify(cleaned) })
      notify('系统初始化完成', 'success')
      await onComplete()
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : '初始化失败')
    } finally { setBusy(false) }
  }

  return (
    <main className="setup-shell">
      <header className="setup-header"><div className="brand-lockup"><BrandMark /><div><b>CDT MONITOR</b><span>SECURE SETUP</span></div></div><div className="setup-header-actions"><StepDots current={step} /><ThemeMenu /></div></header>
      <section className="glass-card setup-card">
        <div className="setup-copy">
          <p className="eyebrow">STEP {step + 1} OF 3</p>
          <h1>{['创建安全边界', '设定自动化策略', '连接云端实例'][step]}</h1>
          <p className="muted">{['凭据将使用本机主密钥加密保存。', '默认策略可在控制台中随时调整。', 'AccessKey 仅在服务端解密使用。'][step]}</p>
        </div>

        {step === 0 && (
          <div className="form-stack">
            <PasswordField label="管理员密码" value={password} visible={visible} onVisible={() => setVisible(!visible)} onChange={setPassword} autoComplete="new-password" />
            <div className="strength" aria-label={`密码强度 ${strength}/4`}>{[0, 1, 2, 3].map((index) => <i key={index} className={index < strength ? 'active' : ''} />)}</div>
            <PasswordField label="确认密码" value={confirm} visible={visible} onVisible={() => setVisible(!visible)} onChange={setConfirm} autoComplete="new-password" />
            <div className="security-note"><ShieldCheck size={20} /><span>Argon2id 哈希 · AES-GCM 凭据加密 · SameSite Session</span></div>
          </div>
        )}
        {step === 1 && (
          <div className="form-grid">
            <Field label="流量告警阈值"><ThresholdSlider min={1} max={100} value={config.traffic_threshold} onChange={(value) => setConfig({ ...config, traffic_threshold: value })} /></Field>
            <SelectField label="状态刷新频率" value={setupIntervalPreset ? `${config.api_interval}` : 'custom'} options={[...refreshIntervals.slice(0, 4), { value: 'custom', label: '自定义' }]} onChange={(value) => setConfig({ ...config, api_interval: value === 'custom' ? minCustomAPIInterval : Number(value) })} />
            {!setupIntervalPreset && <Field label="自定义间隔"><input type="number" min={minCustomAPIInterval} max={86400} value={config.api_interval} onChange={(event) => setConfig({ ...config, api_interval: Math.max(minCustomAPIInterval, Math.min(86400, Number(event.target.value) || minCustomAPIInterval)) })} /><span className="suffix">秒</span></Field>}
            <div className="field field--wide"><label>停机模式</label><Segmented value={config.shutdown_mode} options={[['KeepCharging', '普通停机'], ['StopCharging', '节省停机']]} onChange={(value) => setConfig({ ...config, shutdown_mode: value as Config['shutdown_mode'] })} /></div>
            <ToggleRow title="抢占式实例保活" icon={<Activity />} checked={config.keep_alive} onChange={(checked) => setConfig({ ...config, keep_alive: checked })} />
            <ToggleRow title="账单与余额显示" icon={<CircleDollarSign />} checked={config.enable_billing} onChange={(checked) => setConfig({ ...config, enable_billing: checked })} />
          </div>
        )}
        {step === 2 && (
          <AccountFields account={config.accounts[0]} providers={providers} onChange={(account) => setConfig({ ...config, accounts: [account] })} compact />
        )}

        {error && <div className="inline-error"><AlertTriangle size={16} />{error}</div>}
        <footer className="setup-actions">
          <button className="button button--secondary" onClick={() => setStep((value) => Math.max(0, value - 1))} disabled={step === 0 || busy}><ArrowLeft size={18} />返回</button>
          {step < 2 ? <button className="button button--primary" onClick={next}>继续<ArrowRight size={18} /></button> : <button className="button button--primary" onClick={() => void finish()} disabled={busy}>{busy ? <LoaderCircle className="spin" size={18} /> : <Check size={18} />}完成安装</button>}
        </footer>
      </section>
    </main>
  )
}

function Login({ onComplete }: { onComplete: () => Promise<void> }) {
  const [password, setPassword] = useState('')
  const [visible, setVisible] = useState(false)
  const [busy, setBusy] = useState(false)
  const [passkeyBusy, setPasskeyBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (event: React.FormEvent) => {
    event.preventDefault(); setBusy(true); setError('')
    try {
      await api('/api/v1/auth/login', { method: 'POST', body: JSON.stringify({ password }) })
      await onComplete()
    } catch (cause) { setError(cause instanceof Error ? cause.message : '登录失败') }
    finally { setBusy(false) }
  }
  const loginWithPasskey = async () => {
    setPasskeyBusy(true); setError('')
    try {
      const begin = await api<PasskeyCeremony>('/api/v1/auth/passkeys/begin', { method: 'POST', body: '{}' })
      const credential = await navigator.credentials.get({ publicKey: decodeRequestOptions(begin.public_key.publicKey) })
      if (!(credential instanceof PublicKeyCredential)) throw new Error('未选择 Passkey')
      await api(`/api/v1/auth/passkeys/complete?session_id=${encodeURIComponent(begin.session_id)}`, { method: 'POST', body: JSON.stringify(serializeCredential(credential)) })
      await onComplete()
    } catch (cause) { setError(cause instanceof Error ? cause.message : 'Passkey 登录失败') }
    finally { setPasskeyBusy(false) }
  }
  return (
    <main className="login-shell">
      <div className="auth-appearance"><ThemeMenu /></div>
      <div className="login-card-stack">
        <div className="login-brand"><div className="brand-lockup"><BrandMark /><div><b>CDT MONITOR</b><span>CONTROL PLANE</span></div></div><p>阿里云 CDT 流量与实例自动化控制台</p></div>
        <form className="glass-card auth-card" onSubmit={submit}>
          <div className="large-icon"><LockKeyhole /></div>
          <p className="eyebrow">ADMIN ACCESS</p><h1>欢迎回来</h1><p className="muted">使用管理员凭据进入控制台</p>
          <PasswordField label="管理员密码" value={password} visible={visible} onVisible={() => setVisible(!visible)} onChange={setPassword} autoComplete="current-password" />
          {error && <div className="inline-error"><AlertTriangle size={16} />{error}</div>}
          <button className="button button--primary button--full" disabled={busy || !password}>{busy ? <LoaderCircle className="spin" size={18} /> : <ArrowRight size={18} />}安全登录</button>
          {passkeyAvailable() && <button type="button" className="button button--secondary button--full" disabled={passkeyBusy} onClick={() => void loginWithPasskey()}>{passkeyBusy ? <LoaderCircle className="spin" size={18} /> : <Fingerprint size={18} />}使用 Passkey 登录</button>}
        </form>
      </div>
    </main>
  )
}

function sumUniqueTrafficUsed(accounts: AccountSummary[]): number {
  const byScope = new Map<string, { used: number; ts: number }>()
  for (const account of accounts) {
    if (account.extension_disabled) continue
    const scope = account.traffic_scope?.trim() || `account:${account.id}`
    const flowUsed = Number.isFinite(account.flow_used) ? account.flow_used : 0
    const parsedTs = account.last_updated ? Date.parse(account.last_updated) : 0
    const ts = Number.isFinite(parsedTs) && parsedTs > 0 ? parsedTs : 0
    const prev = byScope.get(scope)
    if (!prev || (ts > 0 && (prev.ts === 0 || ts > prev.ts)) || (ts === prev.ts && flowUsed > prev.used)) {
      byScope.set(scope, { used: flowUsed, ts })
    }
  }
  let sum = 0
  for (const entry of byScope.values()) sum += entry.used
  return Math.round(sum * 100) / 100
}

type DashboardSort = 'default' | 'traffic' | 'online'
const DASHBOARD_SORT_KEY = 'cdt-dashboard-sort'
const DASHBOARD_SORT_OPTIONS: readonly (readonly [DashboardSort, string])[] = [
  ['default', '默认'],
  ['traffic', '流量'],
  ['online', '在线'],
]
const DASHBOARD_SORT_LABELS: Record<DashboardSort, string> = {
  default: '默认顺序',
  traffic: '流量使用率',
  online: '在线优先',
}

function loadDashboardSort(): DashboardSort {
  try {
    const raw = window.localStorage.getItem(DASHBOARD_SORT_KEY)
    if (raw === 'traffic' || raw === 'online' || raw === 'default') return raw
  } catch { /* ignore storage errors */ }
  return 'default'
}

function saveDashboardSort(mode: DashboardSort) {
  try {
    window.localStorage.setItem(DASHBOARD_SORT_KEY, mode)
  } catch { /* ignore storage errors */ }
}

function getTrafficSortInfo(account: AccountSummary): { hasRatio: boolean; ratio: number; used: number } {
  const total = Number.isFinite(account.flow_total) ? account.flow_total : 0
  const used = Number.isFinite(account.flow_used) ? account.flow_used : 0
  if (total <= 0) return { hasRatio: false, ratio: -1, used }
  if (!account.last_updated && used === 0 && (!Number.isFinite(account.percentage) || account.percentage === 0)) {
    return { hasRatio: false, ratio: -1, used }
  }
  const ratio = Number.isFinite(account.flow_used)
    ? (used / total) * 100
    : (Number.isFinite(account.percentage) ? account.percentage : -1)
  if (ratio < 0) return { hasRatio: false, ratio: -1, used }
  return { hasRatio: true, ratio, used }
}

function sortDashboardAccounts(accounts: AccountSummary[], mode: DashboardSort): AccountSummary[] {
  if (mode === 'default' || accounts.length <= 1) return accounts
  const indexed = accounts.map((account, index) => ({ account, index }))
  if (mode === 'traffic') {
    indexed.sort((a, b) => {
      const ta = getTrafficSortInfo(a.account)
      const tb = getTrafficSortInfo(b.account)
      if (ta.hasRatio !== tb.hasRatio) return ta.hasRatio ? -1 : 1
      if (ta.hasRatio && tb.hasRatio) {
        if (Math.abs(ta.ratio - tb.ratio) > 1e-6) return tb.ratio - ta.ratio
        if (Math.abs(ta.used - tb.used) > 1e-6) return tb.used - ta.used
      }
      return a.index - b.index
    })
  } else {
    indexed.sort((a, b) => {
      const oa = !a.account.extension_disabled && a.account.instance_status === 'Running' ? 1 : 0
      const ob = !b.account.extension_disabled && b.account.instance_status === 'Running' ? 1 : 0
      if (oa !== ob) return ob - oa
      return a.index - b.index
    })
  }
  return indexed.map((entry) => entry.account)
}

function Dashboard({ status, config, providers, extensionsRev = 0, onRefresh, onSettings, onAdmin, onHistory, onConfigChange, notify, onLogout }: {
  status: StatusResponse; config: Config; providers: ProviderMeta[]; extensionsRev?: number; onRefresh: (fresh?: boolean) => Promise<void>; onSettings: (tab?: string) => void; onAdmin: () => void; onHistory: (account: AccountSummary) => void; onConfigChange?: (config: Config) => void; notify: (message: string, tone?: Toast['tone']) => void; onLogout: () => void
}) {
  const [configuringAccount, setConfiguringAccount] = useState<Account | null>(null)
  const [ddnsMembership, setDDNSMembership] = useState<Record<string, { record_id: number; name: string; color: string }>>({})
  const [terminalEnabled, setTerminalEnabled] = useState(false)
  const [terminalAccount, setTerminalAccount] = useState<AccountSummary | null>(null)
  const [sortMode, setSortMode] = useState<DashboardSort>(() => loadDashboardSort())
  const [sortAnnouncement, setSortAnnouncement] = useState('')
  const gridRef = useRef<HTMLElement>(null)
  const pendingGridFlipRef = useRef<Map<number, { left: number; top: number }> | null>(null)
  const prefersReducedMotion = usePrefersReducedMotion()
  const sortedAccounts = useMemo(() => sortDashboardAccounts(status.accounts, sortMode), [status.accounts, sortMode])

  const handleSortChange = (next: string) => {
    const mode: DashboardSort = next === 'traffic' || next === 'online' ? next : 'default'
    if (mode === sortMode) return
    const grid = gridRef.current
    if (grid && !prefersReducedMotion) {
      const rects = new Map<number, { left: number; top: number }>()
      Array.from(grid.children).forEach((child, index) => {
        const acc = sortedAccounts[index]
        if (!acc) return
        const rect = (child as HTMLElement).getBoundingClientRect()
        rects.set(acc.id, { left: rect.left, top: rect.top })
      })
      pendingGridFlipRef.current = rects
    } else {
      pendingGridFlipRef.current = null
    }
    saveDashboardSort(mode)
    setSortMode(mode)
    setSortAnnouncement(`已按${DASHBOARD_SORT_LABELS[mode]}排序，共 ${status.accounts.length} 个实例`)
  }

  useLayoutEffect(() => {
    const prevRects = pendingGridFlipRef.current
    if (!prevRects) return
    pendingGridFlipRef.current = null
    const grid = gridRef.current
    if (!grid || prefersReducedMotion) return
    Array.from(grid.children).forEach((child, index) => {
      const acc = sortedAccounts[index]
      if (!acc) return
      const prev = prevRects.get(acc.id)
      if (!prev) return
      const el = child as HTMLElement
      el.getAnimations().forEach((anim) => anim.cancel())
      const next = el.getBoundingClientRect()
      const dx = prev.left - next.left
      const dy = prev.top - next.top
      if (Math.abs(dx) < 1 && Math.abs(dy) < 1) return
      el.animate(
        [
          { translate: `${dx}px ${dy}px`, opacity: 0.92 },
          { translate: '0px 0px', opacity: 1 },
        ],
        { duration: 300, easing: 'cubic-bezier(.22, 1, .36, 1)' },
      )
    })
  }, [sortMode, sortedAccounts, prefersReducedMotion])
  useEffect(() => {
    let cancelled = false
    api<{ extensions: ExtensionStatus[] }>('/api/v1/extensions')
      .then(async (res) => {
        if (cancelled || !Array.isArray(res?.extensions)) return
        setTerminalEnabled(res.extensions.some((ext) => ext.id === 'terminal' && ext.enabled))
        if (!res.extensions.some((ext) => ext.id === 'ddns' && ext.enabled)) {
          setDDNSMembership({})
          return
        }
        const m = await api<{ membership: Record<string, { record_id: number; name: string; color: string }> }>('/api/v1/extensions/ddns/membership')
        if (!cancelled && m?.membership && typeof m.membership === 'object') setDDNSMembership(m.membership)
      })
      .catch(() => {})
    return () => { cancelled = true }
  }, [extensionsRev])
	const [ipSelection, setIPSelection] = useState<{ account: AccountSummary; anchor: HTMLElement } | null>(null)
  const [busy, setBusy] = useState<Record<number, string>>({})
  const [mobileMenu, setMobileMenu] = useState(false)
  const [refreshingAll, setRefreshingAll] = useState(false)
  const metricSpotlight = useSpotlight<HTMLElement>()
  const disabledCount = status.accounts.filter((account) => account.extension_disabled).length
  const running = status.accounts.filter((account) => !account.extension_disabled && account.instance_status === 'Running').length
  const warning = status.accounts.filter((account) => !account.extension_disabled && account.over_threshold).length
  const used = typeof status.total_flow_used === 'number' && Number.isFinite(status.total_flow_used)
    ? status.total_flow_used
    : sumUniqueTrafficUsed(status.accounts)
  const scopeCounts = new Map<string, number>()
  for (const account of status.accounts) {
    const scope = account.traffic_scope?.trim()
    if (scope) scopeCounts.set(scope, (scopeCounts.get(scope) ?? 0) + 1)
  }
  const heartbeatAge = status.system_last_run ? Math.floor((Date.now() - new Date(status.system_last_run).getTime()) / 1000) : Infinity

  const openInstanceSettings = (accountSummary: AccountSummary) => {
    const found = config.accounts.find((a) => a.id === accountSummary.id)
    if (found) {
      setConfiguringAccount({
        ...found,
        keep_alive: accountSummary.keep_alive ?? found.keep_alive,
        shutdown_mode: (accountSummary.shutdown_mode as Account['shutdown_mode']) ?? found.shutdown_mode ?? '',
        schedule_enabled: accountSummary.schedule_enabled ?? found.schedule_enabled,
			schedule_mode: accountSummary.schedule_mode ?? found.schedule_mode ?? ((found.start_cron || found.stop_cron) ? 'advanced' : 'simple'),
        start_time: accountSummary.start_time ?? found.start_time,
        stop_time: accountSummary.stop_time ?? found.stop_time,
        daily_report: accountSummary.daily_report ?? found.daily_report,
        daily_report_time: accountSummary.daily_report_time ?? found.daily_report_time ?? '00:00',
      })
    } else {
      setConfiguringAccount({
        id: accountSummary.id,
        provider: accountSummary.provider,
        access_key_id: '',
        secret_configured: true,
        region_id: accountSummary.region,
        instance_id: '',
        max_traffic: accountSummary.flow_total,
        schedule_enabled: accountSummary.schedule_enabled || false,
			schedule_mode: accountSummary.schedule_mode || 'simple',
        start_time: accountSummary.start_time || '08:00',
        stop_time: accountSummary.stop_time || '23:30',
        remark: accountSummary.remark,
        site_type: 'china',
        keep_alive: accountSummary.keep_alive,
        shutdown_mode: (accountSummary.shutdown_mode as Account['shutdown_mode']) || '',
        daily_report: accountSummary.daily_report,
        daily_report_time: accountSummary.daily_report_time || '00:00',
      })
    }
  }

  const runAction = async (account: AccountSummary, action: 'start' | 'stop' | 'refresh' | 'rotate') => {
    if (account.extension_disabled) {
      notify(`${providerMetaOf(providers, account.provider).name} 扩展已停用，请先在「设置 → 扩展」中启用`, 'error')
      return
    }
    const caps = capabilitiesOf(providers, account.provider, account.capabilities)
    const effectiveKeepAlive = account.keep_alive != null ? account.keep_alive : config.keep_alive
    if (action === 'stop' && effectiveKeepAlive && caps.spot_keep_alive) { notify('保活启用时不能手动关机', 'error'); return }
    setBusy((value) => ({ ...value, [account.id]: action }))
    try {
      if (action === 'rotate') {
        // 换 IP 内部是停机 + 启动 + 两次状态轮询，最坏约 45 秒；
        // 前端轮询窗口给到 120 秒，与后端任务超时对齐。
        const job = await api<Job>(`/api/v1/accounts/${account.id}/rotate-ip`, { method: 'POST', body: '{}' })
        await waitForJob(job.id, undefined, 120_000)
        await onRefresh(true)
        notify('公网 IP 已更换', 'success')
        return
      }
      const path = action === 'refresh' ? `/api/v1/accounts/${account.id}/refresh` : `/api/v1/accounts/${account.id}/actions/${action}`
      const job = await api<Job>(path, { method: 'POST', body: '{}' })
      await waitForJob(job.id)
      await onRefresh(true)
      notify(action === 'refresh' ? '实例状态已刷新' : `已发送${action === 'start' ? '开机' : '关机'}指令`, 'success')
    } catch (error) { notify(error instanceof Error ? error.message : '操作失败', 'error') }
    finally { setBusy((value) => { const next = { ...value }; delete next[account.id]; return next }) }
  }
  const logout = async () => {
    await api('/api/v1/auth/logout', { method: 'POST', body: '{}' }).catch(() => undefined)
    onLogout()
  }
  const refreshAll = async () => {
    if (refreshingAll) return
    setRefreshingAll(true)
    try {
      const result = await api<{ jobs?: Job[] }>('/api/v1/accounts/refresh', { method: 'POST', body: '{}' })
      const jobs = Array.isArray(result.jobs) ? result.jobs : []
      if (jobs.length === 0) {
        await onRefresh(true)
        notify('暂无可刷新的实例', 'info')
        return
      }
      const outcomes = await Promise.allSettled(jobs.map((job) => waitForJob(job.id)))
      await onRefresh(true)
      const succeeded = outcomes.filter((outcome) => outcome.status === 'fulfilled').length
      if (succeeded === jobs.length) notify(`已强制刷新 ${succeeded} 个实例`, 'success')
      else if (succeeded > 0) notify(`已刷新 ${succeeded}/${jobs.length} 个实例，其余实例刷新失败`, 'error')
      else notify('全部实例刷新失败，请查看运行日志', 'error')
    } catch (error) {
      notify(error instanceof Error ? error.message : '全部实例刷新失败', 'error')
    } finally {
      setRefreshingAll(false)
    }
  }
  const openSettings = () => { setMobileMenu(false); onSettings() }
  const openAdmin = () => { setMobileMenu(false); onAdmin() }
  const leave = () => { setMobileMenu(false); void logout() }

  return (
	    <main className="app-shell">
      <header className="topbar">
        <div className="brand-lockup"><BrandMark /><div><b>CDT MONITOR</b><span>CONTROL PLANE</span></div></div>
        <div id="dashboard-actions" className={`topbar-actions ${mobileMenu ? 'open' : ''}`} aria-busy={refreshingAll}>
          <div className={`heartbeat ${heartbeatAge > 180 ? 'heartbeat--warn' : ''}`}><i /><span className="shiny">{heartbeatAge > 180 ? '监控任务延迟' : '自动化运行中'}</span></div>
          <IconButton label={refreshingAll ? '正在强制刷新全部实例' : '强制刷新全部实例'} disabled={refreshingAll} onClick={() => void refreshAll()}>{refreshingAll ? <LoaderCircle className="spin" size={18} /> : <RefreshCw size={18} />}</IconButton>
          <ThemeMenu />
          <IconButton label="设置" onClick={openSettings}><Settings size={18} /></IconButton>
          <IconButton label="管理员" title="管理员设置" onClick={openAdmin}><UserCog size={18} /></IconButton>
          <IconButton label="退出" onClick={leave}><LogOut size={18} /></IconButton>
        </div>
        <IconButton label="菜单" className="mobile-menu" ariaExpanded={mobileMenu} ariaControls="dashboard-actions" onClick={() => setMobileMenu(!mobileMenu)}>{mobileMenu ? <X /> : <Menu />}</IconButton>
      </header>

      <section className="overview-head"><div><p className="eyebrow">LIVE INFRASTRUCTURE</p><h1>资源控制台</h1><p className="muted">{new Date().toLocaleDateString('zh-CN', { month: 'long', day: 'numeric', weekday: 'long' })}</p></div><div className="overview-time"><Clock3 size={17} /><span>上次任务</span><b>{status.system_last_run ? formatTime(status.system_last_run) : '尚未运行'}</b></div></section>
      <section className="metric-strip" ref={metricSpotlight.ref} onPointerMove={metricSpotlight.onPointerMove} onPointerLeave={metricSpotlight.onPointerLeave}>
        <Metric icon={<Server />} label="实例总数" value={status.accounts.length} suffix="台" tone="blue" />
        <Metric icon={<Activity />} label="运行中" value={running} suffix="台" tone="green" />
        <Metric icon={<Gauge />} label="累计流量" value={used} decimals={1} suffix="GB" tone="cyan" />
        <Metric icon={<AlertTriangle />} label="阈值告警" value={warning} suffix="项" tone="amber" />
      </section>

      <div className="section-heading">
        <div><p className="eyebrow">MANAGED INSTANCES</p><h2>实例与流量</h2></div>
        <div className="section-heading__tools">
          <span>{status.accounts.length} 个配置{disabledCount > 0 ? ` · ${disabledCount} 个已停用` : ''}</span>
          {status.accounts.length > 0 && (
            <div className="account-sort" role="group" aria-label="实例排序">
              <Segmented value={sortMode} options={DASHBOARD_SORT_OPTIONS} onChange={handleSortChange} />
            </div>
          )}
        </div>
      </div>
      <p className="sr-only" role="status" aria-live="polite">{sortAnnouncement}</p>
      {status.accounts.length === 0 ? (
        <button className="empty-state" onClick={() => onSettings()}><Cloud /><h3>添加第一个云端实例</h3><p>进入设置完成 AccessKey 与实例信息配置</p><span>打开设置<ChevronRight size={16} /></span></button>
      ) : (
        <section className="account-grid" ref={gridRef}>
				          {sortedAccounts.map((account, index) => <AccountCard key={account.id} account={account} index={index} providers={providers} sharedTraffic={Boolean(account.traffic_scope?.trim() && (scopeCounts.get(account.traffic_scope.trim()) ?? 0) > 1)} busy={refreshingAll ? 'refresh' : busy[account.id]} keepAlive={config.keep_alive} billingEnabled={config.enable_billing} onAction={(action) => void runAction(account, action)} onConfigure={() => openInstanceSettings(account)} onHistory={() => onHistory(account)} onIP={(anchor) => setIPSelection({ account, anchor })} ddnsEntry={ddnsMembership[String(account.id)]} onDDNS={() => onSettings('ddns')} terminalEntry={terminalEnabled} onTerminal={() => setTerminalAccount(account)} />)}
        </section>
      )}
      <Presence show={Boolean(configuringAccount)}>
        {configuringAccount && (
        <InstanceSettingsModal
          account={configuringAccount}
	          providers={providers}
          timezone={config.timezone}
          onClose={() => setConfiguringAccount(null)}
          onSaved={(updated) => {
            const nextAccounts = config.accounts.map((a) => (a.id === updated.id ? { ...a, ...updated } : a))
            if (onConfigChange) onConfigChange({ ...config, accounts: nextAccounts })
            setConfiguringAccount(null)
            void onRefresh(true)
          }}
          notify={notify}
        />
        )}
      </Presence>
      <Presence show={Boolean(ipSelection)}>
        {ipSelection && <PublicIPModal account={ipSelection.account} anchor={ipSelection.anchor} instanceID={config.accounts.find((item) => item.id === ipSelection.account.id)?.instance_id || ''} instanceLabel={providerMetaOf(providers, ipSelection.account.provider).instance_label} onClose={() => setIPSelection(null)} />}
      </Presence>
      <Presence show={Boolean(terminalAccount)}>
        {terminalAccount && (
        <Suspense fallback={null}>
          <TerminalModal account={terminalAccount} onClose={() => setTerminalAccount(null)} notify={notify} />
        </Suspense>
        )}
      </Presence>
    </main>
  )
}

function AccountCard({ account, index, providers, sharedTraffic = false, busy, keepAlive, billingEnabled, onAction, onConfigure, onHistory, onIP, ddnsEntry, onDDNS, terminalEntry, onTerminal }: { account: AccountSummary; index: number; providers: ProviderMeta[]; sharedTraffic?: boolean; busy?: string; keepAlive: boolean; billingEnabled: boolean; onAction: (action: 'start' | 'stop' | 'refresh' | 'rotate') => void; onConfigure: () => void; onHistory: () => void; onIP: (anchor: HTMLElement) => void; ddnsEntry?: { record_id: number; name: string; color: string }; onDDNS?: () => void; terminalEntry?: boolean; onTerminal?: () => void }) {
  const wantedProvider = (account.provider || '').trim() || 'aliyun_cdt'
  const isLightsail = wantedProvider === LIGHTSAIL_PROVIDER_ID
  const matchedProvider = providers.find((item) => item.id === wantedProvider)
  const meta = providerMetaOf(providers, account.provider)
  const providerLabel = isLightsail ? (matchedProvider?.name || 'AWS 光帆') : meta.name
  const caps = capabilitiesOf(providers, account.provider, account.capabilities)
  const extDisabled = Boolean(account.extension_disabled)
  const extTipId = useId()
  const extTipRef = useRef<HTMLDivElement>(null)
  const [extTipOpen, setExtTipOpen] = useState(false)
  const disabledWarning = `${providerLabel} 扩展已停用：后台轮询与超限自动停机保护已停止，超额流量计费将无人拦截。请在「设置 → 扩展」中重新启用。`
  useEffect(() => {
    const tip = extTipRef.current
    if (!tip) return
    const onToggle = (event: Event) => {
      setExtTipOpen((event as Event & { newState?: string }).newState === 'open')
    }
    tip.addEventListener('toggle', onToggle)
    return () => tip.removeEventListener('toggle', onToggle)
  }, [extDisabled])
  const statusTone = statusClass(account.instance_status)
  const osIcon = resolveOSIcon(account.os_detected, account.os_name)
  const currency = account.currency === 'USD' ? '$' : '¥'
  const hasBilling = account.monthly_cost !== undefined || account.balance !== undefined
  const showBilling = billingEnabled && caps.balance_query
  const effectiveKeepAlive = account.keep_alive != null ? account.keep_alive : keepAlive
  // 只有能力矩阵里支持抢占式保活的厂商，保活启用才阻止手动关机；
  // 光帆（spot_keep_alive=false）不受此限制。
  const stopBlocked = effectiveKeepAlive && caps.spot_keep_alive
  const splitInOut = caps.usage_split_in_out && (account.traffic_in !== undefined || account.traffic_out !== undefined)
  const trafficLabel = sharedTraffic ? '本月流量 · 账号共享' : `本月流量 · ${caps.period_label}`
  const spotlight = useSpotlight<HTMLElement>()
  const cardStyle = { '--i': index } as CSSProperties
  const progress = Number.isFinite(account.percentage) ? Math.max(0, Math.min(100, account.percentage)) / 100 : 0
  const progressStyle = {
    '--p': progress,
    '--clip-remainder': `${100 - progress * 100}%`,
    clipPath: `inset(0 ${100 - progress * 100}% 0 0 round 99px)`,
  } as CSSProperties
  return (
    <article ref={spotlight.ref} onPointerMove={spotlight.onPointerMove} onPointerLeave={spotlight.onPointerLeave} style={cardStyle} className={`glass-card account-card ${account.over_threshold && !extDisabled ? 'account-card--alert' : ''}`}>
	      <header className="account-card__header">
        {osIcon ? <div className="status-icon" style={{ color: osIcon.color, background: osIcon.tint }} title={account.os_detected || account.os_name}><OSIconGlyph def={osIcon} /></div> : <div className={`status-icon ${statusTone}`}><Server size={20} /></div>}
	        <div className="account-title"><h3>{account.remark || account.account}</h3><div className="account-title__meta"><span className="account-region"><MapPin size={13} aria-hidden="true" /><span>{account.region_name}</span></span><button type="button" className="account-ip-button" onClick={(event) => { const anchor = event.currentTarget.closest('.account-card') as HTMLElement | null; if (anchor) onIP(anchor) }} aria-label="查看公网 IP"><Globe2 size={13} />IP</button>{ddnsEntry && <button type="button" className="account-ddns-button" onClick={onDDNS} aria-label={`DDNS 记录 ${ddnsEntry.name}`}><Waypoints size={13} />DDNS<i style={{ background: ddnsEntry.color || '#64748b' }} /></button>}{isLightsail && <span className="provider-chip" title={providerLabel}>{providerLabel}</span>}{account.static_ip && <span className="static-ip-chip" title="已绑定静态 IP">静态 IP</span>}{extDisabled && (<><button type="button" className="ext-disabled-chip" title={disabledWarning} aria-expanded={extTipOpen} aria-controls={extTipId} {...({ popovertarget: extTipId, popovertargetaction: 'toggle' } as Record<string, string>)}><AlertTriangle size={10} aria-hidden="true" />扩展已停用</button><div ref={extTipRef} id={extTipId} role="tooltip" className="ext-disabled-popover" {...({ popover: 'auto' } as Record<string, string>)}><div className="ext-disabled-popover__head"><AlertTriangle size={14} aria-hidden="true" /><strong>{providerLabel} 扩展已停用</strong></div><p>后台轮询与超限自动停机保护已停止，超额流量计费将无人拦截。请在「设置 → 扩展」中重新启用。</p></div></>)}</div></div>
        <div className="account-card__side">
          <div className={`status-pill ${statusTone}`}><i />{statusLabel(account.instance_status)}</div>
          {showBilling && <div className="account-billing" aria-label="账单与余额"><div><span>本月费用</span><b><AnimatedNumber value={account.monthly_cost} decimals={2} prefix={currency} placeholder="待同步" /></b></div><div><span>账户余额</span><b><AnimatedNumber value={account.balance} decimals={2} prefix={currency} placeholder="待同步" /></b></div><small className={account.billing_error ? 'billing-error' : ''}>{account.billing_error || (hasBilling ? '已同步' : busy === 'refresh' ? <span className="shiny">同步中</span> : '待同步')}</small></div>}
        </div>
      </header>
      <div className="traffic-value"><div><span>{trafficLabel}</span><strong><AnimatedNumber value={account.flow_used} decimals={2} /></strong><small>{account.flow_total <= 0 && meta.quota_mode === 'auto' ? ' / 待识别' : ` / ${account.flow_total.toFixed(0)} ${caps.quota_unit}`}</small>{splitInOut && <small className="traffic-split">↓ 入 {Number(account.traffic_in ?? 0).toFixed(2)} · ↑ 出 {Number(account.traffic_out ?? 0).toFixed(2)} {caps.quota_unit}</small>}{account.monitored_pool && <small className="traffic-split monitored-pool-note" title={account.monitored_pool}>{account.monitored_pool}</small>}</div><button className="mini-icon" onClick={onHistory} aria-label="查看历史流量"><HistoryIcon size={17} /></button></div>
      <div className="progress-track"><i style={progressStyle} className={account.over_threshold ? 'danger' : account.percentage >= account.threshold * .8 ? 'warning' : ''} /></div>
      <div className="progress-meta"><span><AnimatedNumber value={account.percentage} decimals={2} suffix="%"/> 已使用</span><span>阈值 {account.threshold}%</span></div>
      <footer className="account-card__footer">
        <span className={account.stale || extDisabled ? 'stale' : ''} title={extDisabled ? disabledWarning : undefined}><Clock3 size={14} />{account.last_updated ? formatTime(account.last_updated) : '等待首次同步'}</span>
        <div className="control-group">
          <IconButton label="实例设置" onClick={onConfigure}><Settings /></IconButton>
          {terminalEntry && <IconButton label="在线终端" title={extDisabled ? '扩展已停用，动态 IP 可能已失效，已禁用在线终端' : '在线终端'} disabled={extDisabled} onClick={() => onTerminal?.()}><SquareTerminal /></IconButton>}
          <IconButton label="刷新实例" title={extDisabled ? '扩展已停用，已暂停刷新' : '刷新实例'} disabled={!!busy || extDisabled} onClick={() => onAction('refresh')}>{busy === 'refresh' ? <LoaderCircle className="spin" /> : <RefreshCw />}</IconButton>
          {/* 换 IP：仅 ip_rotate 为真的厂商且非静态 IP、运行中时展示。 */}
          {caps.ip_rotate && !account.static_ip && account.instance_status === 'Running' && <IconButton label="更换公网 IP" title={extDisabled ? '扩展已停用，已暂停更换公网 IP' : '更换公网 IP'} disabled={!!busy || extDisabled} onClick={() => onAction('rotate')}>{busy === 'rotate' ? <LoaderCircle className="spin" /> : <Zap />}</IconButton>}
          {caps.instance_power && account.instance_status === 'Stopped' && <IconButton label="开机" title={extDisabled ? '扩展已停用，已暂停开机操作' : '开机'} disabled={!!busy || extDisabled} tone="positive" onClick={() => onAction('start')}>{busy === 'start' ? <LoaderCircle className="spin" /> : <Play />}</IconButton>}
          {caps.instance_power && account.instance_status === 'Running' && <IconButton label={stopBlocked ? '保活启用，不能关机' : '关机'} title={extDisabled ? '扩展已停用，已暂停关机操作' : stopBlocked ? '保活启用，不能关机' : '关机'} disabled={!!busy || stopBlocked || extDisabled} tone="danger" onClick={() => onAction('stop')}>{busy === 'stop' ? <LoaderCircle className="spin" /> : <Power />}</IconButton>}
        </div>
      </footer>
    </article>
  )
}

function PublicIPModal({ account, anchor, instanceID, instanceLabel = '实例 ID', onClose }: { account: AccountSummary; anchor: HTMLElement; instanceID: string; instanceLabel?: string; onClose: () => void }) {
  const panelRef = useRef<HTMLElement>(null)
  const [position, setPosition] = useState({ left: 0, top: 0 })
  const addresses = [account.public_ip, account.public_ipv6].filter((value): value is string => Boolean(value))
  const copyIP = (value: string) => {
    if (value) void navigator.clipboard?.writeText(value)
  }
  useLayoutEffect(() => {
    const updatePosition = () => {
      const panel = panelRef.current
      const rect = anchor.getBoundingClientRect()
	      const width = Math.min(360, window.innerWidth - 28)
      const height = panel?.offsetHeight || 320
      const isMobile = window.matchMedia('(max-width: 640px)').matches
      const centerX = isMobile ? window.innerWidth / 2 : rect.left + rect.width / 2
      const centerY = isMobile ? window.innerHeight / 2 : rect.top + rect.height / 2
      setPosition({
	        left: Math.max(width / 2 + 14, Math.min(window.innerWidth - width / 2 - 14, centerX)),
        top: Math.max(height / 2 + 12, Math.min(window.innerHeight - height / 2 - 12, centerY)),
      })
    }
    updatePosition()
    window.addEventListener('resize', updatePosition)
    window.addEventListener('scroll', updatePosition, true)
    return () => {
      window.removeEventListener('resize', updatePosition)
      window.removeEventListener('scroll', updatePosition, true)
    }
  }, [anchor])
  return <div className="modal-layer modal-layer--nested modal-layer--public-ip" role="dialog" aria-modal="true" aria-label="公网 IP 信息" style={{ '--ip-modal-x': `${position.left}px`, '--ip-modal-y': `${position.top}px` } as CSSProperties}>
    <div className="modal-scrim" onClick={onClose} />
    <section ref={panelRef} className="glass-panel public-ip-modal">
      <header><div><p className="eyebrow">NETWORK IDENTITY</p><h2>公网 IP</h2><p className="public-ip-context">{account.remark || account.account}<span aria-hidden="true">·</span>{account.region_name}</p></div><IconButton label="关闭" onClick={onClose}><X /></IconButton></header>
      <div className="public-ip-modal__body">
        <div className="public-ip-addresses">
          {addresses.length ? addresses.map((value) => { const version = value === account.public_ipv6 ? 'IPv6' : 'IPv4'; return <div className="public-ip-value" key={value}><div className="public-ip-value__copy"><span className="public-ip-value__type">{version}</span><strong>{value}</strong></div><IconButton className="public-ip-copy-button" label={`复制 ${version} 地址`} onClick={() => copyIP(value)}><Copy /></IconButton></div> }) : <div className="public-ip-empty"><Globe2 size={18} /><span>{account.ip_updated_at ? '未分配公网地址' : '等待首次同步'}</span></div>}
        </div>
        {instanceID && <div className="public-ip-instance"><span>{instanceLabel}</span><code>{instanceID}</code></div>}
      </div>
    </section>
  </div>
}

function InstanceSettingsModal({
  account,
  providers,
  timezone,
  onClose,
  onSaved,
  notify,
}: {
  account: Account
  providers: ProviderMeta[]
  timezone: string
  onClose: () => void
  onSaved: (account: Account) => void
  notify: (message: string, tone?: Toast['tone']) => void
}) {
  const meta = providerMetaOf(providers, account.provider)
  const caps = meta.capabilities
  const [busy, setBusy] = useState(false)
  const [form, setForm] = useState<{
    keep_alive?: boolean | null
    shutdown_mode: '' | 'KeepCharging' | 'StopCharging'
    schedule_enabled: boolean
	    schedule_mode: 'simple' | 'advanced'
    start_time: string
    stop_time: string
    daily_report?: boolean | null
    daily_report_time: string
    start_cron: string
    stop_cron: string
  }>({
    // 能力矩阵不支持时强制关闭：老配置可能残留 schedule_enabled（如从阿里云改成光帆），
    // 不归一化会在弹窗里呈现「已启用但看不到开关」的自相矛盾状态。
    keep_alive: caps.spot_keep_alive ? account.keep_alive : null,
    shutdown_mode: meta.shutdown_mode_enabled ? ((account.shutdown_mode as '' | 'KeepCharging' | 'StopCharging') || '') : '',
    schedule_enabled: caps.scheduled_power && account.schedule_enabled,
	    schedule_mode: account.schedule_mode || ((account.start_cron || account.stop_cron) ? 'advanced' : 'simple'),
    start_time: account.start_time || '08:00',
    stop_time: account.stop_time || '23:30',
    daily_report: account.daily_report,
    daily_report_time: account.daily_report_time || '00:00',
    start_cron: account.start_cron || '',
    stop_cron: account.stop_cron || '',
  })

  const save = async () => {
    setBusy(true)
    try {
      const payload = {
        keep_alive: caps.spot_keep_alive ? form.keep_alive : null,
        shutdown_mode: meta.shutdown_mode_enabled ? (form.shutdown_mode || 'default') : '',
        schedule_enabled: caps.scheduled_power ? form.schedule_enabled : false,
        schedule_mode: form.schedule_mode,
        start_time: form.start_time,
        stop_time: form.stop_time,
        daily_report: form.daily_report,
        daily_report_time: form.daily_report_time || '00:00',
        start_cron: form.start_cron,
        stop_cron: form.stop_cron,
      }
      const updated = await api<Account>(`/api/v1/accounts/${account.id}/settings`, {
        method: 'PATCH',
        body: JSON.stringify(payload),
      })
      notify('实例配置已保存', 'success')
      onSaved(updated)
    } catch (error) {
      notify(error instanceof Error ? error.message : '保存失败', 'error')
    } finally {
      setBusy(false)
    }
  }

  const keepAliveVal = form.keep_alive == null ? 'default' : form.keep_alive ? 'enabled' : 'disabled'
  const shutdownVal = !form.shutdown_mode ? 'default' : form.shutdown_mode
  const dailyReportVal = form.daily_report == null ? 'default' : form.daily_report ? 'enabled' : 'disabled'

  return (
    <div className="modal-layer" role="dialog" aria-modal="true" aria-label="实例配置">
      <div className="modal-scrim" onClick={onClose} />
      <section className="glass-panel instance-settings-modal">
        <header>
          <div>
            <p className="eyebrow">INSTANCE PREFERENCES</p>
            <h2>{account.remark || account.instance_id || '实例配置'}</h2>
            <p className="public-ip-context">{meta.name}{caps.ip_rotate && <><span aria-hidden="true">·</span>{account.static_ip ? '静态 IP' : '动态 IP'}</>}</p>
          </div>
          <IconButton label="关闭" onClick={onClose}><X /></IconButton>
        </header>
        <div className="instance-settings-modal__body">
          {caps.spot_keep_alive ? <div className="field">
            <label>抢占式保活</label>
            <Segmented
              value={keepAliveVal}
              options={[
                ['default', '跟随全局'],
                ['enabled', '单独开启'],
                ['disabled', '单独关闭'],
              ]}
              onChange={(val) => setForm({ ...form, keep_alive: val === 'default' ? null : val === 'enabled' })}
            />
          </div> : <div className="provider-note"><Info size={15} /><span>{meta.name} 不支持抢占式保活，已隐藏。</span></div>}
          {meta.shutdown_mode_enabled && <div className="field">
            <label>默认停机方式</label>
            <Segmented
              value={shutdownVal}
              options={[
                ['default', '跟随全局'],
                ['KeepCharging', '普通停机'],
                ['StopCharging', '节省停机'],
              ]}
              onChange={(val) => setForm({ ...form, shutdown_mode: val === 'default' ? '' : (val as '' | 'KeepCharging' | 'StopCharging') })}
            />
	      </div>}
          {caps.scheduled_power ? <ScheduleOrchestrator enabled={form.schedule_enabled} mode={form.schedule_mode} startTime={form.start_time} stopTime={form.stop_time} startCron={form.start_cron} stopCron={form.stop_cron} timezone={timezone} onChange={(patch) => setForm((current) => ({ ...current, ...patch }))} /> : <div className="provider-note"><Info size={15} /><span>{meta.name} 不支持定时开关机（开关机会更换动态公网 IP），已隐藏。</span></div>}
          <div className="field">
            <label>参与日报推送</label>
            <Segmented
              value={dailyReportVal}
              options={[
                ['default', '跟随全局'],
                ['enabled', '单独开启'],
                ['disabled', '单独关闭'],
              ]}
              onChange={(val) => setForm({ ...form, daily_report: val === 'default' ? null : val === 'enabled' })}
            />
	          {form.schedule_enabled && form.schedule_mode === 'simple' && <ScheduleReportNote stopTime={form.stop_time} />}
          </div>
	      {(!form.schedule_enabled || form.schedule_mode === 'advanced') && (
            <div>
              <TimePicker label="日报推送时间" value={form.daily_report_time || '00:00'} onChange={(value) => setForm({ ...form, daily_report_time: value })} />
              <DailyReportNote time={form.daily_report_time} />
            </div>
          )}
        </div>
        <footer>
          <button className="button button--secondary" onClick={onClose} disabled={busy}>取消</button>
          <button className="button button--primary" onClick={() => void save()} disabled={busy}>
            {busy ? <LoaderCircle className="spin" /> : <Save />}保存配置
          </button>
        </footer>
      </section>
    </div>
  )
}

function SettingsPanel({ initial, initialTab, providers, onClose, onSaved, onExtensionsChanged, notify }: { initial: Config; initialTab?: string; providers: ProviderMeta[]; onClose: () => void; onSaved: (config: Config) => void; onExtensionsChanged?: () => Promise<void> | void; notify: (message: string, tone?: Toast['tone']) => void }) {
  const [tab, setTab] = useState<'general' | 'accounts' | 'notify' | 'keys' | 'backup' | 'extensions' | 'ddns' | 'terminal' | 'logs' | 'about'>((initialTab as 'general' | undefined) || 'general')
  const [config, setConfig] = useState<Config>(() => structuredClone(initial))
  const [busy, setBusy] = useState(false)
  const [enabledExtensions, setEnabledExtensions] = useState<string[]>([])

  const syncEnabledExtensions = useCallback((list: ExtensionStatus[]) => {
    const active = list.filter((ext) => ext.enabled).map((ext) => ext.id)
    setEnabledExtensions(active)
    setTab((current) => ((current === 'ddns' && !active.includes('ddns')) || (current === 'terminal' && !active.includes('terminal')) ? 'extensions' : current))
  }, [])

  useEffect(() => {
    let cancelled = false
    void api<{ extensions: ExtensionStatus[] }>('/api/v1/extensions')
      .then((res) => {
        if (!cancelled) syncEnabledExtensions(res.extensions || [])
      })
      .catch(() => {})
    return () => { cancelled = true }
  }, [syncEnabledExtensions])

  const ddnsEnabled = enabledExtensions.includes('ddns')
  const terminalEnabled = enabledExtensions.includes('terminal')

  const save = async () => {
    setBusy(true)
    try {
      await api('/api/v1/config', { method: 'PUT', body: JSON.stringify(config) })
      if (config.enable_billing && !initial.enable_billing) {
        const refreshTargets = config.accounts.filter((account) => {
          if (account.id <= 0) return false
          if (isProviderDisabled(providers, account.provider)) return false
          return capabilitiesOf(providers, account.provider).balance_query
        })
        if (refreshTargets.length === 0) {
          notify('配置已安全保存', 'success')
        } else {
          const refreshes = refreshTargets.map((account) => api(`/api/v1/accounts/${account.id}/refresh`, { method: 'POST', body: '{}' }))
          const results = await Promise.allSettled(refreshes)
          if (results.some((result) => result.status === 'fulfilled')) notify('配置已保存，账单同步已开始', 'success')
          else notify('配置已保存，账单将在下次同步时更新', 'info')
        }
      } else {
        notify('配置已安全保存', 'success')
      }
      onSaved(config)
    } catch (error) { notify(error instanceof Error ? error.message : '保存失败', 'error') }
    finally { setBusy(false) }
  }
  const tabs: Array<readonly [typeof tab, ReactElement, string]> = [
    ['general', <Settings />, '系统'],
    ['accounts', <Server />, '实例'],
    ['notify', <Bell />, '通知'],
    ['keys', <KeyRound />, 'API Key'],
    ['backup', <Archive />, '备份'],
    ['extensions', <Blocks />, '扩展'],
    ...(ddnsEnabled ? [['ddns', <Waypoints />, 'DDNS'] as const] : []),
    ...(terminalEnabled ? [['terminal', <SquareTerminal />, '终端'] as const] : []),
    ['logs', <FileClock />, '日志'],
    ['about', <Info />, '关于'],
  ]
  return (
    <div className="modal-layer" role="dialog" aria-modal="true" aria-label="系统设置">
      <div className="modal-scrim" onClick={onClose} />
      <section className="settings-panel">
        <header><div><p className="eyebrow">SYSTEM PREFERENCES</p><h2>控制台设置</h2></div><IconButton label="关闭" onClick={onClose}><X /></IconButton></header>
        <nav className="settings-tabs">{tabs.map(([value, icon, label]) => <button key={value} className={tab === value ? 'active' : ''} onClick={() => setTab(value)}>{icon}{label}</button>)}</nav>
        <div className="settings-content" key={tab} data-motion-tab>
          {tab === 'general' && <GeneralSettings config={config} providers={providers} onChange={setConfig} />}
          {tab === 'accounts' && <AccountSettings config={config} providers={providers} onChange={setConfig} />}
          {tab === 'notify' && <NotificationSettings config={config} onChange={setConfig} notify={notify} />}
          {tab === 'keys' && <APIKeySettings notify={notify} />}
          {tab === 'backup' && <BackupSettings config={config} onChange={setConfig} notify={notify} />}
          {tab === 'extensions' && (
            <ExtensionsSettings
              notify={notify}
              onStatusChange={syncEnabledExtensions}
              onToggled={() => onExtensionsChanged?.()}
              onOpenExtension={(id) => { if (id === 'ddns') setTab('ddns'); if (id === 'terminal') setTab('terminal') }}
            />
          )}
          {tab === 'ddns' && ddnsEnabled && (
            <Suspense fallback={<div className="subtle-empty"><LoaderCircle className="spin" />加载 DDNS 模块</div>}>
              <DDNSExtension accounts={initial.accounts} notify={notify} />
            </Suspense>
          )}
          {tab === 'terminal' && terminalEnabled && <TerminalSettings notify={notify} />}
          {tab === 'logs' && <LogSettings notify={notify} />}
          {tab === 'about' && <AboutSettings notify={notify} />}
        </div>
        {(tab === 'general' || tab === 'accounts' || tab === 'notify' || tab === 'backup') && <footer className="settings-footer"><button className="button button--primary" onClick={() => void save()} disabled={busy}>{busy ? <LoaderCircle className="spin" /> : <Save />}保存更改</button></footer>}
      </section>
    </div>
  )
}

function GeneralSettings({ config, providers, onChange }: { config: Config; providers: ProviderMeta[]; onChange: (config: Config) => void }) {
  const presetIntervals = refreshIntervals.map((option) => option.value)
  const intervalValue = presetIntervals.includes(String(config.api_interval)) ? String(config.api_interval) : 'custom'
  // 全局开关按已配置账号的能力矩阵决定是否展示：
  // 只要有一个账号支持就展示（应用内会按账号级能力再过滤）。
  const anyKeepAlive = anyAccountSupports(providers, config.accounts, (caps) => caps.spot_keep_alive)
  const anyScheduled = anyAccountSupports(providers, config.accounts, (caps) => caps.scheduled_power)
  const anyBalance = anyAccountSupports(providers, config.accounts, (caps) => caps.balance_query)
  const anyShutdownMode = config.accounts.some((account) => providerMetaOf(providers, account.provider).shutdown_mode_enabled)
  const hasAccounts = config.accounts.length > 0
  const updateInterval = (value: string) => {
    onChange({ ...config, api_interval: value === 'custom' ? minCustomAPIInterval : Number(value) })
  }
  return <div className="settings-section"><SectionTitle icon={<Gauge />} title="监控策略" subtitle="AUTOMATION POLICY" />
    <div className="form-grid settings-form">
      <Field label="告警阈值"><ThresholdSlider min={1} max={100} value={config.traffic_threshold} onChange={(value) => onChange({ ...config, traffic_threshold: value })} /></Field>
      <SelectField label="API 刷新间隔" value={intervalValue} options={[...refreshIntervals, { value: 'custom', label: '自定义' }]} onChange={updateInterval} />
      {intervalValue === 'custom' && <Field label="自定义间隔"><input type="number" min={minCustomAPIInterval} max={86400} step={1} value={config.api_interval} onChange={(event) => onChange({ ...config, api_interval: Math.max(minCustomAPIInterval, Math.min(86400, Number(event.target.value) || minCustomAPIInterval)) })} /><span className="suffix">秒</span></Field>}
      <Field label="系统时区"><input value={config.timezone} onChange={(event) => onChange({ ...config, timezone: event.target.value })} /></Field>
      <div className="field"><label>阈值动作</label><Segmented value={config.threshold_action} options={[['stop_and_notify', '停机并通知'], ['notify_only', '仅通知']]} onChange={(value) => onChange({ ...config, threshold_action: value as Config['threshold_action'] })} /></div>
      {(!hasAccounts || anyShutdownMode) && <div className="field field--wide"><label>停机模式</label><Segmented value={config.shutdown_mode} options={[['KeepCharging', '普通停机'], ['StopCharging', '节省停机']]} onChange={(value) => onChange({ ...config, shutdown_mode: value as Config['shutdown_mode'] })} /></div>}
    </div>
    <div className="toggle-list">
      {(!hasAccounts || anyKeepAlive) && <ToggleRow title="抢占式实例保活" icon={<Activity />} checked={config.keep_alive} onChange={(checked) => onChange({ ...config, keep_alive: checked })} />}
      {(!hasAccounts || anyScheduled) && <ToggleRow title="定时任务通知" icon={<Bell />} checked={config.enable_schedule_notification} onChange={(checked) => onChange({ ...config, enable_schedule_notification: checked })} />}
      <ToggleRow title="每日消费与流量日报" icon={<FileText />} checked={config.enable_daily_report} onChange={(checked) => onChange({ ...config, enable_daily_report: checked })} />
      {(!hasAccounts || anyBalance) && <ToggleRow title="账单与余额" icon={<CircleDollarSign />} checked={config.enable_billing} onChange={(checked) => onChange({ ...config, enable_billing: checked })} />}
    </div>
  </div>
}

function AccountSettings({ config, providers, onChange }: { config: Config; providers: ProviderMeta[]; onChange: (config: Config) => void }) {
  const prefersReducedMotion = usePrefersReducedMotion()
  const listRef = useRef<HTMLDivElement>(null)
  const cardRefs = useRef<Map<string, HTMLDivElement>>(new Map())
  const handleRefs = useRef<Map<string, HTMLButtonElement>>(new Map())
  const nextNewIdRef = useRef(1)
  const [localKeys, setLocalKeys] = useState<string[]>(() =>
    config.accounts.map((acc) => (acc.id > 0 ? `id:${acc.id}` : `new:${nextNewIdRef.current++}`)),
  )
  const [expandedKeys, setExpandedKeys] = useState<Record<string, boolean>>(() => {
    const initial: Record<string, boolean> = {}
    config.accounts.forEach((acc, i) => {
      if (acc.id <= 0) initial[localKeys[i]] = true
    })
    return initial
  })
  const [dragState, setDragState] = useState<{ fromIndex: number; insertSlot: number; offsetY: number; dropTop: number | null } | null>(null)
  const [announcement, setAnnouncement] = useState('')
  const pendingFlipRef = useRef<Map<string, number> | null>(null)
  const pendingScrollKeyRef = useRef<string | null>(null)
  const pendingFocusKeyRef = useRef<string | null>(null)
  const dragRef = useRef<{
    pointerId: number
    fromIndex: number
    insertSlot: number
    startY: number
    lastClientY: number
    startScrollTop: number
    midpoints: number[]
    scrollEl: HTMLElement | null
    handleEl: HTMLButtonElement
    rafId: number | null
    lastFrameTime: number
    dropTop: number | null
    cleanup: () => void
  } | null>(null)

  const itemKeys = localKeys.length === config.accounts.length
    ? localKeys
    : config.accounts.map((acc, i) => (acc.id > 0 ? `id:${acc.id}` : localKeys[i] || `new-fallback:${i}`))

  const accountsRef = useRef(config.accounts)
  const itemKeysRef = useRef(itemKeys)
  const onChangeRef = useRef(onChange)
  const configRef = useRef(config)
  accountsRef.current = config.accounts
  itemKeysRef.current = itemKeys
  onChangeRef.current = onChange
  configRef.current = config

  const recordCardTops = useCallback((keys: string[]) => {
    const map = new Map<string, number>()
    keys.forEach((key) => {
      const el = cardRefs.current.get(key)
      if (!el) return
      el.getAnimations().forEach((anim) => anim.finish())
      map.set(key, el.getBoundingClientRect().top)
    })
    return map
  }, [])

  const applyReorder = useCallback((fromIndex: number, toIndex: number, options?: { focusKey?: string; preserveVisualTop?: Map<string, number> }) => {
    const currentAccounts = accountsRef.current
    const currentKeys = itemKeysRef.current
    if (fromIndex === toIndex || fromIndex < 0 || toIndex < 0 || fromIndex >= currentAccounts.length || toIndex >= currentAccounts.length) return
    pendingFlipRef.current = options?.preserveVisualTop ?? (!prefersReducedMotion ? recordCardTops(currentKeys) : null)
    const nextAccounts = [...currentAccounts]
    const nextKeys = [...currentKeys]
    const [movedAccount] = nextAccounts.splice(fromIndex, 1)
    const [movedKey] = nextKeys.splice(fromIndex, 1)
    nextAccounts.splice(toIndex, 0, movedAccount)
    nextKeys.splice(toIndex, 0, movedKey)
    if (options?.focusKey) pendingFocusKeyRef.current = options.focusKey
    setLocalKeys(nextKeys)
    onChangeRef.current({ ...configRef.current, accounts: nextAccounts })
    const name = movedAccount.remark || `实例 ${toIndex + 1}`
    setAnnouncement(`已将「${name}」移动到第 ${toIndex + 1} 位`)
  }, [prefersReducedMotion, recordCardTops])

  useLayoutEffect(() => {
    const prevTops = pendingFlipRef.current
    if (prevTops) {
      pendingFlipRef.current = null
      if (!prefersReducedMotion) {
        itemKeys.forEach((key) => {
          const prevTop = prevTops.get(key)
          const el = cardRefs.current.get(key)
          if (prevTop === undefined || !el) return
          const nextTop = el.getBoundingClientRect().top
          const dy = prevTop - nextTop
          if (Math.abs(dy) < 1) return
          el.animate(
            [
              { translate: `0px ${dy}px` },
              { translate: '0px 0px' },
            ],
            { duration: 240, easing: 'cubic-bezier(.22, 1, .36, 1)' },
          )
        })
      }
    }
    if (pendingFocusKeyRef.current) {
      const key = pendingFocusKeyRef.current
      pendingFocusKeyRef.current = null
      const handle = handleRefs.current.get(key)
      if (handle) {
        cardRefs.current.get(key)?.scrollIntoView({ block: 'nearest' })
        handle.focus({ preventScroll: true })
      }
    }
    if (pendingScrollKeyRef.current) {
      const key = pendingScrollKeyRef.current
      pendingScrollKeyRef.current = null
      const el = cardRefs.current.get(key)
      if (el) window.requestAnimationFrame(() => el.scrollIntoView({ block: 'nearest', behavior: prefersReducedMotion ? 'auto' : 'smooth' }))
    }
  }, [itemKeys, prefersReducedMotion])

  useEffect(() => () => {
    dragRef.current?.cleanup()
  }, [])

  const update = (index: number, account: Account) => {
    const accounts = [...config.accounts]
    accounts[index] = account
    onChange({ ...config, accounts })
  }
  const add = () => {
    const newKey = `new:${nextNewIdRef.current++}`
    pendingScrollKeyRef.current = newKey
    setLocalKeys([...itemKeys, newKey])
    setExpandedKeys((prev) => ({ ...prev, [newKey]: true }))
    onChange({ ...config, accounts: [...config.accounts, emptyAccount()] })
  }
  const remove = (index: number) => {
    const removedKey = itemKeys[index]
    setLocalKeys(itemKeys.filter((_, current) => current !== index))
    if (removedKey) {
      setExpandedKeys((prev) => {
        if (!(removedKey in prev)) return prev
        const next = { ...prev }
        delete next[removedKey]
        return next
      })
    }
    onChange({ ...config, accounts: config.accounts.filter((_, current) => current !== index) })
  }
  const clone = (index: number) => {
    const source = config.accounts[index]
    if (isProviderDisabled(providers, source.provider)) return
    const copy: Account = {
      ...source,
      id: 0,
      instance_id: '',
      remark: source.remark ? `${source.remark} (副本)` : '',
      secret_configured: source.secret_configured || Boolean(source.access_key_secret),
      access_key_secret: source.access_key_secret || '',
      daily_report_time: source.daily_report_time || '00:00',
    }
    const newKey = `new:${nextNewIdRef.current++}`
    const nextAccounts = [...config.accounts]
    nextAccounts.splice(index + 1, 0, copy)
    const nextKeys = [...itemKeys]
    nextKeys.splice(index + 1, 0, newKey)
    pendingScrollKeyRef.current = newKey
    setLocalKeys(nextKeys)
    setExpandedKeys((prev) => ({ ...prev, [newKey]: true }))
    onChange({ ...config, accounts: nextAccounts })
  }
  const toggleExpanded = (key: string) => {
    setExpandedKeys((prev) => ({ ...prev, [key]: !prev[key] }))
  }

  const computeDropSlot = (clientY: number, d: NonNullable<typeof dragRef.current>) => {
    const scrollTop = d.scrollEl?.scrollTop ?? 0
    const y = clientY + scrollTop
    let slot = d.midpoints.length
    for (let i = 0; i < d.midpoints.length; i += 1) {
      if (y < d.midpoints[i]) {
        slot = i
        break
      }
    }
    const isNoOp = slot === d.fromIndex || slot === d.fromIndex + 1
    let dropTop: number | null = null
    if (!isNoOp) {
      const keys = itemKeysRef.current
      const prevEl = slot > 0 ? cardRefs.current.get(keys[slot - 1]) : undefined
      const nextEl = slot < keys.length ? cardRefs.current.get(keys[slot]) : undefined
      if (prevEl && nextEl) {
        dropTop = (prevEl.offsetTop + prevEl.offsetHeight + nextEl.offsetTop) / 2
      } else if (nextEl) {
        dropTop = Math.max(0, nextEl.offsetTop - 7)
      } else if (prevEl) {
        dropTop = prevEl.offsetTop + prevEl.offsetHeight + 7
      }
    }
    return { slot, dropTop }
  }

  const startDrag = (event: React.PointerEvent<HTMLButtonElement>, fromIndex: number) => {
    if (event.button !== 0 || dragRef.current || config.accounts.length < 2) return
    const listEl = listRef.current
    if (!listEl) return
    event.preventDefault()
    event.stopPropagation()

    const handleEl = event.currentTarget
    const pointerId = event.pointerId
    const scrollEl = listEl.closest('.settings-content') as HTMLElement | null
    const startScrollTop = scrollEl?.scrollTop ?? 0
    const midpoints = itemKeys.map((key) => {
      const el = cardRefs.current.get(key)
      if (!el) return Infinity
      const rect = el.getBoundingClientRect()
      return rect.top + startScrollTop + rect.height / 2
    })

    const updateFromPointer = (clientY: number) => {
      const d = dragRef.current
      if (!d) return
      d.lastClientY = clientY
      const scrollDelta = (d.scrollEl?.scrollTop ?? 0) - d.startScrollTop
      const offsetY = clientY - d.startY + scrollDelta
      const { slot, dropTop } = computeDropSlot(clientY, d)
      d.insertSlot = slot
      d.dropTop = dropTop
      setDragState({ fromIndex: d.fromIndex, insertSlot: slot, offsetY, dropTop })
    }

    const stopAutoScroll = () => {
      const d = dragRef.current
      if (d?.rafId != null) {
        window.cancelAnimationFrame(d.rafId)
        d.rafId = null
      }
    }

    const finishDrag = (commit: boolean) => {
      const d = dragRef.current
      if (!d) return
      let visualTops: Map<string, number> | undefined
      if (!prefersReducedMotion) {
        visualTops = new Map<string, number>()
        itemKeysRef.current.forEach((key) => {
          const el = cardRefs.current.get(key)
          if (el) visualTops!.set(key, el.getBoundingClientRect().top)
        })
      }
      const { fromIndex: startIdx, insertSlot, pointerId: activePointerId, handleEl: activeHandle } = d
      d.cleanup()
      dragRef.current = null
      try {
        if (activeHandle.hasPointerCapture(activePointerId)) {
          activeHandle.releasePointerCapture(activePointerId)
        }
      } catch { /* ignore synthetic events */ }
      setDragState(null)

      if (!commit) {
        const name = accountsRef.current[startIdx]?.remark || `实例 ${startIdx + 1}`
        setAnnouncement(`已取消拖动「${name}」`)
        if (visualTops) {
          const draggedKey = itemKeysRef.current[startIdx]
          const el = draggedKey ? cardRefs.current.get(draggedKey) : undefined
          const prevTop = draggedKey ? visualTops.get(draggedKey) : undefined
          if (el && prevTop !== undefined) {
            const nextTop = el.getBoundingClientRect().top
            const dy = prevTop - nextTop
            if (Math.abs(dy) >= 1) {
              el.animate(
                [{ translate: `0px ${dy}px` }, { translate: '0px 0px' }],
                { duration: 220, easing: 'cubic-bezier(.22, 1, .36, 1)' },
              )
            }
          }
        }
        return
      }

      const isNoOp = insertSlot === startIdx || insertSlot === startIdx + 1
      if (!isNoOp) {
        const toIndex = insertSlot > startIdx ? insertSlot - 1 : insertSlot
        applyReorder(startIdx, toIndex, { preserveVisualTop: visualTops })
      }
    }

    const onPointerMove = (moveEvent: PointerEvent) => {
      if (!dragRef.current || moveEvent.pointerId !== pointerId) return
      moveEvent.preventDefault()
      updateFromPointer(moveEvent.clientY)
    }
    const onPointerUp = (upEvent: PointerEvent) => {
      if (!dragRef.current || upEvent.pointerId !== pointerId) return
      finishDrag(true)
    }
    const onPointerCancel = (cancelEvent: PointerEvent) => {
      if (!dragRef.current || cancelEvent.pointerId !== pointerId) return
      finishDrag(false)
    }
    const onKeyDown = (keyEvent: KeyboardEvent) => {
      if (keyEvent.key === 'Escape') {
        keyEvent.preventDefault()
        finishDrag(false)
      }
    }
    const onWindowBlur = () => finishDrag(false)

    const cleanup = () => {
      stopAutoScroll()
      document.body.classList.remove('is-dragging-account')
      window.removeEventListener('pointermove', onPointerMove)
      window.removeEventListener('pointerup', onPointerUp)
      window.removeEventListener('pointercancel', onPointerCancel)
      window.removeEventListener('keydown', onKeyDown, true)
      window.removeEventListener('blur', onWindowBlur)
    }

    dragRef.current = {
      pointerId,
      fromIndex,
      insertSlot: fromIndex,
      startY: event.clientY,
      lastClientY: event.clientY,
      startScrollTop,
      midpoints,
      scrollEl,
      handleEl,
      rafId: null,
      lastFrameTime: performance.now(),
      dropTop: null,
      cleanup,
    }

    try {
      handleEl.setPointerCapture(pointerId)
    } catch { /* ignore synthetic events */ }
    document.body.classList.add('is-dragging-account')
    window.addEventListener('pointermove', onPointerMove, { passive: false })
    window.addEventListener('pointerup', onPointerUp)
    window.addEventListener('pointercancel', onPointerCancel)
    window.addEventListener('keydown', onKeyDown, true)
    window.addEventListener('blur', onWindowBlur)
    setDragState({ fromIndex, insertSlot: fromIndex, offsetY: 0, dropTop: null })

    const tick = (now: number) => {
      const d = dragRef.current
      if (!d) return
      const dt = Math.min(48, Math.max(0, now - d.lastFrameTime)) / 1000
      d.lastFrameTime = now
      if (d.scrollEl) {
        const rect = d.scrollEl.getBoundingClientRect()
        const zone = Math.min(64, rect.height / 3)
        let speed = 0
        if (d.lastClientY < rect.top + zone) {
          const depth = Math.min(1.5, (rect.top + zone - d.lastClientY) / zone)
          speed = -420 * depth
        } else if (d.lastClientY > rect.bottom - zone) {
          const depth = Math.min(1.5, (d.lastClientY - (rect.bottom - zone)) / zone)
          speed = 420 * depth
        }
        if (speed !== 0) {
          const prevScroll = d.scrollEl.scrollTop
          d.scrollEl.scrollTop = prevScroll + speed * dt
          if (d.scrollEl.scrollTop !== prevScroll) {
            updateFromPointer(d.lastClientY)
          }
        }
      }
      d.rafId = window.requestAnimationFrame(tick)
    }
    dragRef.current.rafId = window.requestAnimationFrame(tick)
  }

  const handleReorderKeyDown = (event: React.KeyboardEvent<HTMLButtonElement>, index: number, key: string) => {
    if (!event.altKey) return
    if (event.key === 'ArrowUp' && index > 0) {
      event.preventDefault()
      applyReorder(index, index - 1, { focusKey: key })
    } else if (event.key === 'ArrowDown' && index < config.accounts.length - 1) {
      event.preventDefault()
      applyReorder(index, index + 1, { focusKey: key })
    }
  }

  const dropStyle = dragState && dragState.dropTop !== null
    ? ({ '--drop-top': `${dragState.dropTop}px` } as CSSProperties)
    : undefined

  return <div className="settings-section"><div className="section-title-row"><SectionTitle icon={<Server />} title="云端实例" subtitle="CLOUD INSTANCES" /><button className="button button--secondary button--small" onClick={add}><Plus />添加实例</button></div>
    <p className="sr-only" role="status" aria-live="polite">{announcement}</p>
    <div
      ref={listRef}
      className={`account-settings-list${dragState ? ' is-dragging' : ''}`}
      data-drop={dragState && dragState.dropTop !== null ? 'active' : undefined}
      style={dropStyle}
    >
      {config.accounts.length === 0 && <div className="subtle-empty"><Database />尚未配置实例</div>}
      {config.accounts.map((account, index) => {
        const key = itemKeys[index]
        const disabled = isProviderDisabled(providers, account.provider)
        const meta = providerMetaOf(providers, account.provider)
        const regionLabel = meta.regions.find((item) => item.value === account.region_id)?.label || account.region_id || '未选地域'
        const hasCredential = Boolean(account.access_key_id.trim() || account.secret_configured)
        const expanded = Boolean(expandedKeys[key])
        const isDragging = dragState?.fromIndex === index
        const displayName = account.remark || `实例 ${index + 1}`
        const cardStyle = isDragging ? ({ transform: `translateY(${dragState.offsetY}px)` } as CSSProperties) : undefined
        const bodyId = `account-editor-body-${key.replace(/[^a-zA-Z0-9_-]/g, '-')}`

        return (
          <div
            key={key}
            ref={(el) => {
              if (el) cardRefs.current.set(key, el)
              else cardRefs.current.delete(key)
            }}
            data-account-key={key}
            className={`account-editor${expanded ? ' is-expanded' : ''}${isDragging ? ' is-dragging' : ''}`}
            style={cardStyle}
          >
            <div className="account-editor__head">
              <button
                type="button"
                ref={(el) => {
                  if (el) handleRefs.current.set(key, el)
                  else handleRefs.current.delete(key)
                }}
                className="account-editor__handle"
                aria-label={`拖动排序 ${displayName}`}
                title="拖动排序（Alt+↑/↓ 调整顺序）"
                disabled={config.accounts.length < 2}
                onPointerDown={(event) => startDrag(event, index)}
                onKeyDown={(event) => handleReorderKeyDown(event, index, key)}
              >
                <GripVertical size={16} aria-hidden="true" />
              </button>
              <button
                type="button"
                className="account-editor__toggle"
                aria-expanded={expanded}
                aria-controls={bodyId}
                onClick={() => toggleExpanded(key)}
              >
                <div className="account-editor__summary">
                  <span className="account-editor__name">{displayName}</span>
                  <div className="account-editor__meta">
                    <span className="account-editor__chip">{meta.name}</span>
                    <span className="account-editor__chip">{regionLabel}</span>
                    {disabled ? (
                      <span className="account-editor__chip account-editor__chip--warn">扩展已停用</span>
                    ) : hasCredential ? (
                      <span className="account-editor__chip account-editor__chip--ok"><i aria-hidden="true" />已配置</span>
                    ) : (
                      <span className="account-editor__chip">待配置</span>
                    )}
                    {!disabled && account.schedule_enabled && (
                      <span className="account-editor__chip">定时</span>
                    )}
                  </div>
                </div>
                <ChevronDown className="account-editor__chevron" size={16} aria-hidden="true" />
              </button>
              <div className="account-editor__actions">
                <IconButton label="复制" title={disabled ? `${meta.name} 扩展已停用，已禁用复制` : '复制'} disabled={disabled} onClick={() => clone(index)}><Copy /></IconButton>
                <IconButton label="删除" tone="danger" onClick={() => remove(index)}><Trash2 /></IconButton>
              </div>
            </div>
            <div
              id={bodyId}
              className={`account-editor__body${expanded ? ' is-open' : ''}`}
              aria-hidden={!expanded}
              {...(!expanded ? ({ inert: '' } as Record<string, string>) : {})}
            >
              <div className="account-editor__body-inner">
                <AccountFields account={account} providers={providers} timezone={config.timezone} onChange={(next) => update(index, next)} />
              </div>
            </div>
          </div>
        )
      })}
    </div>
  </div>
}

function AccountFields({ account, timezone = 'Asia/Shanghai', onChange, compact = false, providers }: { account: Account; timezone?: string; onChange: (account: Account) => void; compact?: boolean; providers: ProviderMeta[] }) {
  const wantedProvider = (account.provider || '').trim() || 'aliyun_cdt'
  const isLightsail = wantedProvider === LIGHTSAIL_PROVIDER_ID
  const matchedProvider = providers.find((item) => item.id === wantedProvider)
  const providerDisabled = isProviderDisabled(providers, account.provider)
  const showProviderSelect = isLightsailEnabled(providers) || (!compact && isLightsail)
  const meta = providerMetaOf(providers, account.provider)
  const caps = meta.capabilities
  const fields = meta.credentials
  const regionOpts = regionOptions(meta)
  const disabledProviderName = matchedProvider ? matchedProvider.name : (isLightsail ? 'AWS 光帆' : wantedProvider)
  const providerSelectOptions = providerDisabled
    ? [{ value: wantedProvider, label: `${disabledProviderName}（扩展已停用）`, meta: wantedProvider }]
    : providerOptions(providers)
  const credentialField = (key: string): ReactElement => {
    const spec = fields.find((item) => item.key === key)
    const label = spec?.label || key
    const placeholder = spec?.placeholder || ''
    if (spec?.secret) {
      return <Field key={key} label={`${label}${account.secret_configured ? ' · 已配置' : ''}`}><input type="password" autoComplete="new-password" value={account.access_key_secret || ''} onChange={(event) => onChange({ ...account, access_key_secret: event.target.value })} placeholder={account.secret_configured ? '留空保持不变' : placeholder || '输入 Secret'} /></Field>
    }
    return <Field key={key} label={label}><input autoComplete="off" value={account.access_key_id} onChange={(event) => onChange({ ...account, access_key_id: event.target.value })} placeholder={placeholder} /></Field>
  }
  const credentialKeys = fields.map((item) => item.key)
  return <div className={`form-grid account-fields ${compact ? 'compact' : ''}`} data-provider={providerDisabled ? wantedProvider : meta.id}>
    {showProviderSelect && <SelectField label="云厂商" value={providerDisabled ? wantedProvider : meta.id} options={providerSelectOptions} disabled={providerDisabled} onChange={(value) => {
      if (value === meta.id) return
      const next = providerMetaOf(providers, value)
      // 切厂商时重置与旧厂商绑定的字段与已存凭据状态，避免跨厂商沿用 Secret 或带入无效地域 / 实例名。
      onChange({
        ...account,
        provider: value,
        access_key_secret: '',
        secret_configured: false,
        region_id: next.regions[0]?.value || '',
        instance_id: '',
        max_traffic: next.quota_mode === 'auto' ? 0 : (account.max_traffic > 0 ? account.max_traffic : 200),
        schedule_enabled: next.capabilities.scheduled_power ? account.schedule_enabled : false,
        keep_alive: next.capabilities.spot_keep_alive ? account.keep_alive : null,
        shutdown_mode: next.shutdown_mode_enabled ? account.shutdown_mode : '',
        site_type: next.site_type_enabled ? account.site_type : 'international',
      })
    }} />}
    {credentialKeys.includes('access_key_id') && credentialField('access_key_id')}
    {credentialKeys.includes('access_key_secret') && credentialField('access_key_secret')}    <Field label={meta.instance_label}><input value={account.instance_id} onChange={(event) => onChange({ ...account, instance_id: event.target.value })} placeholder={meta.instance_placeholder} /></Field>
    <SelectField label="地域" value={account.region_id} options={regionOpts} searchable searchPlaceholder="搜索地域名称或代码" onChange={(value) => onChange({ ...account, region_id: value })} />
    {meta.quota_mode === 'auto' ? (
      <Field label={account.max_traffic > 0 ? '流量额度（手动覆盖）' : '流量额度（自动识别）'}>
        {/* 0 表示「留空」：受控 number 输入框无法渲染空串，
            直接展示 0 会让人以为额度真的为 0 而不是自动识别。 */}
        <input
          type="number"
          min={0}
          value={account.max_traffic > 0 ? account.max_traffic : ''}
          onChange={(event) => onChange({ ...account, max_traffic: Number(event.target.value) || 0 })}
          placeholder={caps.quota_scope === 'instance' ? '自动识别套餐额度' : ''}
        />
        <span className="suffix">{caps.quota_unit}</span>
      </Field>
    ) : (
      <Field label="流量额度"><input type="number" min={1} value={account.max_traffic} onChange={(event) => onChange({ ...account, max_traffic: Number(event.target.value) })} /><span className="suffix">{caps.quota_unit}</span></Field>
    )}
    {meta.site_type_enabled && <SelectField label="站点类型" value={account.site_type} options={[{ value: 'china', label: '中国站', meta: 'CNY' }, { value: 'international', label: '国际站', meta: 'USD' }]} onChange={(value) => onChange({ ...account, site_type: value as Account['site_type'] })} />}
    <Field label="备注"><input value={account.remark} onChange={(event) => onChange({ ...account, remark: event.target.value })} placeholder="香港主节点" /></Field>
    {!caps.scheduled_power && <div className="field field--wide provider-note"><Info size={15} /><span>{meta.name} 不支持定时开关机（开关机会更换动态公网 IP），已自动隐藏该选项。</span></div>}
    {!caps.spot_keep_alive && <div className="field field--wide provider-note"><Info size={15} /><span>{meta.name} 不支持抢占式保活，已自动隐藏该选项。</span></div>}
    {caps.scheduled_power && (compact ? <>
      <ToggleRow title="每日定时开关机" icon={<Clock3 />} checked={account.schedule_enabled} onChange={(checked) => onChange({ ...account, schedule_enabled: checked })} />
      {account.schedule_enabled && <><TimePicker label="开机时间" value={account.start_time} onChange={(value) => onChange({ ...account, start_time: value })} /><TimePicker label="关机时间" value={account.stop_time} onChange={(value) => onChange({ ...account, stop_time: value })} /></>}
    </> : <div className="account-fields__full"><ScheduleOrchestrator enabled={account.schedule_enabled} mode={account.schedule_mode || ((account.start_cron || account.stop_cron) ? 'advanced' : 'simple')} startTime={account.start_time} stopTime={account.stop_time} startCron={account.start_cron || ''} stopCron={account.stop_cron || ''} timezone={timezone} onChange={(patch) => onChange({ ...account, ...patch })} />
      <div className="field">
        <label>参与日报推送</label>
        <Segmented
          value={account.daily_report == null ? 'default' : account.daily_report ? 'enabled' : 'disabled'}
          options={[
            ['default', '跟随全局'],
            ['enabled', '单独开启'],
            ['disabled', '单独关闭'],
          ]}
          onChange={(val) => onChange({
            ...account,
            daily_report: val === 'default' ? null : val === 'enabled',
          })}
        />
        {account.schedule_enabled && account.schedule_mode !== 'advanced' && <ScheduleReportNote stopTime={account.stop_time} />}
      </div>
      {(!account.schedule_enabled || account.schedule_mode === 'advanced') && (
        <div>
          <TimePicker label="日报推送时间" value={account.daily_report_time || '00:00'} onChange={(value) => onChange({ ...account, daily_report_time: value })} />
          <DailyReportNote time={account.daily_report_time} />
        </div>
      )}
    </div>)}
    {!caps.scheduled_power && !compact && <div className="account-fields__full"><div className="field">
      <label>参与日报推送</label>
      <Segmented
        value={account.daily_report == null ? 'default' : account.daily_report ? 'enabled' : 'disabled'}
        options={[
          ['default', '跟随全局'],
          ['enabled', '单独开启'],
          ['disabled', '单独关闭'],
        ]}
        onChange={(val) => onChange({
          ...account,
          daily_report: val === 'default' ? null : val === 'enabled',
        })}
      />
    </div>
    <TimePicker label="日报推送时间" value={account.daily_report_time || '00:00'} onChange={(value) => onChange({ ...account, daily_report_time: value })} />
    <DailyReportNote time={account.daily_report_time} />
    </div>}
  </div>
}

function ScheduleOrchestrator({ enabled, mode, startTime, stopTime, startCron, stopCron, timezone, onChange }: { enabled: boolean; mode: 'simple' | 'advanced'; startTime: string; stopTime: string; startCron: string; stopCron: string; timezone: string; onChange: (patch: Partial<Pick<Account, 'schedule_enabled' | 'schedule_mode' | 'start_time' | 'stop_time' | 'start_cron' | 'stop_cron'>>) => void }) {
  return <section className="schedule-orchestrator" aria-label="定时任务编排">
    <header className="schedule-orchestrator__head"><div className="schedule-orchestrator__title"><span><CalendarClock size={17} /></span><div><h3>定时任务编排</h3><p>{mode === 'simple' ? '按每日时间开机与关机' : '按 Cron 表达式执行开机与关机'}</p></div></div><label className="schedule-enabled"><span>启用</span><input type="checkbox" checked={enabled} onChange={(event) => onChange({ schedule_enabled: event.target.checked })} /><i><em /></i></label></header>
    <div className="schedule-orchestrator__mode" role="group" aria-label="定时任务模式" data-mode={mode}><span className="schedule-orchestrator__thumb" aria-hidden="true" /><button type="button" aria-pressed={mode === 'simple'} onClick={() => onChange({ schedule_mode: 'simple' })}>简单</button><button type="button" aria-pressed={mode === 'advanced'} onClick={() => onChange({ schedule_mode: 'advanced' })}>进阶</button></div>
    {enabled && (mode === 'simple' ? <div className="schedule-time-grid"><TimePicker label="开机时间" value={startTime} onChange={(value) => onChange({ start_time: value })} /><TimePicker label="关机时间" value={stopTime} onChange={(value) => onChange({ stop_time: value })} /></div> : <div className="cron-schedules"><CronScheduleEditor tone="start" label="定时开机" value={startCron} timezone={timezone} defaultCron="0 0 1 * *" onChange={(value) => onChange({ start_cron: value })} /><CronScheduleEditor tone="stop" label="定时关机" value={stopCron} timezone={timezone} defaultCron="0 0 15 * *" onChange={(value) => onChange({ stop_cron: value })} /></div>)}
  </section>
}

function CronScheduleEditor({ label, value, timezone, defaultCron, tone, onChange }: { label: string; value: string; timezone: string; defaultCron: string; tone: 'start' | 'stop'; onChange: (value: string) => void }) {
  const [dayOpen, setDayOpen] = useState(false)
  const [preview, setPreview] = useState<{ expression: string; mode: string; occurrences: string[] }>({ expression: '', mode: '', occurrences: [] })
  const [previewOpen, setPreviewOpen] = useState(false)
  const [previewError, setPreviewError] = useState('')
  const [previewBusy, setPreviewBusy] = useState(false)
  const [mode, setMode] = useState<'off' | 'daily' | 'weekly' | 'monthly' | 'custom'>(() => cronMode(value))
  const dayPanelRef = useRef<HTMLDivElement>(null)
  const previewSeqRef = useRef(0)
  const previewAbortRef = useRef<AbortController | null>(null)
  useEffect(() => { setMode(cronMode(value)); setDayOpen(false) }, [value])
  // 内联展开后滚入视野，避免底部编辑器被吸底保存栏裁切
  useEffect(() => {
    if (dayOpen) dayPanelRef.current?.scrollIntoView({ block: 'nearest', behavior: 'smooth' })
  }, [dayOpen])
  const parts = (value || defaultCron).trim().split(/\s+/)
  const minute = /^\d+$/.test(parts[0] || '') ? Number(parts[0]) : 0
  const hour = /^\d+$/.test(parts[1] || '') ? Number(parts[1]) : 0
  const time = `${String(hour).padStart(2, '0')}:${String(minute).padStart(2, '0')}`
  const day = parts[2] !== '*' && /^\d+$/.test(parts[2] || '') ? parts[2] : (defaultCron.split(/\s+/)[2] === '*' ? '1' : defaultCron.split(/\s+/)[2])
  const weekday = parts[4] !== '*' && /^\d$/.test(parts[4] || '') ? parts[4] : '1'
  const updateMode = (next: 'off' | 'daily' | 'weekly' | 'monthly' | 'custom') => {
    setMode(next)
    if (next === 'off') onChange('')
    else if (next !== 'custom') onChange(buildCron(next, time, day, weekday))
    else if (!value) onChange(defaultCron)
  }
  const updateTime = (next: string) => {
    const [nextHour, nextMinute] = next.split(':')
    onChange(buildCron(mode, next, day, weekday, Number(nextMinute), Number(nextHour)))
  }
  const updateDay = (next: string) => onChange(buildCron(mode, time, next, weekday))
  const updateWeekday = (next: string) => onChange(buildCron(mode, time, day, next))
  const weekdayOptions = ['1', '2', '3', '4', '5', '6', '0'].map((value) => ({
    value,
    label: value === '0' ? '周日' : `周${['一', '二', '三', '四', '五', '六'][Number(value) - 1]}`,
  }))
  const customFields = value.trim() ? value.trim().split(/\s+/) : []
  const customValid = customFields.length === 5 && customFields.every((field) => /^[\d*][\d*/,-]*$/.test(field))
  const fetchPreview = async (expression: string) => {
    // 取消上一次请求并用序列号兜底，避免慢请求覆盖新结果
    previewAbortRef.current?.abort()
    const controller = new AbortController()
    previewAbortRef.current = controller
    const seq = ++previewSeqRef.current
    setPreviewBusy(true)
    try {
      const result = await api<{ occurrences: string[] }>('/api/v1/schedules/preview', { method: 'POST', body: JSON.stringify({ expression, timezone, count: 3 }), signal: controller.signal })
      if (seq !== previewSeqRef.current) return
      setPreview({ expression, mode: cronMode(expression), occurrences: result.occurrences })
      setPreviewError('')
    } catch (error) {
      if (seq !== previewSeqRef.current || (error instanceof Error && error.name === 'AbortError')) return
      // 保留上次有效预览（降透明度展示），避免手写中途非法时面板跳动
      setPreviewError(error instanceof Error ? error.message : '表达式无法预览')
    } finally {
      if (seq === previewSeqRef.current) setPreviewBusy(false)
    }
  }
  const togglePreview = async () => {
    if (previewOpen) { setPreviewOpen(false); return }
    setPreviewOpen(true)
    if (!value.trim()) {
      setPreviewError('先选择或输入一个表达式')
      return
    }
    await fetchPreview(value)
  }
  // 预览展开时表达式变化（切周期/改时间/手写）实时刷新预期结果
  useEffect(() => {
    if (!previewOpen || !value.trim()) return
    // 切周期/改时间立即刷新，只有手写表达式防抖，避免旧结果停留
    const timer = setTimeout(() => { void fetchPreview(value) }, mode === 'custom' ? 300 : 0)
    return () => clearTimeout(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [value, previewOpen])
  return <div className="cron-editor">
    <div className="cron-editor__head">
      <i className={`cron-editor__dot cron-editor__dot--${tone}${mode === 'off' ? ' is-off' : ''}`} aria-hidden="true" />
      <label>{label}</label>
      {value && mode !== 'custom' && <code className="cron-chip">{value}</code>}
      {mode === 'off' ? <span className="cron-off-label">未开启</span> : <button type="button" className={`button button--small cron-preview-button${previewOpen ? ' is-open' : ''}`} disabled={previewBusy || !value} aria-expanded={previewOpen} onClick={() => void togglePreview()}>{previewBusy ? <LoaderCircle className="spin" /> : <CalendarClock />}{previewOpen ? '收起' : '预览'}</button>}
    </div>
    <Segmented value={mode} options={[['off', '关闭'], ['daily', '每天'], ['weekly', '每周'], ['monthly', '每月'], ['custom', '自定']]} onChange={(next) => updateMode(next as typeof mode)} />
    {mode === 'daily' && <div className="cron-param cron-param--time"><span><Clock3 size={16} aria-hidden="true" />执行时间</span><TimePicker label={`${label}时间`} value={time} onChange={updateTime} /></div>}
    {(mode === 'weekly' || mode === 'monthly') && <>
      <div className="cron-param-grid">
        <button type="button" className={`cron-day-trigger${dayOpen ? ' is-open' : ''}`} aria-expanded={dayOpen} onClick={() => setDayOpen((open) => !open)}><CalendarDays size={16} aria-hidden="true" /><span>{mode === 'monthly' ? `每月${day}日` : weekdayOptions.find((option) => option.value === weekday)?.label}</span><ChevronDown size={16} aria-hidden="true" /></button>
        <TimePicker label={`${label}时间`} value={time} onChange={updateTime} />
      </div>
      {dayOpen && (mode === 'weekly'
        ? <div className="cron-day-panel" ref={dayPanelRef}><span>选择每周执行日</span><div className="cron-weekday-strip">{weekdayOptions.map((option) => <button type="button" key={option.value} className={weekday === option.value ? 'active' : ''} aria-pressed={weekday === option.value} onClick={() => { updateWeekday(option.value); setDayOpen(false) }}>{option.label.replace('周', '')}</button>)}</div></div>
        : <div className="cron-day-panel" ref={dayPanelRef}><span>选择每月执行日期</span><div className="cron-monthday-grid">{Array.from({ length: 31 }, (_, index) => String(index + 1)).map((value) => <button type="button" key={value} className={day === value ? 'active' : ''} aria-pressed={day === value} onClick={() => { updateDay(value); setDayOpen(false) }}>{value}</button>)}</div></div>)}
    </>}
    {mode === 'custom' && <div className="cron-custom">
      <input className="cron-expression" aria-label={`${label}表达式`} value={value} placeholder="0 0 1 * *" onChange={(event) => onChange(event.target.value)} />
      <div className="cron-custom__meta">
        <span className="cron-field-chips">{['分', '时', '日', '月', '周'].map((field) => <i key={field}>{field}</i>)}</span>
        <span className={customValid ? 'cron-valid' : 'cron-invalid'}>{customValid ? '5 字段有效' : '需 5 个字段'}</span>
      </div>
    </div>}
    {previewOpen && <div className="cron-preview-panel">
      {preview.occurrences.length > 0 && <>
        <div className="cron-preview-panel__head"><span>预计接下来 3 次执行</span><code>{preview.expression}</code></div>
        <div className={`cron-preview-chips${previewError || previewBusy || preview.expression !== value ? ' is-stale' : ''}`}>{preview.occurrences.map((item, index) => <time key={item}>{formatOccurrence(item, timezone, preview.mode, index)}</time>)}</div>
      </>}
      {previewError
        ? <p className="cron-feedback cron-feedback--error"><AlertTriangle size={14} />{previewError}</p>
        : preview.occurrences.length === 0 && <p className="cron-feedback">正在计算…</p>}
    </div>}
  </div>
}

function formatOccurrence(value: string, timezone: string, mode: string, index: number) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  const parts = new Intl.DateTimeFormat('en-CA', { timeZone: timezone, year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23', weekday: 'short' }).formatToParts(date)
  const get = (type: string) => parts.find((part) => part.type === type)?.value || ''
  const clock = `${get('hour')}:${get('minute')}`
  const todayParts = new Intl.DateTimeFormat('en-CA', { timeZone: timezone, year: 'numeric', month: '2-digit', day: '2-digit' }).formatToParts(new Date())
  const tget = (type: string) => Number(todayParts.find((part) => part.type === type)?.value || 0)
  const diffDays = Math.round((Date.UTC(Number(get('year')), Number(get('month')) - 1, Number(get('day'))) - Date.UTC(tget('year'), tget('month') - 1, tget('day'))) / 86400000)
  const weekdayLabel = { Mon: '周一', Tue: '周二', Wed: '周三', Thu: '周四', Fri: '周五', Sat: '周六', Sun: '周日' }[get('weekday')] || ''
  if (mode === 'weekly') {
    const prefix = diffDays < 7 ? '下' : diffDays < 14 ? '下下' : `${Math.round(diffDays / 7)}周后 `
    return `${prefix}${weekdayLabel} ${clock}`
  }
  if (mode === 'monthly') {
    const monthDiff = (Number(get('year')) - tget('year')) * 12 + Number(get('month')) - tget('month')
    const prefix = monthDiff <= 0 ? '本月' : monthDiff === 1 ? '下月' : `${monthDiff}个月后 `
    return `${prefix}${Number(get('day'))}日 ${clock}`
  }
  const prefix = diffDays <= 0 ? '今天' : diffDays === 1 ? '明天' : diffDays === 2 ? '后天' : diffDays <= 7 ? `${diffDays}天后` : `${Number(get('month'))}月${Number(get('day'))}日`
  return `${prefix} ${clock}`
}

function cronMode(value: string): 'off' | 'daily' | 'weekly' | 'monthly' | 'custom' {
  if (typeof value !== 'string' || !value.trim()) return 'off'
  const fields = value.trim().split(/\s+/)
  if (fields.length !== 5 || !/^\d+$/.test(fields[0]) || !/^\d+$/.test(fields[1]) || fields[3] !== '*') return 'custom'
  if (/^\d+$/.test(fields[2]) && fields[4] === '*') return 'monthly'
  if (fields[2] === '*' && /^\d$/.test(fields[4])) return 'weekly'
  if (fields[2] === '*' && fields[4] === '*') return 'daily'
  return 'custom'
}

function buildCron(mode: 'daily' | 'weekly' | 'monthly' | 'custom' | 'off', time: string, day: string, weekday: string, minute?: number, hour?: number) {
  const [parsedHour = '00', parsedMinute = '00'] = time.split(':')
  const hourValue = String(hour ?? Number(parsedHour)).padStart(2, '0')
  const minuteValue = String(minute ?? Number(parsedMinute)).padStart(2, '0')
  if (mode === 'monthly') return `${Number(minuteValue)} ${Number(hourValue)} ${day} * *`
  if (mode === 'weekly') return `${Number(minuteValue)} ${Number(hourValue)} * * ${weekday}`
  return `${Number(minuteValue)} ${Number(hourValue)} * * *`
}

function formatScheduleTime(value: string, timezone: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : new Intl.DateTimeFormat('sv-SE', { timeZone: timezone, year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }).format(date)
}

function ScheduleReportNote({ stopTime }: { stopTime: string }) {
  return <p className="report-time-note"><Info size={15} aria-hidden="true" /><span>参与日报时，将在{stopTime ? <>每日 <strong>{stopTime}</strong> 关机时</> : '每日关机时'}单独推送本次运行的流量与账单。</span></p>
}

function DailyReportNote({ time }: { time?: string }) {
  return <p className="report-time-note"><Info size={15} aria-hidden="true" /><span>每日 <strong>{time || '00:00'}</strong> 推送前 24 小时的流量与账单；同一时间的普通日报合并发送。</span></p>
}

const gotifyPriorityOptions: SelectOption[] = [
  { value: '', label: '使用应用默认' },
  { value: '0', label: '0', meta: '无通知' },
  { value: '1', label: '1' },
  { value: '2', label: '2' },
  { value: '3', label: '3' },
  { value: '4', label: '4', meta: '响铃' },
  { value: '5', label: '5', meta: '响铃' },
  { value: '6', label: '6', meta: '响铃' },
  { value: '7', label: '7', meta: '响铃' },
  { value: '8', label: '8', meta: '响铃+振动' },
  { value: '9', label: '9', meta: '响铃+振动' },
  { value: '10', label: '10', meta: '响铃+振动' },
]

const barkLevelOptions: SelectOption[] = [
  { value: '', label: '默认' },
  { value: 'active', label: '主动', meta: 'active' },
  { value: 'timeSensitive', label: '时效性', meta: 'timeSensitive' },
  { value: 'passive', label: '被动', meta: 'passive' },
]

function notificationChannelIcon(id: NotificationChannelId) {
  if (id === 'email') return <Mail size={18} aria-hidden="true" />
  if (id === 'telegram') return <Zap size={18} aria-hidden="true" />
  if (id === 'gotify') return <Radio size={18} aria-hidden="true" />
  if (id === 'bark') return <BellRing size={18} aria-hidden="true" />
  if (id === 'wxpusher') return <MessageSquare size={18} aria-hidden="true" />
  if (id === 'dingtalk') return <Bot size={18} aria-hidden="true" />
  if (id === 'wecom') return <Building2 size={18} aria-hidden="true" />
  return <Webhook size={18} aria-hidden="true" />
}

function NotificationSettings({ config, onChange, notify }: { config: Config; onChange: (config: Config) => void; notify: (message: string, tone?: Toast['tone']) => void }) {
  const [channel, setChannel] = useState<NotificationChannelId>('email')
  const [mobileView, setMobileView] = useState<'list' | 'detail'>('list')
  const [isMobile, setIsMobile] = useState(() => typeof window !== 'undefined' && window.matchMedia('(max-width: 640px)').matches)
  const [testingByChannel, setTestingByChannel] = useState<Partial<Record<NotificationChannelId, boolean>>>({})
  const [testingDaily, setTestingDaily] = useState(false)
  const webhookBodyRef = useRef<HTMLTextAreaElement>(null)
  const detailHeadingRef = useRef<HTMLHeadingElement>(null)
  const channelButtonRefs = useRef<Partial<Record<NotificationChannelId, HTMLButtonElement | null>>>({})

  useEffect(() => {
    const mq = window.matchMedia('(max-width: 640px)')
    const sync = () => setIsMobile(mq.matches)
    sync()
    mq.addEventListener('change', sync)
    return () => mq.removeEventListener('change', sync)
  }, [])

  const n = normalizeNotifications(config.notifications)
  const visibleGroups = getVisibleNotificationGroups()
  const summary = getNotificationSummary(n)
  const activeMeta = getNotificationChannelMeta(channel)
  const activeStatus = getNotificationChannelStatus(activeMeta, n)
  const legacyMigration = detectLegacyWebhookMigration(n)
  const legacyMeta = legacyMigration ? getNotificationChannelMeta(legacyMigration) : null
  const showMigrationBanner = Boolean(legacyMigration && (channel === 'webhook' || channel === legacyMigration))
  const dailyDisabled = testingDaily || summary.readyCount === 0
  const dailySubtext = summary.readyCount > 0
    ? `将发往：${summary.readyChannels.map((item) => item.label).join('、')}`
    : '请先启用至少一个配置完整的通道'

  const updateChannel = <K extends NotificationChannelId>(id: K, patch: Partial<Config['notifications'][K]>) => {
    onChange({
      ...config,
      notifications: {
        ...n,
        [id]: { ...n[id], ...patch },
      },
    })
  }
  const updateWebhook = (patch: Partial<typeof n.webhook>) => updateChannel('webhook', patch)
  const updateGotify = (patch: Partial<typeof n.gotify>) => updateChannel('gotify', patch)
  const updateBark = (patch: Partial<typeof n.bark>) => updateChannel('bark', patch)
  const updateWxPusher = (patch: Partial<typeof n.wxpusher>) => updateChannel('wxpusher', patch)
  const updateDingTalk = (patch: Partial<typeof n.dingtalk>) => updateChannel('dingtalk', patch)
  const updateWeCom = (patch: Partial<typeof n.wecom>) => updateChannel('wecom', patch)

  const selectChannel = (id: NotificationChannelId) => {
    setChannel(id)
    if (isMobile) {
      setMobileView('detail')
      window.requestAnimationFrame(() => detailHeadingRef.current?.focus())
    }
  }
  const prefillLegacyMigration = (target: LegacyMigrationChannelId) => {
    const targetMeta = getNotificationChannelMeta(target)
    const parsed = parseLegacyWebhookForChannel(target, n.webhook)
    if (parsed.ok) {
      if (parsed.channel === 'bark') updateBark(parsed.patch)
      else if (parsed.channel === 'dingtalk') updateDingTalk(parsed.patch)
      else if (parsed.channel === 'wxpusher') updateWxPusher({ ...parsed.patch, mode: 'app' })
      else updateWeCom(parsed.patch)
    } else if (target === 'wxpusher') {
      updateWxPusher({ mode: 'app' })
    }
    selectChannel(target)
    if (!parsed.ok) {
      notify(
        target === 'wxpusher'
          ? '未能自动解析旧版 WxPusher Webhook 配置，已切换到应用推送模式，请手动填写'
          : `未能自动解析旧版 ${targetMeta.label} Webhook 配置，请手动填写`,
        'info',
      )
      return
    }
    if (parsed.channel === 'wxpusher') {
      const missingAppToken = !parsed.patch.app_token && !n.wxpusher.app_token_configured
      const missingUIDs = !parsed.patch.uids
      if (missingAppToken || missingUIDs) {
        const missingLabel = [missingAppToken && 'App Token', missingUIDs && 'UID 列表'].filter(Boolean).join('、')
        notify(`已切换到 WxPusher 应用推送模式并预填可解析字段；${missingLabel}未能自动提取，请手动填写`, 'info')
        return
      }
    }
    if (parsed.channel === 'dingtalk' && n.webhook.secret_configured && !parsed.patch.secret) {
      notify('已预填钉钉 Access Token；原加签密钥已加密保存无法读取，请手动补填后核对并测试', 'info')
      return
    }
    notify(`已预填 ${targetMeta.label} 字段（未保存、未关闭旧 Webhook），请核对参数并测试后再保存`, 'info')
  }
  const backToList = () => {
    setMobileView('list')
    window.requestAnimationFrame(() => channelButtonRefs.current[channel]?.focus())
  }

  const testDailyReport = async () => {
    setTestingDaily(true)
    try {
      await api('/api/v1/notifications/daily-report', {
        method: 'POST',
        body: JSON.stringify({ notifications: n }),
      })
      notify('日报测试已发送至已启用的通知渠道', 'success')
    } catch (error) {
      notify(error instanceof Error ? error.message : '发送日报测试失败', 'error')
    } finally {
      setTestingDaily(false)
    }
  }

  const testChannel = async (target: NotificationChannelId) => {
    const meta = getNotificationChannelMeta(target)
    setTestingByChannel((current) => ({ ...current, [target]: true }))
    try {
      // Send the unsaved form; do not enqueue preview credentials into a persistent job.
      await api(`/api/v1/notifications/test/${target}`, {
        method: 'POST',
        body: JSON.stringify({ notifications: { [target]: n[target] } }),
      })
      notify(meta.testAcceptedHint, 'success')
    } catch (error) {
      notify(error instanceof Error ? `${meta.label} 测试失败：${error.message}` : `${meta.label} 测试失败`, 'error')
    } finally {
      setTestingByChannel((current) => ({ ...current, [target]: false }))
    }
  }

  const activeTesting = Boolean(testingByChannel[activeMeta.id])
  const wxPusherMode = n.wxpusher.mode === 'app' ? 'app' : 'spt'
  const gotifyPriorityValue = n.gotify.priority === undefined || n.gotify.priority === null ? '' : String(n.gotify.priority)
  const dailyButton = (
    <button type="button" className="button button--secondary button--small" disabled={dailyDisabled} onClick={() => void testDailyReport()}>
      {testingDaily ? <LoaderCircle className="spin" aria-hidden="true" /> : <FileText aria-hidden="true" />}
      <span>发送日报测试</span>
    </button>
  )

  return (
    <div className="settings-section notify-section" data-mobile-view={mobileView}>
      <header className="notify-header">
        <div className="notify-header__main">
          <SectionTitle icon={<Bell />} title="通知通道" subtitle="DELIVERY CHANNELS" />
          <p className="notify-summary" aria-live="polite">
            {summary.readyCount === 0 && summary.incompleteCount === 0 ? (
              <span className="notify-summary__item notify-summary__item--muted"><i className="notify-dot" aria-hidden="true" />0 就绪 · 尚未启用通道</span>
            ) : (
              <>
                <span className="notify-summary__item notify-summary__item--ready"><i className="notify-dot notify-dot--ready" aria-hidden="true" />{summary.readyCount} 就绪</span>
                {summary.incompleteCount > 0 && (
                  <>
                    <span className="notify-summary__sep" aria-hidden="true">·</span>
                    <span className="notify-summary__item notify-summary__item--incomplete"><i className="notify-dot notify-dot--incomplete" aria-hidden="true" />{summary.incompleteCount} 缺配置</span>
                  </>
                )}
              </>
            )}
          </p>
        </div>
        <div className="notify-header__daily">
          {dailyButton}
          <p className="notify-header__daily-note">{dailySubtext}</p>
        </div>
      </header>

      <div className="notify-layout" data-mobile-view={mobileView}>
        <nav className="notify-sidebar" aria-label="通知通道列表">
          {visibleGroups.map(({ group, channels }) => (
            <div className="notify-group" key={group.id}>
              {group.dividerBefore && <div className="notify-group__divider" role="separator" />}
              {group.label && <p className="notify-group__label">{group.label}</p>}
              {channels.map((meta) => {
                const status = getNotificationChannelStatus(meta, n)
                const active = meta.id === channel
                return (
                  <button
                    type="button"
                    key={meta.id}
                    ref={(element) => { channelButtonRefs.current[meta.id] = element }}
                    className={`notify-channel-item ${active ? 'is-active' : ''}`}
                    aria-current={active && !isMobile ? 'true' : undefined}
                    onClick={() => selectChannel(meta.id)}
                  >
                    <i className={`notify-dot notify-dot--${status.tone}`} aria-hidden="true" />
                    <span className="notify-channel-item__main">
                      <strong>{meta.label}</strong>
                      <span className={`notify-channel-item__status notify-channel-item__status--${status.tone}`}>{status.label}</span>
                    </span>
                    <ChevronRight size={15} className="notify-channel-item__arrow" aria-hidden="true" />
                  </button>
                )
              })}
            </div>
          ))}
          <div className="notify-mobile-daily">
            {dailyButton}
            <p>{dailySubtext}</p>
          </div>
        </nav>

        <section className="notify-detail" aria-label={`${activeMeta.label} 配置`}>
          <header className="notify-detail__head">
            <button type="button" className="notify-back-btn" onClick={backToList}>
              <ArrowLeft size={16} aria-hidden="true" />
              <span>全部通道</span>
            </button>
            <div className="notify-detail__identity">
              <span className="notify-detail__icon">{notificationChannelIcon(activeMeta.id)}</span>
              <div className="notify-detail__title">
                <div className="notify-detail__name-row">
                  <h3 ref={detailHeadingRef} tabIndex={-1}>{activeMeta.label}</h3>
                  <span className={`notify-status-badge notify-status-badge--${activeStatus.tone}`}>
                    <i className={`notify-dot notify-dot--${activeStatus.tone}`} aria-hidden="true" />
                    {activeStatus.label}
                  </span>
                </div>
                <p>{activeMeta.description}</p>
              </div>
            </div>
            <label className="schedule-enabled notify-detail__toggle">
              <span>启用</span>
              <input
                type="checkbox"
                checked={activeStatus.isEnabled}
                aria-label={`启用 ${activeMeta.label}`}
                onChange={(event) => updateChannel(activeMeta.id, { enabled: event.target.checked })}
              />
              <i><em /></i>
            </label>
          </header>

          <div className="notify-detail__body" key={channel} data-motion-tab>
            {showMigrationBanner && legacyMigration && legacyMeta && (
              <div className="notify-migration-banner" role="note">
                <div className="notify-migration-banner__main">
                  <AlertTriangle size={16} aria-hidden="true" />
                  <div className="notify-migration-banner__copy">
                    <p className="notify-migration-banner__text">
                      检测到旧版 {legacyMeta.label} Webhook，凭据以明文存放在 URL/Body 中。建议迁移到独立渠道，获得加密保存与受理校验。
                    </p>
                    <p className="notify-migration-banner__steps">
                      后续步骤：核对参数 → 发送测试确认收件 → 保存更改 → 手动关闭并清空旧 Webhook，并请轮换曾明文存放的令牌。
                    </p>
                  </div>
                </div>
                <button
                  type="button"
                  className="button button--secondary button--small notify-migration-banner__action"
                  onClick={() => prefillLegacyMigration(legacyMigration)}
                >
                  <span>预填到 {legacyMeta.label}</span>
                  {channel === 'webhook' && <ArrowRight size={14} aria-hidden="true" />}
                </button>
              </div>
            )}

            {channel === 'email' && (
              <div className="form-grid settings-form">
                <Field label="接收邮箱"><input type="email" autoComplete="email" value={n.email.to} onChange={(event) => updateChannel('email', { to: event.target.value })} /></Field>
                <Field label="SMTP Host"><input autoComplete="off" spellCheck={false} value={n.email.host} onChange={(event) => updateChannel('email', { host: event.target.value })} /></Field>
                <Field label="端口"><input type="number" value={n.email.port} onChange={(event) => updateChannel('email', { port: Number(event.target.value) })} /></Field>
                <SelectField label="安全模式" value={n.email.security} options={[{ value: 'ssl', label: 'SSL' }, { value: 'tls', label: 'STARTTLS' }, { value: 'none', label: '无' }]} onChange={(value) => updateChannel('email', { security: value })} />
                <Field label="用户名"><input autoComplete="username" spellCheck={false} value={n.email.username} onChange={(event) => updateChannel('email', { username: event.target.value })} /></Field>
                <Field label={`密码${n.email.password_configured ? ' · 已配置' : ''}`}><input type="password" autoComplete="new-password" value={n.email.password || ''} placeholder={n.email.password_configured ? '留空保持不变' : ''} onChange={(event) => updateChannel('email', { password: event.target.value })} /></Field>
              </div>
            )}

            {channel === 'telegram' && (
              <div className="form-grid settings-form">
                <Field label={`Bot Token${n.telegram.token_configured ? ' · 已配置' : ''}`}><input type="password" autoComplete="new-password" value={n.telegram.token || ''} placeholder={n.telegram.token_configured ? '留空保持不变' : ''} onChange={(event) => updateChannel('telegram', { token: event.target.value })} /></Field>
                <Field label="Chat ID"><input autoComplete="off" spellCheck={false} value={n.telegram.chat_id} onChange={(event) => updateChannel('telegram', { chat_id: event.target.value })} /></Field>
                <SelectField label="代理类型" value={n.telegram.proxy_type} options={[{ value: 'none', label: '直连' }, { value: 'custom', label: '自定义反代' }, { value: 'socks5', label: 'SOCKS5' }]} onChange={(value) => updateChannel('telegram', { proxy_type: value })} />
                {n.telegram.proxy_type === 'custom' && (
                  <Field label="反代 URL"><input type="url" autoComplete="off" spellCheck={false} value={n.telegram.proxy_url} onChange={(event) => updateChannel('telegram', { proxy_url: event.target.value })} /></Field>
                )}
                {n.telegram.proxy_type === 'socks5' && (
                  <>
                    <Field label="代理 IP"><input autoComplete="off" spellCheck={false} value={n.telegram.proxy_ip} onChange={(event) => updateChannel('telegram', { proxy_ip: event.target.value })} /></Field>
                    <Field label="代理端口"><input autoComplete="off" inputMode="numeric" value={n.telegram.proxy_port} onChange={(event) => updateChannel('telegram', { proxy_port: event.target.value })} /></Field>
                    <Field label="代理账号"><input autoComplete="off" spellCheck={false} value={n.telegram.proxy_user} onChange={(event) => updateChannel('telegram', { proxy_user: event.target.value })} /></Field>
                    <Field label={`代理密码${n.telegram.proxy_password_configured ? ' · 已配置' : ''}`}><input type="password" autoComplete="new-password" value={n.telegram.proxy_pass || ''} placeholder={n.telegram.proxy_password_configured ? '留空保持不变' : '可选'} onChange={(event) => updateChannel('telegram', { proxy_pass: event.target.value })} /></Field>
                  </>
                )}
              </div>
            )}

            {channel === 'gotify' && (
              <>
                <div className="form-grid settings-form">
                  <Field
                    label="服务器地址"
                    className="field--wide"
                    note="支持自建与内网 http 地址，例如 http://192.168.1.10:8080"
                  >
                    <input
                      type="url"
                      autoComplete="off"
                      spellCheck={false}
                      value={n.gotify.server_url}
                      placeholder="https://gotify.example.com"
                      onChange={(event) => updateGotify({ server_url: event.target.value })}
                    />
                  </Field>
                  <Field label={`应用令牌${n.gotify.token_configured ? ' · 已配置' : ''}`}>
                    <input
                      type="password"
                      autoComplete="new-password"
                      value={n.gotify.token || ''}
                      placeholder={n.gotify.token_configured ? '留空保持不变' : '输入 Gotify 应用令牌'}
                      onChange={(event) => updateGotify({ token: event.target.value })}
                    />
                  </Field>
                  <SelectField
                    label="优先级"
                    value={gotifyPriorityValue}
                    options={gotifyPriorityOptions}
                    onChange={(value) => updateGotify({ priority: value === '' ? undefined : Number(value) })}
                  />
                </div>
                <p className="report-time-note">
                  <Info size={15} aria-hidden="true" />
                  <span>应用令牌通过 <strong>X-Gotify-Key</strong> 请求头发送，不会进入 URL 或日志；优先级 0 无通知、4–7 响铃、8–10 响铃+振动，留空使用应用默认。</span>
                </p>
              </>
            )}

            {channel === 'bark' && (
              <>
                <div className="form-grid settings-form">
                  <Field
                    label="服务器地址"
                    className="field--wide"
                    note="留空使用官方服务，自托管可填内网 http 地址，例如 http://192.168.1.10:8080"
                  >
                    <input
                      type="url"
                      autoComplete="off"
                      spellCheck={false}
                      value={n.bark.server_url}
                      placeholder="https://api.day.app"
                      onChange={(event) => updateBark({ server_url: event.target.value })}
                    />
                  </Field>
                  <Field label={`Device Key${n.bark.device_key_configured ? ' · 已配置' : ''}`} className="field--wide">
                    <input
                      type="password"
                      autoComplete="new-password"
                      value={n.bark.device_key || ''}
                      placeholder={n.bark.device_key_configured ? '留空保持不变' : '输入 Bark Device Key'}
                      onChange={(event) => updateBark({ device_key: event.target.value })}
                    />
                  </Field>
                  <Field label="分组">
                    <input
                      autoComplete="off"
                      spellCheck={false}
                      value={n.bark.group}
                      placeholder="CDT Monitor"
                      onChange={(event) => updateBark({ group: event.target.value })}
                    />
                  </Field>
                  <Field label="提示音">
                    <input
                      autoComplete="off"
                      spellCheck={false}
                      value={n.bark.sound}
                      placeholder="可选，例如 alarm"
                      onChange={(event) => updateBark({ sound: event.target.value })}
                    />
                  </Field>
                  <SelectField
                    label="通知级别"
                    value={n.bark.level}
                    options={barkLevelOptions}
                    onChange={(value) => updateBark({ level: value })}
                  />
                </div>
                <p className="report-time-note">
                  <Info size={15} aria-hidden="true" />
                  <span>正文超长时将自动截断以适配推送限制；通知级别选择「默认」时不传 level 参数；测试显示已受理后请在客户端核对收件。</span>
                </p>
              </>
            )}

            {channel === 'wxpusher' && (
              <>
                <div className="notify-mode-switch">
                  <Segmented
                    value={wxPusherMode}
                    options={[['spt', '个人推送 SPT'], ['app', '应用推送 AppToken']]}
                    onChange={(value) => updateWxPusher({ mode: value === 'app' ? 'app' : 'spt' })}
                  />
                </div>
                {wxPusherMode === 'spt' ? (
                  <div className="form-grid settings-form">
                    <Field label={`个人推送令牌 SPT${n.wxpusher.spt_configured ? ' · 已配置' : ''}`} className="field--wide">
                      <input
                        type="password"
                        autoComplete="new-password"
                        value={n.wxpusher.spt || ''}
                        placeholder={n.wxpusher.spt_configured ? '留空保持不变' : '在 WxPusher 客户端获取 SPT'}
                        onChange={(event) => updateWxPusher({ spt: event.target.value })}
                      />
                    </Field>
                  </div>
                ) : (
                  <div className="form-grid settings-form">
                    <Field
                      label={`App Token${n.wxpusher.app_token_configured ? ' · 已配置' : ''}`}
                      className="field--wide"
                      note="AT_ 开头，在 WxPusher 应用后台获取"
                    >
                      <input
                        type="password"
                        autoComplete="new-password"
                        value={n.wxpusher.app_token || ''}
                        placeholder={n.wxpusher.app_token_configured ? '留空保持不变' : '输入 AT_ 开头的 App Token'}
                        onChange={(event) => updateWxPusher({ app_token: event.target.value })}
                      />
                    </Field>
                    <Field
                      label="UID 列表"
                      className="field--wide"
                      note="每行一个 UID_ 开头，也支持逗号分隔"
                    >
                      <textarea
                        rows={4}
                        autoComplete="off"
                        spellCheck={false}
                        value={n.wxpusher.uids || ''}
                        placeholder={'UID_xxxxxxxx\nUID_yyyyyyyy'}
                        onChange={(event) => updateWxPusher({ uids: event.target.value })}
                      />
                    </Field>
                  </div>
                )}
                <p className="report-time-note">
                  <Info size={15} aria-hidden="true" />
                  <span>
                    {wxPusherMode === 'app'
                      ? '应用推送适合多收件人场景，个人推送免建应用；切换模式不会清空另一侧已填字段。测试显示已受理后请在客户端核对收件。'
                      : '个人推送免建应用，适合单人极简接收；应用推送适合多收件人场景。切换模式不会清空另一侧已填字段，测试显示已受理后请在客户端核对收件。'}
                  </span>
                </p>
              </>
            )}

            {channel === 'dingtalk' && (
              <>
                <div className="form-grid settings-form">
                  <Field label={`Access Token${n.dingtalk.access_token_configured ? ' · 已配置' : ''}`} className="field--wide">
                    <input
                      type="password"
                      autoComplete="new-password"
                      value={n.dingtalk.access_token || ''}
                      placeholder={n.dingtalk.access_token_configured ? '留空保持不变' : '输入钉钉机器人 Access Token'}
                      onChange={(event) => updateDingTalk({ access_token: event.target.value })}
                    />
                  </Field>
                  <Field label={`加签密钥 Secret${n.dingtalk.secret_configured ? ' · 已配置' : ''}`} className="field--wide">
                    <input
                      type="password"
                      autoComplete="new-password"
                      value={n.dingtalk.secret || ''}
                      placeholder={n.dingtalk.secret_configured ? '留空保持不变' : '可选，例如 SEC…'}
                      onChange={(event) => updateDingTalk({ secret: event.target.value })}
                    />
                  </Field>
                </div>
                <p className="report-time-note">
                  <Info size={15} aria-hidden="true" />
                  <span>未填加签密钥时，钉钉安全设置需选 IP 白名单或添加关键词 <strong>CDT</strong>；限频 20 条/分钟，测试显示已受理后请在群聊核对收件。</span>
                </p>
              </>
            )}

            {channel === 'wecom' && (
              <>
                <div className="form-grid settings-form">
                  <Field label={`Webhook Key${n.wecom.key_configured ? ' · 已配置' : ''}`} className="field--wide">
                    <input
                      type="password"
                      autoComplete="new-password"
                      value={n.wecom.key || ''}
                      placeholder={n.wecom.key_configured ? '留空保持不变' : '输入企业微信群机器人 Key'}
                      onChange={(event) => updateWeCom({ key: event.target.value })}
                    />
                  </Field>
                </div>
                <p className="report-time-note">
                  <Info size={15} aria-hidden="true" />
                  <span>文本上限 2048 字节，日报超长自动截断，完整内容看控制台/邮件；限频 20 条/分钟，测试显示已受理后请在群聊核对收件。</span>
                </p>
              </>
            )}

            {channel === 'webhook' && (
              <div className="form-grid settings-form">
                  <Field label="Webhook URL" className="field--wide">
                    <input type="url" autoComplete="off" spellCheck={false} value={n.webhook.url} onChange={(event) => updateWebhook({ url: event.target.value })} />
                  </Field>
                  {n.webhook.provider === 'dingtalk' && (
                    <Field label={`钉钉加签密钥${n.webhook.secret_configured ? ' · 已配置' : ''}`} className="field--wide">
                      <input type="password" autoComplete="new-password" value={n.webhook.secret || ''} placeholder={n.webhook.secret_configured ? '留空保持不变' : '可选'} onChange={(event) => updateWebhook({ secret: event.target.value })} />
                    </Field>
                  )}
                  <SelectField label="请求方式" value={n.webhook.method} options={[{ value: 'GET', label: 'GET' }, { value: 'POST', label: 'POST' }]} onChange={(value) => updateWebhook({ method: value })} />
                  <SelectField label="请求类型" value={n.webhook.request_type} options={[{ value: 'JSON', label: 'JSON' }, { value: 'FORM', label: 'FORM' }]} onChange={(value) => updateWebhook({ request_type: value })} />
                  <Field label="自定义 Headers" className="field--wide">
                    <textarea value={n.webhook.headers || ''} onChange={(event) => updateWebhook({ headers: event.target.value })} placeholder='{"Authorization":"Bearer …"}' />
                  </Field>
                  <div className="webhook-body-group field--wide">
                    <WebhookVariablePicker
                      method={n.webhook.method}
                      textareaRef={webhookBodyRef}
                      body={n.webhook.body}
                      onBodyChange={(body) => updateWebhook({ body })}
                    />
                    <Field label="Body 模板" className="field--wide">
                      <textarea ref={webhookBodyRef} value={n.webhook.body} onChange={(event) => updateWebhook({ body: event.target.value })} placeholder='{"title":"#TITLE#","message":"#MSG#"}' />
                    </Field>
                  </div>
              </div>
            )}

            {activeStatus.tone === 'incomplete' && (
              <p className="notify-missing-note" role="status">
                <AlertTriangle size={15} aria-hidden="true" />
                <span>已启用，但仍需填写：<strong>{activeStatus.missing.join('、')}</strong></span>
              </p>
            )}
          </div>

          <footer className="notify-detail__footer">
            <span className="notify-detail__hint">使用当前未保存配置</span>
            <button type="button" className="button button--secondary button--small" disabled={activeTesting} onClick={() => void testChannel(activeMeta.id)}>
              {activeTesting ? <LoaderCircle className="spin" aria-hidden="true" /> : <Send size={15} aria-hidden="true" />}
              <span>测试 {activeMeta.label}</span>
            </button>
          </footer>
        </section>
      </div>
    </div>
  )
}

function WebhookVariablePicker({ method, textareaRef, body, onBodyChange }: { method: string; textareaRef: RefObject<HTMLTextAreaElement>; body: string; onBodyChange: (body: string) => void }) {
  if (method.toUpperCase() === 'GET') {
    return (
      <p className="webhook-variables--muted">
        GET 请求不使用 Body；如需传参，可将 <code>#TITLE#</code>、<code>#MSG#</code> 等变量直接写入 URL 查询参数。
      </p>
    )
  }
  const variables = [
    ['#TITLE#', '标题'], ['#MSG#', '消息'], ['#ACCOUNT#', '账号 ID'], ['#TRAFFIC#', '流量 GB'],
    ['#MAX_TRAFFIC#', '阈值 %'], ['#INSTANCE#', '实例 ID'], ['#STATUS#', '实例状态'], ['#TYPE#', '事件类型'],
    ['#CREATED_AT#', 'UTC 时间'],
  ]
  const insert = (value: string) => {
    const textarea = textareaRef.current
    const hasRange = textarea && typeof textarea.selectionStart === 'number' && typeof textarea.selectionEnd === 'number'
    const start = hasRange ? Math.max(0, Math.min(body.length, textarea.selectionStart)) : body.length
    const end = hasRange ? Math.max(start, Math.min(body.length, textarea.selectionEnd)) : body.length
    const next = body.slice(0, start) + value + body.slice(end)
    onBodyChange(next)
    const caret = start + value.length
    window.requestAnimationFrame(() => {
      const el = textareaRef.current
      if (!el) return
      el.focus()
      el.setSelectionRange(caret, caret)
    })
  }
  return (
    <div className="webhook-variables">
      <div className="webhook-variables__head">
        <span>可用变量</span>
        <small>点击插入到光标位置，也可直接写入 URL</small>
      </div>
      <div className="webhook-variables__list">
        {variables.map(([value, label]) => (
          <button
            type="button"
            key={value}
            onMouseDown={(event) => event.preventDefault()}
            onClick={() => insert(value)}
            title={`插入 ${value}`}
          >
            <code>{value}</code>
            <span>{label}</span>
          </button>
        ))}
      </div>
    </div>
  )
}

function APIKeySettings({ notify }: { notify: (message: string, tone?: Toast['tone']) => void }) {
  const [keys, setKeys] = useState<APIKeyRecord[]>([])
  const [name, setName] = useState('桌面小组件')
  const [scopes, setScopes] = useState(['widget:read'])
  const [token, setToken] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const load = useCallback(async () => {
    setLoading(true)
    setError('')
    try {
      const value = await api<{ keys?: APIKeyRecord[] }>('/api/v1/api-keys')
      setKeys(Array.isArray(value.keys) ? value.keys.filter((key) => !key.revoked_at) : [])
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : 'API Key 列表加载失败')
    } finally {
      setLoading(false)
    }
  }, [])
  useEffect(() => { void load() }, [load])
  const create = async () => {
    try { const result = await api<{ token: string }>('/api/v1/api-keys', { method: 'POST', body: JSON.stringify({ name, scopes }) }); setToken(result.token); await load() }
    catch (error) { notify(error instanceof Error ? error.message : '创建失败', 'error') }
  }
  const toggle = (scope: string) => setScopes((current) => current.includes(scope) ? current.filter((value) => value !== scope) : [...current, scope])
  const revoke = async (id: number) => { try { await api(`/api/v1/api-keys/${id}`, { method: 'DELETE', body: '{}' }); await load(); notify('API Key 已撤销', 'success') } catch (cause) { notify(cause instanceof Error ? cause.message : '撤销失败', 'error') } }
  return <div className="settings-section"><SectionTitle icon={<KeyRound />} title="API Key" subtitle="MOBILE & WIDGET ACCESS" />
    <div className="key-create"><Field label="名称"><input value={name} onChange={(event) => setName(event.target.value)} /></Field><div className="scope-row">{[['widget:read', '读取状态'], ['instance:control', '控制实例'], ['cron:run', '触发任务']].map(([scope, label]) => <label key={scope} className={scopes.includes(scope) ? 'scope-chip active' : 'scope-chip'}><input type="checkbox" checked={scopes.includes(scope)} onChange={() => toggle(scope)} />{label}</label>)}</div><button className="button button--primary" disabled={!name || scopes.length === 0} onClick={() => void create()}><Plus />创建 Key</button></div>
    {token && <div className="token-reveal"><ShieldCheck /><div className="token-reveal__body"><b>仅显示一次</b><code>{token}</code></div><IconButton label="复制" onClick={() => { void navigator.clipboard.writeText(token); notify('已复制到剪贴板', 'success') }}><Copy /></IconButton></div>}
    {error && <div className="inline-error"><AlertTriangle size={16} />{error}<button className="text-button" onClick={() => void load()}>重试</button></div>}
    {loading ? <div className="subtle-empty"><LoaderCircle className="spin" />加载 API Key</div> : <div className="key-list">{keys.map((key) => <div className={`key-row ${key.revoked_at ? 'disabled' : ''}`} key={key.id}><div className="key-icon"><KeyRound /></div><div><b>{key.name}</b><span>{(Array.isArray(key.scopes) ? key.scopes : []).join(' · ') || '未配置权限'}</span></div><time>{key.last_used_at ? `最近使用 ${formatDate(key.last_used_at)}` : `创建于 ${formatDate(key.created_at)}`}</time>{!key.revoked_at && <IconButton label="撤销" tone="danger" onClick={() => void revoke(key.id)}><Trash2 /></IconButton>}</div>)}</div>}
  </div>
}

function LogSettings({ notify }: { notify: (message: string, tone?: Toast['tone']) => void }) {
  const [tab, setTab] = useState<'action' | 'heartbeat'>('action')
  const [logs, setLogs] = useState<LogEntry[]>([])
  const load = useCallback(async () => {
    try {
      const value = await api<{ logs?: LogEntry[] | null }>(`/api/v1/logs?tab=${tab}`)
      setLogs(Array.isArray(value.logs) ? value.logs : [])
    } catch (cause) {
      setLogs([])
      notify(cause instanceof Error ? cause.message : '日志加载失败', 'error')
    }
  }, [notify, tab])
  useEffect(() => { void load() }, [load])
  const clear = async () => { try { await api(`/api/v1/logs?tab=${tab}`, { method: 'DELETE', body: '{}' }); setLogs([]); await load(); notify('日志已清空', 'success') } catch (cause) { notify(cause instanceof Error ? cause.message : '日志清理失败', 'error') } }
  return <div className="settings-section"><div className="section-title-row"><SectionTitle icon={<FileClock />} title="运行日志" subtitle="EVENT STREAM" /><div className="log-actions"><Segmented value={tab} options={[['action', '动作'], ['heartbeat', '心跳']]} onChange={(value) => setTab(value as typeof tab)} /><IconButton label="清空" tone="danger" onClick={() => void clear()}><Trash2 /></IconButton></div></div><div className="log-list">{logs.length === 0 && <div className="subtle-empty"><FileClock />暂无日志</div>}{logs.map((log, index) => <div className={`log-row ${index < 12 ? 'log-row--stagger' : ''}`} key={log.id} style={{ '--i': Math.min(index, 11) } as CSSProperties}><i className={`log-dot log-dot--${log.type}`} /><div><p>{log.message}</p><span>{formatDate(log.created_at)} · {log.type.toUpperCase()}</span></div></div>)}</div></div>
}

function AdminSettingsPanel({ onClose, notify }: { onClose: () => void; notify: (message: string, tone?: Toast['tone']) => void }) {
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const [passwordBusy, setPasswordBusy] = useState(false)
  const [passkeys, setPasskeys] = useState<PasskeyRecord[]>([])
  const [passkeyName, setPasskeyName] = useState('当前设备')
  const [passkeyBusy, setPasskeyBusy] = useState(false)
  const loadPasskeys = useCallback(async () => {
    try {
      const result = await api<{ passkeys?: PasskeyRecord[] }>('/api/v1/admin/passkeys')
      setPasskeys(Array.isArray(result.passkeys) ? result.passkeys : [])
    } catch (cause) { notify(cause instanceof Error ? cause.message : 'Passkey 列表加载失败', 'error') }
  }, [notify])
  useEffect(() => { void loadPasskeys() }, [loadPasskeys])
  const updatePassword = async () => {
    if (newPassword !== confirmPassword) { notify('两次新密码不一致', 'error'); return }
    setPasswordBusy(true)
    try {
      await api('/api/v1/admin/password', { method: 'PUT', body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }) })
      setCurrentPassword(''); setNewPassword(''); setConfirmPassword(''); notify('管理员密码已更新', 'success')
    } catch (cause) { notify(cause instanceof Error ? cause.message : '密码更新失败', 'error') }
    finally { setPasswordBusy(false) }
  }
  const createPasskey = async () => {
    if (!passkeyAvailable()) { notify('请使用 HTTPS 打开控制台后再创建 Passkey', 'error'); return }
    setPasskeyBusy(true)
    try {
      const begin = await api<PasskeyCeremony>('/api/v1/admin/passkeys/register/begin', { method: 'POST', body: JSON.stringify({ name: passkeyName }) })
      const credential = await navigator.credentials.create({ publicKey: decodeCreationOptions(begin.public_key.publicKey) })
      if (!(credential instanceof PublicKeyCredential)) throw new Error('未创建 Passkey')
      await api(`/api/v1/admin/passkeys/register/complete?session_id=${encodeURIComponent(begin.session_id)}`, { method: 'POST', body: JSON.stringify(serializeCredential(credential)) })
      await loadPasskeys(); notify('Passkey 创建成功', 'success')
    } catch (cause) { notify(cause instanceof Error ? cause.message : 'Passkey 创建失败', 'error') }
    finally { setPasskeyBusy(false) }
  }
  const removePasskey = async (id: number) => {
    try { await api(`/api/v1/admin/passkeys/${id}`, { method: 'DELETE', body: '{}' }); await loadPasskeys(); notify('Passkey 已删除', 'success') }
    catch (cause) { notify(cause instanceof Error ? cause.message : 'Passkey 删除失败', 'error') }
  }
  return <div className="modal-layer" role="dialog" aria-modal="true" aria-label="管理员设置"><div className="modal-scrim" onClick={onClose} /><section className="settings-panel admin-settings-panel">
    <header><div><p className="eyebrow">ADMINISTRATION</p><h2>管理员设置</h2></div><IconButton label="关闭" onClick={onClose}><X /></IconButton></header>
    <div className="settings-content"><div className="settings-section admin-settings-content">
      <section className="admin-block"><SectionTitle icon={<LockKeyhole />} title="修改管理员密码" subtitle="PASSWORD ROTATION" /><div className="form-grid settings-form"><Field label="当前密码"><input type="password" autoComplete="current-password" value={currentPassword} onChange={(event) => setCurrentPassword(event.target.value)} /></Field><Field label="新密码"><input type="password" autoComplete="new-password" value={newPassword} onChange={(event) => setNewPassword(event.target.value)} /></Field><Field label="确认新密码"><input type="password" autoComplete="new-password" value={confirmPassword} onChange={(event) => setConfirmPassword(event.target.value)} /></Field></div><button className="button button--primary" disabled={passwordBusy || !currentPassword || !newPassword || !confirmPassword} onClick={() => void updatePassword()}>{passwordBusy ? <LoaderCircle className="spin" /> : <Save />}保存新密码</button></section>
      <section className="admin-block"><SectionTitle icon={<Fingerprint />} title="Passkey" subtitle="HTTPS DEVICE AUTHENTICATORS" /><p className="muted admin-note">Passkey 私钥只保存在设备或密码管理器中，服务端仅保存公钥。创建和登录必须使用 HTTPS。</p><div className="passkey-create"><Field label="设备名称"><input value={passkeyName} onChange={(event) => setPasskeyName(event.target.value)} placeholder="办公室电脑" /></Field><button className="button button--secondary" disabled={passkeyBusy || !passkeyAvailable()} onClick={() => void createPasskey()}>{passkeyBusy ? <LoaderCircle className="spin" /> : <Fingerprint />}创建 Passkey</button></div>{!passkeyAvailable() && <p className="inline-hint">当前连接不是 HTTPS，Passkey 创建按钮已禁用。</p>}<div className="passkey-list">{passkeys.length === 0 ? <div className="subtle-empty"><Fingerprint />尚未创建 Passkey</div> : passkeys.map((passkey) => <div className="passkey-row" key={passkey.id}><Fingerprint /><div><b>{passkey.name}</b><span>{passkey.last_used_at ? `最近使用 ${formatDate(passkey.last_used_at)}` : `创建于 ${formatDate(passkey.created_at)}`}</span></div><IconButton label="删除 Passkey" tone="danger" onClick={() => void removePasskey(passkey.id)}><Trash2 /></IconButton></div>)}</div></section>
    </div></div>
  </section></div>
}

function AboutSettings({ notify }: { notify: (message: string, tone?: Toast['tone']) => void }) {
  const [info, setInfo] = useState<SystemInfo | null>(null)
  const [checking, setChecking] = useState(false)
  useEffect(() => { void api<SystemInfo>('/api/v1/system/info').then(setInfo).catch((cause) => notify(cause instanceof Error ? cause.message : '版本信息加载失败', 'error')) }, [notify])
  const checkVersion = async () => {
    setChecking(true)
    try {
      let baseInfo: SystemInfo | null = null
      let failureMessage = '版本检查失败'
      try {
        const next = await api<SystemInfo>('/api/v1/system/info?check=1')
        baseInfo = next
        if (!next.check_error) {
          setInfo(next)
          notify('版本检查完成', 'success')
          return
        }
        failureMessage = next.check_error
      } catch (cause) {
        failureMessage = cause instanceof Error ? cause.message : '版本检查失败'
        baseInfo = info
      }
      if (!baseInfo) {
        notify(failureMessage, 'error')
        return
      }
      try {
        const latest = await fetchLatestReleaseFromGitHub()
        setInfo({ ...baseInfo, latest_version: latest, check_error: undefined })
        notify('已通过浏览器网络检查版本', 'success')
      } catch {
        setInfo(baseInfo)
        notify(failureMessage, 'error')
      }
    } finally {
      setChecking(false)
    }
  }
  return <div className="settings-section about-section"><SectionTitle icon={<Info />} title="关于 CDT Monitor" subtitle="PROJECT INFORMATION" /><div className="about-version"><div><span>当前版本</span><b>{info?.version || '加载中...'}</b><small>{info?.commit && info.commit !== 'unknown' ? `${info.commit} · ${info.built_at}` : '构建信息未知'}</small></div><button className="button button--secondary button--small" onClick={() => void checkVersion()} disabled={checking}>{checking ? <LoaderCircle className="spin" /> : <RefreshCw />}检查更新</button></div>{info?.latest_version && <p className="inline-hint">GitHub 最新版本：{info.latest_version}{info.latest_version === info.version ? '，当前已是最新版本' : '，请查看发布页获取更新'}</p>}<div className="about-links"><a href="https://github.com/wang4386/CDT-Monitor" target="_blank" rel="noreferrer"><SiteFavicon domain="github.com" label="GitHub" /><span><b>GitHub 仓库</b><small>源代码、Issue 与 Release</small></span><ExternalLink /></a><a href="https://qninq.cn" target="_blank" rel="noreferrer"><SiteFavicon domain="qninq.cn" label="qninq.cn" /><span><b>作者博客</b><small>qninq.cn</small></span><ExternalLink /></a><a href="https://www.nodeseek.com/" target="_blank" rel="noreferrer"><SiteFavicon domain="nodeseek.com" label="NodeSeek" /><span><b>NodeSeek</b><small>社区交流</small></span><ExternalLink /></a><a href="https://linux.do/" target="_blank" rel="noreferrer"><SiteFavicon domain="linux.do" label="linux.do" /><span><b>Linux.do</b><small>技术社区交流</small></span><ExternalLink /></a></div><AboutDonateBanner /></div>
}

function AboutDonateBanner() {
  const triggerRef = useRef<HTMLButtonElement | null>(null)
  const previewRef = useRef<HTMLDivElement | null>(null)
  const closeTimerRef = useRef<number | null>(null)
  const previewId = useId()
  const [hovered, setHovered] = useState(false)
  const [pinned, setPinned] = useState(false)
  const [previewStyle, setPreviewStyle] = useState<CSSProperties | null>(null)
  const open = hovered || pinned

  const clearCloseTimer = useCallback(() => {
    if (closeTimerRef.current !== null) {
      window.clearTimeout(closeTimerRef.current)
      closeTimerRef.current = null
    }
  }, [])

  const updatePosition = useCallback(() => {
    const trigger = triggerRef.current
    if (!trigger) return
    const rect = trigger.getBoundingClientRect()
    const viewportW = window.innerWidth
    const viewportH = window.innerHeight
    if (rect.bottom < 0 || rect.top > viewportH || rect.right < 0 || rect.left > viewportW) {
      setHovered(false)
      setPinned(false)
      return
    }
    const margin = 16
    const cardWidth = Math.min(228, viewportW - margin * 2)
    const cardHeight = cardWidth + 28
    const centerX = rect.left + rect.width / 2
    const centerY = rect.top + rect.height / 2
    const left = Math.min(Math.max(centerX - cardWidth / 2, margin), viewportW - cardWidth - margin)
    const top = Math.min(Math.max(centerY - cardHeight / 2, margin), viewportH - cardHeight - margin)
    const originX = Math.max(0, Math.min(cardWidth, centerX - left))
    const originY = Math.max(0, Math.min(cardHeight, centerY - top))
    setPreviewStyle({
      width: `${cardWidth}px`,
      left: `${Math.round(left)}px`,
      top: `${Math.round(top)}px`,
      transformOrigin: `${Math.round(originX)}px ${Math.round(originY)}px`,
    })
  }, [])

  useLayoutEffect(() => {
    if (!open) return
    updatePosition()
  }, [open, updatePosition])

  useEffect(() => {
    if (!open) return
    const handlePointerDown = (event: PointerEvent) => {
      const target = event.target as Node | null
      if (!target) return
      if (triggerRef.current?.contains(target) || previewRef.current?.contains(target)) return
      clearCloseTimer()
      setHovered(false)
      setPinned(false)
    }
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return
      event.stopPropagation()
      clearCloseTimer()
      setHovered(false)
      setPinned(false)
      triggerRef.current?.focus({ preventScroll: true })
    }
    const handleReposition = () => updatePosition()
    document.addEventListener('pointerdown', handlePointerDown)
    document.addEventListener('keydown', handleKeyDown, true)
    window.addEventListener('resize', handleReposition)
    window.addEventListener('scroll', handleReposition, true)
    return () => {
      document.removeEventListener('pointerdown', handlePointerDown)
      document.removeEventListener('keydown', handleKeyDown, true)
      window.removeEventListener('resize', handleReposition)
      window.removeEventListener('scroll', handleReposition, true)
    }
  }, [open, clearCloseTimer, updatePosition])

  useEffect(() => () => clearCloseTimer(), [clearCloseTimer])

  const scheduleHoverClose = () => {
    clearCloseTimer()
    closeTimerRef.current = window.setTimeout(() => {
      setHovered(false)
      closeTimerRef.current = null
    }, 80)
  }

  return (
    <section className="about-donate" aria-label="支持这个项目">
      <div className="about-donate__copy">
        <h4 className="about-donate__title">
          <Heart className="about-donate__heart" aria-hidden="true" />
          <span>支持这个项目</span>
        </h4>
        <p>CDT-Monitor 免费开源。如果它帮到了你，欢迎请作者喝杯咖啡，微信扫码随意赞赏。</p>
      </div>
      <button
        ref={triggerRef}
        type="button"
        className={`about-donate__qr${open ? ' is-zoomed' : ''}`}
        aria-label={open ? '微信赞赏码（已放大预览，点击或按 Esc 收起）' : '微信赞赏码（悬停或点击放大预览）'}
        aria-expanded={open}
        aria-controls={previewId}
        onPointerEnter={(event) => {
          if (event.pointerType === 'touch') return
          clearCloseTimer()
          updatePosition()
          setHovered(true)
        }}
        onPointerLeave={(event) => {
          if (event.pointerType === 'touch') return
          scheduleHoverClose()
        }}
        onClick={(event) => {
          event.stopPropagation()
          clearCloseTimer()
          updatePosition()
          setPinned((prev) => {
            const next = !prev
            if (!next) setHovered(false)
            return next
          })
        }}
      >
        <img src={donateQr} alt="微信赞赏码" />
      </button>
      {createPortal(
        <div
          ref={previewRef}
          id={previewId}
          className={`about-donate__preview${open ? ' is-open' : ''}`}
          style={previewStyle ?? undefined}
          role="dialog"
          aria-modal="false"
          aria-label="微信赞赏码放大预览"
          aria-hidden={!open}
          onPointerEnter={(event) => {
            if (event.pointerType === 'touch' || !open) return
            clearCloseTimer()
            setHovered(true)
          }}
          onPointerLeave={(event) => {
            if (event.pointerType === 'touch') return
            scheduleHoverClose()
          }}
          onClick={() => {
            if (!pinned) return
            clearCloseTimer()
            setHovered(false)
            setPinned(false)
          }}
        >
          <img src={donateQr} alt="微信赞赏码" />
          <span>微信扫一扫，随意赞赏</span>
        </div>,
        document.body,
      )}
    </section>
  )
}

function SiteFavicon({ domain, label }: { domain: string; label: string }) {
  const [state, setState] = useState<'loading' | 'loaded' | 'failed'>('loading')
  return <span className="about-link__favicon" data-state={state}><img className={state === 'failed' ? 'is-hidden' : ''} src={`https://a.favicon.im/${domain}`} alt={`${label} favicon`} loading="lazy" decoding="async" referrerPolicy="no-referrer" onLoad={() => setState('loaded')} onError={() => setState('failed')} />{state === 'loading' && <LoaderCircle className="spin" aria-hidden="true" />}{state === 'failed' && <Globe2 aria-hidden="true" />}</span>
}

function HistoryModal({ account, onClose }: { account: AccountSummary; onClose: () => void }) {
  const [history, setHistory] = useState<History | null>(null)
  const [range, setRange] = useState<'hourly' | 'daily'>('hourly')
  useEffect(() => { void api<History>(`/api/v1/accounts/${account.id}/history`).then(setHistory) }, [account.id])
  const data = (history?.[range] || []).map((point) => ({ at: new Date(point.at).getTime(), traffic: Math.round(point.traffic * 1000) / 1000 }))
  return <div className="modal-layer" role="dialog" aria-modal="true"><div className="modal-scrim" onClick={onClose} /><section className="chart-modal glass-card"><header><div><p className="eyebrow">TRAFFIC HISTORY</p><h2>{account.remark || account.account}</h2></div><IconButton label="关闭" onClick={onClose}><X /></IconButton></header><Segmented value={range} options={[['hourly', '24 小时'], ['daily', '30 天']]} onChange={(value) => setRange(value as typeof range)} /><div className="chart-area" aria-label="流量历史图表">{!history ? <LoaderCircle className="spin chart-loader" /> : data.length === 0 ? <div className="subtle-empty"><HistoryIcon />等待采样数据</div> : <Suspense fallback={<LoaderCircle className="spin chart-loader" />}><HistoryChart data={data} range={range} /></Suspense>}</div></section></div>
}

function BrandMark() { return <span className="brand-mark"><Cloud size={21} /></span> }
function StepDots({ current }: { current: number }) { return <div className="step-dots">{[0, 1, 2].map((step) => <i className={step <= current ? 'active' : ''} key={step} />)}</div> }
function Metric({ icon, label, value, decimals = 0, suffix, tone = 'neutral' }: { icon: React.ReactNode; label: string; value: number; decimals?: number; suffix: string; tone?: string }) { return <article className={`metric metric--${tone}`}><span className="metric-icon">{icon}</span><div><label>{label}</label><strong><AnimatedNumber value={value} decimals={decimals} /><small>{suffix}</small></strong></div></article> }
function SectionTitle({ icon, title, subtitle }: { icon: React.ReactNode; title: string; subtitle: string }) { return <div className="section-title"><span>{icon}</span><div><p>{subtitle}</p><h3>{title}</h3></div></div> }


function PasswordField({ label, value, visible, onVisible, onChange, autoComplete }: { label: string; value: string; visible: boolean; onVisible: () => void; onChange: (value: string) => void; autoComplete: string }) { return <Field label={label}><LockKeyhole size={17} /><input type={visible ? 'text' : 'password'} value={value} onChange={(event) => onChange(event.target.value)} autoComplete={autoComplete} /><button type="button" className="input-action" onClick={onVisible} aria-label={visible ? '隐藏密码' : '显示密码'}>{visible ? <EyeOff /> : <Eye />}</button></Field> }
function IconButton({ label, title, children, onClick, disabled, tone = 'default', className = '', ariaExpanded, ariaControls }: { label: string; title?: string; children: React.ReactNode; onClick: () => void; disabled?: boolean; tone?: string; className?: string; ariaExpanded?: boolean; ariaControls?: string }) { return <button className={`icon-button icon-button--${tone} ${className}`} aria-label={label} aria-expanded={ariaExpanded} aria-controls={ariaControls} title={title || label} onClick={onClick} disabled={disabled}>{children}</button> }
function ToastStack({ items, onDismiss }: { items: Toast[]; onDismiss: (id: number) => void }) { return <div className="toast-stack" aria-live="polite">{items.map((toast) => <Presence key={toast.id} show={!toast.leaving} duration={180} onExited={() => onDismiss(toast.id)}><div className={`toast toast--${toast.tone}`} key={toast.id}>{toast.tone === 'success' ? <Check /> : toast.tone === 'error' ? <AlertTriangle /> : <Activity />}{toast.message}</div></Presence>)}</div> }

function statusClass(status: string) { if (status === 'Running') return 'positive'; if (status === 'Stopped') return 'negative'; if (status === 'Starting' || status === 'Stopping' || status === 'Pending') return 'warning'; return 'neutral' }
function statusLabel(status: string) { return ({ Running: '运行中', Stopped: '已停止', Starting: '启动中', Stopping: '停止中', Pending: '等待中', Unknown: '未知' } as Record<string, string>)[status] || status }
function formatTime(value: string) { return new Date(value).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' }) }
function formatDate(value: string) { return new Date(value).toLocaleString('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' }) }
