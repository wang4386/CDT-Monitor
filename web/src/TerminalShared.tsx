import { useState } from 'react'
import { Fingerprint, LoaderCircle, LockKeyhole, ShieldCheck } from 'lucide-react'
import { APIError, api } from './api'
import { decodeRequestOptions, passkeyAvailable, serializeCredential } from './passkey'

// Shared re-auth window state for the terminal extension (Plan 05). The
// window token lives only in page memory: a reload always requires a fresh
// verification, and the 15-minute window is tracked client-side as a hint
// while the server enforces the real expiry.

type Notify = (message: string, tone?: 'success' | 'error' | 'info') => void

let windowToken: string | null = null
let windowExpiresAt = 0

export function getTerminalWindowToken(): string | null {
  if (!windowToken || Date.now() > windowExpiresAt) return null
  return windowToken
}

export function setTerminalWindowToken(token: string, expiresInSeconds: number) {
  windowToken = token
  windowExpiresAt = Date.now() + Math.max(0, expiresInSeconds - 15) * 1000
}

export function clearTerminalWindowToken() {
  windowToken = null
  windowExpiresAt = 0
}

export async function terminalApi<T>(path: string, init: RequestInit = {}): Promise<T> {
  const token = getTerminalWindowToken()
  const headers = new Headers(init.headers)
  if (token) headers.set('X-CDT-Terminal-Token', token)
  try {
    return await api<T>(path, { ...init, headers })
  } catch (error) {
    if (error instanceof APIError && error.code === 'terminal_verify_required') {
      clearTerminalWindowToken()
    }
    throw error
  }
}

type PasskeyCeremony = {
  session_id: string
  public_key: { publicKey: Record<string, unknown> }
}

export function TerminalVerifyForm({ onVerified, notify }: { onVerified: () => void; notify: Notify }) {
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [passkeyBusy, setPasskeyBusy] = useState(false)

  const confirmPassword = async () => {
    if (!password) { notify('请输入管理员密码', 'error'); return }
    setBusy(true)
    try {
      const res = await api<{ window_token: string; expires_in_seconds: number }>('/api/v1/extensions/terminal/verify', { method: 'POST', body: JSON.stringify({ password }) })
      setTerminalWindowToken(res.window_token, res.expires_in_seconds)
      onVerified()
    } catch (error) {
      notify(error instanceof Error ? error.message : '验证失败', 'error')
    } finally { setBusy(false) }
  }

  const verifyWithPasskey = async () => {
    setPasskeyBusy(true)
    try {
      const begin = await api<PasskeyCeremony>('/api/v1/extensions/terminal/verify/passkey/begin', { method: 'POST', body: '{}' })
      const credential = await navigator.credentials.get({ publicKey: decodeRequestOptions(begin.public_key.publicKey) })
      if (!(credential instanceof PublicKeyCredential)) throw new Error('未选择 Passkey')
      const result = await api<{ window_token: string; expires_in_seconds: number }>(`/api/v1/extensions/terminal/verify/passkey/complete?session_id=${encodeURIComponent(begin.session_id)}`, { method: 'POST', body: JSON.stringify(serializeCredential(credential)) })
      setTerminalWindowToken(result.window_token, result.expires_in_seconds)
      onVerified()
    } catch (error) {
      notify(error instanceof Error ? error.message : 'Passkey 验证失败', 'error')
    } finally { setPasskeyBusy(false) }
  }

  return (
    <div className="terminal-verify">
      <p className="muted">在线终端可以直接操作实例，打开前需要再次验证管理员身份。验证后 15 分钟内打开其他实例的终端无需重复验证。</p>
      <div className="field">
        <label htmlFor="terminal-verify-password">管理员密码</label>
        <div className="input-shell">
          <LockKeyhole />
          <input
            id="terminal-verify-password"
            type="password"
            value={password}
            autoComplete="current-password"
            onChange={(event) => setPassword(event.target.value)}
            onKeyDown={(event) => { if (event.key === 'Enter') void confirmPassword() }}
            placeholder="输入管理员密码"
          />
        </div>
      </div>
      <div className="terminal-verify__actions">
        {passkeyAvailable() && (
          <button type="button" className="button button--secondary" disabled={passkeyBusy || busy} onClick={() => void verifyWithPasskey()}>
            {passkeyBusy ? <LoaderCircle className="spin" /> : <Fingerprint />}用 Passkey 验证
          </button>
        )}
        <button type="button" className="button button--primary" disabled={busy || passkeyBusy} onClick={() => void confirmPassword()}>
          {busy ? <LoaderCircle className="spin" /> : <ShieldCheck />}验证
        </button>
      </div>
    </div>
  )
}
