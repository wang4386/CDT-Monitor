import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Check, Copy, KeyRound, LoaderCircle, Pencil, Plug, ShieldAlert, SquareTerminal, X } from 'lucide-react'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import { APIError } from './api'
import { Field, Segmented } from './controls'
import { fetchTerminalWindowVerified, terminalApi, TerminalVerifyForm } from './TerminalShared'
import type { AccountSummary } from './types'
import { usePresenceLeaving } from './motion/Presence'
import './extensions.css'

type Notify = (message: string, tone?: 'success' | 'error' | 'info') => void

type ProfileResponse = {
  account_id: number
  default_host: string
  has_profile: boolean
  fingerprint?: string
  profile?: {
    account_id: number
    host: string
    port: number
    username: string
    auth_type: string
    secret_configured: boolean
  }
}

type ConnectResponse = {
  status: string
  ticket?: string
  confirm_token?: string
  fingerprint?: string
  key_type?: string
  host?: string
  port?: number
}

type Phase = 'loading' | 'verify' | 'summary' | 'form' | 'confirm' | 'terminal'

export default function TerminalModal({ account, onClose, notify }: {
  account: AccountSummary
  onClose: () => void
  notify: Notify
}) {
  const isLeaving = usePresenceLeaving()
  const modalLeavingRef = useRef(isLeaving)
  modalLeavingRef.current = isLeaving
  const [phase, setPhase] = useState<Phase>('loading')
  const [profileInfo, setProfileInfo] = useState<ProfileResponse | null>(null)
  const [host, setHost] = useState('')
  const [port, setPort] = useState('22')
  const [username, setUsername] = useState('root')
  const [authType, setAuthType] = useState<'password' | 'key'>('password')
  const [password, setPassword] = useState('')
  const [privateKey, setPrivateKey] = useState('')
  const [passphrase, setPassphrase] = useState('')
  const [saveProfile, setSaveProfile] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [pending, setPending] = useState<ConnectResponse | null>(null)
  const [ticket, setTicket] = useState('')
  const [sessionTarget, setSessionTarget] = useState('')
  const [termNotice, setTermNotice] = useState('')

  const loadProfile = useCallback(async () => {
    try {
      const res = await terminalApi<ProfileResponse>(`/api/v1/extensions/terminal/profiles/${account.id}`)
      setProfileInfo(res)
      if (res.has_profile && res.profile) {
        setHost(res.profile.host)
        setPort(String(res.profile.port))
        setUsername(res.profile.username)
        setAuthType(res.profile.auth_type === 'key' ? 'key' : 'password')
        setPhase('summary')
      } else {
        setHost(res.default_host || '')
        setPhase('form')
      }
    } catch (err) {
      if (err instanceof APIError && err.code === 'terminal_verify_required') {
        setPhase('verify')
        return
      }
      setError(err instanceof Error ? err.message : '加载连接配置失败')
      setPhase('form')
    }
  }, [account.id])

  // The re-auth window lives on the server (Plan 06): ask for it first so
  // a reload lands directly on the connect flow when a window is open.
  useEffect(() => {
    if (phase !== 'loading' || modalLeavingRef.current) return
    let cancelled = false
    void (async () => {
      const verified = await fetchTerminalWindowVerified()
      if (cancelled) return
      if (!verified) { setPhase('verify'); return }
      void loadProfile()
    })()
    return () => { cancelled = true }
  }, [phase, loadProfile])

  // Lock page scroll while the modal is open so touch gestures inside the
  // terminal never drag the dashboard behind it (same pattern as TimePicker).
  useEffect(() => {
    const previous = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => { document.body.style.overflow = previous }
  }, [])

  const openTerminal = (nextTicket: string) => {
    setTicket(nextTicket)
    setTermNotice('')
    setPhase('terminal')
  }

  const connect = async (direct: boolean) => {
    setBusy(true)
    setError('')
    try {
      const body: Record<string, unknown> = { account_id: account.id }
      if (!direct) {
        body.host = host.trim()
        body.port = Number(port) || 22
        body.username = username.trim()
        body.auth_type = authType
        body.save_profile = saveProfile
        if (authType === 'password') body.password = password
        else { body.private_key = privateKey; body.passphrase = passphrase }
      }
      const res = await terminalApi<ConnectResponse>('/api/v1/extensions/terminal/connect', { method: 'POST', body: JSON.stringify(body) })
      // The credentials now live only in the server-side intent; wipe
      // the form fields so they do not linger in component state.
      setPassword('')
      setPrivateKey('')
      setPassphrase('')
      const targetHost = res.host ?? ((!direct && host.trim()) || profile?.host || profileInfo?.default_host || '')
      const targetPort = res.port ?? (direct ? (profile?.port || 22) : (Number(port) || 22))
      const targetUser = (!direct && username.trim()) || profile?.username || 'root'
      const displayHost = targetHost.includes(':') && !targetHost.startsWith('[') ? `[${targetHost}]` : targetHost
      setSessionTarget(`${targetUser}@${displayHost}:${targetPort}`)
      if (res.status === 'ready' && res.ticket) {
        openTerminal(res.ticket)
      } else if (res.status === 'confirm_required') {
        setPending(res)
        setPhase('confirm')
      } else {
        setError('服务器返回了未知状态')
      }
    } catch (err) {
      if (err instanceof APIError && err.code === 'terminal_verify_required') { setPhase('verify'); return }
      setError(err instanceof Error ? err.message : '连接失败')
    } finally { setBusy(false) }
  }

  const confirmFingerprint = async () => {
    if (!pending?.confirm_token) return
    setBusy(true)
    setError('')
    try {
      const res = await terminalApi<ConnectResponse>('/api/v1/extensions/terminal/connect/confirm', { method: 'POST', body: JSON.stringify({ confirm_token: pending.confirm_token }) })
      if (res.status === 'ready' && res.ticket) openTerminal(res.ticket)
      else setError('服务器返回了未知状态')
    } catch (err) {
      if (err instanceof APIError && err.code === 'terminal_verify_required') { setPhase('verify'); return }
      setError(err instanceof Error ? err.message : '确认失败')
      setPhase('form')
    } finally { setBusy(false) }
  }

  const onKeyFile = (file: File | undefined) => {
    if (!file) return
    if (file.size > 64 * 1024) { notify('私钥文件过大', 'error'); return }
    void file.text().then(setPrivateKey).catch(() => notify('读取私钥文件失败', 'error'))
  }

  const profile = profileInfo?.profile

  return (
    <div className="modal-layer" role="dialog" aria-modal="true" aria-label="在线终端">
      <div className="modal-scrim" onClick={onClose} />
      <section className={`glass-card webhook-template-modal terminal-modal ${phase === 'terminal' ? 'terminal-modal--live' : ''}`}>
        <header>
          <div>
            <p className="eyebrow">SSH TERMINAL</p>
            <h2>{account.remark || account.account}</h2>
          </div>
          <button type="button" className="icon-button" aria-label="关闭" onClick={onClose}><X /></button>
        </header>

        {phase === 'verify' && <>
          <p className="muted">再次验证管理员身份后，4 小时内连接其他实例无需重复验证，使用中自动续期。</p>
          <TerminalVerifyForm notify={notify} onVerified={() => setPhase('loading')} />
        </>}

        {phase === 'loading' && <div className="subtle-empty"><LoaderCircle className="spin" />读取连接配置</div>}

        {phase === 'summary' && profile && (
          <div className="terminal-summary">
            <dl className="terminal-summary__grid">
              <div><dt>主机</dt><dd>{profile.host}:{profile.port}</dd></div>
              <div><dt>用户名</dt><dd>{profile.username}</dd></div>
              <div><dt>认证方式</dt><dd>{profile.auth_type === 'key' ? '密钥' : '密码'}{profile.secret_configured ? '（已保存）' : ''}</dd></div>
              {profileInfo?.fingerprint && <div className="terminal-summary__fingerprint"><dt>主机指纹</dt><dd className="terminal-mono terminal-fingerprint">{profileInfo.fingerprint}</dd></div>}
            </dl>
            {error && <p className="form-error">{error}</p>}
            <div className="settings-footer terminal-actions">
              <button type="button" className="button button--secondary" onClick={() => setPhase('form')}><Pencil />编辑连接</button>
              <button type="button" className="button button--primary" disabled={busy} onClick={() => void connect(true)}>
                {busy ? <LoaderCircle className="spin" /> : <Plug />}直接连接
              </button>
            </div>
          </div>
        )}

        {phase === 'form' && (
          <div className="terminal-form">
            <div className="terminal-form__grid">
              <Field label="主机">
                <input value={host} onChange={(event) => setHost(event.target.value)} placeholder="实例公网 IP" autoComplete="off" />
              </Field>
              <Field label="端口">
                <input value={port} onChange={(event) => setPort(event.target.value.replace(/[^0-9]/g, ''))} inputMode="numeric" autoComplete="off" />
              </Field>
            </div>
            <div className="terminal-form__grid terminal-form__grid--auth">
              <Field label="用户名">
                <input value={username} onChange={(event) => setUsername(event.target.value)} autoComplete="off" />
              </Field>
              <Field label="认证方式">
                <Segmented value={authType} options={[['password', '密码'], ['key', '密钥']]} onChange={(value) => setAuthType(value as 'password' | 'key')} />
              </Field>
            </div>
            {authType === 'password' ? (
              <Field label="密码">
                <input type="password" value={password} onChange={(event) => setPassword(event.target.value)} autoComplete="off" placeholder={profile?.secret_configured ? '留空沿用已保存密码（目标未变时）' : 'SSH 登录密码'} />
              </Field>
            ) : (
              <>
                <Field label="私钥">
                  <textarea value={privateKey} onChange={(event) => setPrivateKey(event.target.value)} rows={4} className="terminal-mono" placeholder={profile?.secret_configured ? '留空沿用已保存私钥（目标未变时）' : '粘贴私钥内容，或选择私钥文件'} />
                </Field>
                <div className="terminal-form__row">
                  <label className="button button--secondary terminal-file-button">
                    <KeyRound />选择私钥文件
                    <input type="file" hidden onChange={(event) => { onKeyFile(event.target.files?.[0]); event.target.value = '' }} />
                  </label>
                  <div className="terminal-form__passphrase">
                    <Field label="私钥口令（可选）">
                      <input type="password" value={passphrase} onChange={(event) => setPassphrase(event.target.value)} autoComplete="off" />
                    </Field>
                  </div>
                </div>
              </>
            )}
            <label className="checkbox-row">
              <input type="checkbox" checked={saveProfile} onChange={(event) => setSaveProfile(event.target.checked)} />
              <span>连接成功后保存配置（凭据加密，导出备份不含解密密钥）</span>
            </label>
            {error && <p className="form-error">{error}</p>}
            <div className="settings-footer terminal-actions">
              {profileInfo?.has_profile && <button type="button" className="button button--secondary" onClick={() => setPhase('summary')}>返回</button>}
              <button type="button" className="button button--primary" disabled={busy} onClick={() => void connect(false)}>
                {busy ? <LoaderCircle className="spin" /> : <SquareTerminal />}连接
              </button>
            </div>
          </div>
        )}

        {phase === 'confirm' && pending && (
          <div className="terminal-confirm">
            <p className="terminal-confirm__warn">
              <ShieldAlert aria-hidden="true" />
              <span>首次连接这台主机，请核对主机指纹后再继续。指纹应与服务器上执行 <code>ssh-keygen -lf /etc/ssh/{pending.key_type === 'ssh-rsa' ? 'ssh_host_rsa_key.pub' : pending.key_type?.startsWith('ecdsa') ? 'ssh_host_ecdsa_key.pub' : 'ssh_host_ed25519_key.pub'}</code> 的结果一致。</span>
            </p>
            <dl className="terminal-summary__grid">
              <div><dt>主机</dt><dd>{pending.host}:{pending.port}</dd></div>
              <div><dt>密钥类型</dt><dd>{pending.key_type}</dd></div>
            </dl>
            <p className="terminal-fingerprint terminal-mono">{pending.fingerprint}</p>
            {error && <p className="form-error">{error}</p>}
            <div className="settings-footer terminal-actions">
              <button type="button" className="button button--secondary" onClick={() => setPhase('form')}>取消</button>
              <button type="button" className="button button--primary" disabled={busy} onClick={() => void confirmFingerprint()}>
                {busy ? <LoaderCircle className="spin" /> : <ShieldAlert />}信任此指纹并连接
              </button>
            </div>
          </div>
        )}

        {phase === 'terminal' && (
          <div className="terminal-live">
            <TerminalView ticket={ticket} target={sessionTarget} notify={notify} onClosed={(message) => setTermNotice(message)} />
            {termNotice && <div className="settings-footer terminal-actions terminal-live__notice"><span>{termNotice}</span><button type="button" className="button button--secondary" onClick={onClose}>关闭</button></div>}
          </div>
        )}
      </section>
    </div>
  )
}

function TerminalView({ ticket, target, notify, onClosed }: { ticket: string; target: string; notify: Notify; onClosed: (message: string) => void }) {
  const isLeaving = usePresenceLeaving()
  const leavingRef = useRef(isLeaving)
  leavingRef.current = isLeaving
  const hostRef = useRef<HTMLDivElement>(null)
  const closedRef = useRef(false)
  const [status, setStatus] = useState<'connecting' | 'connected' | 'disconnected'>('connecting')
  // Callbacks arrive as fresh closures on every parent render (the
  // dashboard refreshes every 30s); routing them through refs keeps the
  // connection effect keyed to the ticket alone, so a routine re-render
  // can never tear down a healthy session.
  const notifyRef = useRef(notify)
  notifyRef.current = notify
  const onClosedRef = useRef(onClosed)
  onClosedRef.current = onClosed
  const termRef = useRef<Terminal | null>(null)
  const [copyState, setCopyState] = useState<'idle' | 'ok' | 'fail'>('idle')
  const copyTimer = useRef<number | undefined>(undefined)

  useLayoutEffect(() => {
    if (isLeaving && termRef.current) termRef.current.options.disableStdin = true
  }, [isLeaving])

  // Copy the current selection, or the visible screen when nothing is
  // selected — touch devices have no usable native selection flow here.
  const copyTerminalText = async () => {
    const term = termRef.current
    if (!term) return
    let text = term.getSelection()
    if (!text) {
      const buffer = term.buffer.active
      const lines: string[] = []
      for (let i = 0; i < term.rows; i++) {
        lines.push(buffer.getLine(buffer.viewportY + i)?.translateToString(true) ?? '')
      }
      while (lines.length > 0 && lines[lines.length - 1] === '') lines.pop()
      text = lines.join('\n')
    }
    let ok = false
    try {
      await navigator.clipboard.writeText(text)
      ok = true
    } catch {
      const ta = document.createElement('textarea')
      ta.value = text
      ta.style.position = 'fixed'
      ta.style.opacity = '0'
      document.body.appendChild(ta)
      ta.select()
      try { ok = document.execCommand('copy') } catch { ok = false }
      ta.remove()
    }
    setCopyState(ok ? 'ok' : 'fail')
    window.clearTimeout(copyTimer.current)
    copyTimer.current = window.setTimeout(() => setCopyState('idle'), 1500)
    term.focus()
  }

  useEffect(() => {
    const host = hostRef.current
      if (!host || !ticket || leavingRef.current) return
    closedRef.current = false
    const startTerminal = () => {
      const narrowScreen = window.matchMedia('(max-width: 640px)')
      const term = new Terminal({
        fontFamily: '"Maple Mono", ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
        fontSize: narrowScreen.matches ? 12.5 : 13,
        lineHeight: 1.15,
        letterSpacing: 0,
        cursorBlink: true,
        cursorStyle: 'block',
        theme: {
          background: '#0b1020',
          foreground: '#e6ecf5',
          cursor: '#8dbdff',
          cursorAccent: '#0b1020',
          selectionBackground: 'rgba(91,140,255,0.36)',
          selectionForeground: '#ffffff',
          black: '#1a1f2e',
          red: '#ff6b6d',
          green: '#5dd39e',
          yellow: '#ffd166',
          blue: '#5b8cff',
          magenta: '#c084fc',
          cyan: '#5eead4',
          white: '#c9d1d9',
          brightBlack: '#3d4452',
          brightRed: '#ff8183',
          brightGreen: '#75daad',
          brightYellow: '#ffd87d',
          brightBlue: '#7da6ff',
          brightMagenta: '#d4b0ff',
          brightCyan: '#80f0d6',
          brightWhite: '#f6f8fa',
        },
      })
      const fontFamily = term.options.fontFamily
      // If the startup deadline won, measure the fallback until Maple Mono loads.
      // Changing the option back then invalidates xterm's cached cell metrics.
      const waitingForFont = document.fonts && !document.fonts.check('13px "Maple Mono"')
      if (waitingForFont) term.options.fontFamily = 'monospace'
      const fit = new FitAddon()
      term.loadAddon(fit)
      term.open(host)
      fit.fit()
      const focusTerminal = () => term.focus()
      focusTerminal()
      host.addEventListener('pointerdown', focusTerminal)

      const proto = location.protocol === 'https:' ? 'wss:' : 'ws:'
      const ws = new WebSocket(`${proto}//${location.host}/api/v1/extensions/terminal/connect/ws?ticket=${encodeURIComponent(ticket)}&cols=${term.cols}&rows=${term.rows}`)
      ws.binaryType = 'arraybuffer'

      const fail = (message: string) => {
        if (closedRef.current) return
        closedRef.current = true
        setStatus('disconnected')
        notifyRef.current(message, 'error')
        onClosedRef.current(message)
      }
      ws.onopen = () => { if (!closedRef.current) setStatus('connected') }
      ws.onmessage = (event) => {
        if (typeof event.data === 'string') {
          try {
            const status = JSON.parse(event.data) as { type?: string; message?: string }
            if (status.type === 'connected') term.focus()
            else if (status.type === 'error') fail(status.message || '连接失败')
          } catch { /* ignore malformed status frames */ }
          return
        }
        if (event.data instanceof ArrayBuffer) term.write(new Uint8Array(event.data))
      }
      ws.onclose = () => {
        if (closedRef.current) return
        closedRef.current = true
        setStatus('disconnected')
        onClosedRef.current('连接已断开')
      }
      ws.onerror = () => fail('连接出现异常')

      const dataSub = term.onData((data) => {
        if (!leavingRef.current && ws.readyState === WebSocket.OPEN) ws.send(new TextEncoder().encode(data))
      })
      const resizeSub = term.onResize(({ cols, rows }) => {
        if (!leavingRef.current && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type: 'resize', cols, rows }))
      })
      const refit = () => {
        if (leavingRef.current || closedRef.current) return
        term.options.fontSize = narrowScreen.matches ? 12.5 : 13
        fit.fit()
      }
      void document.fonts?.ready.then(() => {
        if (cancelled || leavingRef.current) return
        if (waitingForFont) term.options.fontFamily = fontFamily
        refit()
        term.refresh(0, term.rows - 1)
      })
      const observer = new ResizeObserver(refit)
      observer.observe(host)
      window.addEventListener('resize', refit)

      termRef.current = term
      return () => {
        observer.disconnect()
        window.removeEventListener('resize', refit)
        host.removeEventListener('pointerdown', focusTerminal)
        dataSub.dispose()
        resizeSub.dispose()
        ws.close()
        term.dispose()
        if (termRef.current === term) termRef.current = null
      }
    }

    // Let xterm measure with Maple Mono, but don't let a stalled font delay the socket indefinitely.
    let cancelled = false
    let dispose: (() => void) | undefined
    let fontTimeout: number | undefined
    const deadline = new Promise<void>((resolve) => { fontTimeout = window.setTimeout(resolve, 800) })
    const fontReady = document.fonts?.load('13px "Maple Mono"').catch(() => deadline) ?? deadline
    void Promise.race([fontReady, deadline]).then(() => {
      window.clearTimeout(fontTimeout)
      if (!cancelled && !leavingRef.current) dispose = startTerminal()
    })
    return () => {
      cancelled = true
      window.clearTimeout(fontTimeout)
      dispose?.()
    }
  }, [ticket])

  return (
    <>
      <div className="terminal-session" data-status={status}>
        <span className="terminal-session__dot" aria-hidden="true" />
        <span className="terminal-session__target" title={target}>{target}</span>
        <span className="terminal-session__status" role="status">{status === 'connected' ? '已连接' : status === 'disconnected' ? '已断开' : '连接中'}</span>
        <button type="button" className="terminal-session__copy" onClick={() => void copyTerminalText()} aria-label="复制终端内容">
          {copyState === 'ok' ? (<><Check size={13} aria-hidden="true" /> 已复制</>) : copyState === 'fail' ? '复制失败' : (<Copy size={13} aria-hidden="true" />)}
        </button>
      </div>
      <div className="terminal-screen" ref={hostRef} />
    </>
  )
}
