import { useEffect, useRef, useState } from 'react'
import { Fingerprint, LoaderCircle, LockKeyhole, ShieldCheck } from 'lucide-react'
import { api } from './api'
import { decodeRequestOptions, passkeyAvailable, serializeCredential } from './passkey'

// Shared re-auth helpers for the terminal extension. Since Plan 06 the
// re-auth window is pure server-side state bound to the login session, IP
// and user agent: the browser holds no token, a reload keeps the window,
// and the UI asks the server whether a window is open.

type Notify = (message: string, tone?: 'success' | 'error' | 'info') => void

export async function terminalApi<T>(path: string, init: RequestInit = {}): Promise<T> {
  return api<T>(path, init)
}

export async function fetchTerminalWindowVerified(): Promise<boolean> {
  try {
    const res = await api<{ verified: boolean }>('/api/v1/extensions/terminal/window')
    return Boolean(res.verified)
  } catch {
    return false
  }
}

type PasskeyCeremony = {
  session_id: string
  public_key: { publicKey: Record<string, unknown> }
}

// The passkey ceremony is auto-started at most once per page session
// (Plan 06 D): the begin endpoint shares the verify rate limit, so a
// failed or cancelled auto-attempt must never retry on its own — the
// manual button stays available.
let autoPasskeyAttempted = false

export function TerminalVerifyForm({ onVerified, notify }: { onVerified: () => void; notify: Notify }) {
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [passkeyBusy, setPasskeyBusy] = useState(false)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => { mountedRef.current = false }
  }, [])

  const confirmPassword = async () => {
    if (!password) { notify('请输入管理员密码', 'error'); return }
    setBusy(true)
    try {
      await api('/api/v1/extensions/terminal/verify', { method: 'POST', body: JSON.stringify({ password }) })
      onVerified()
    } catch (error) {
      notify(error instanceof Error ? error.message : '验证失败', 'error')
    } finally { setBusy(false) }
  }

  const verifyWithPasskey = async (silent: boolean) => {
    setPasskeyBusy(true)
    try {
      const begin = await api<PasskeyCeremony>('/api/v1/extensions/terminal/verify/passkey/begin', { method: 'POST', body: '{}' })
      const credential = await navigator.credentials.get({ publicKey: decodeRequestOptions(begin.public_key.publicKey) })
      if (!(credential instanceof PublicKeyCredential)) throw new Error('未选择 Passkey')
      await api(`/api/v1/extensions/terminal/verify/passkey/complete?session_id=${encodeURIComponent(begin.session_id)}`, { method: 'POST', body: JSON.stringify(serializeCredential(credential)) })
      onVerified()
    } catch (error) {
      if (!silent) notify(error instanceof Error ? error.message : 'Passkey 验证失败', 'error')
    } finally { if (mountedRef.current) setPasskeyBusy(false) }
  }

  // Auto-start the passkey ceremony once when the form appears, so an
  // enrolled admin verifies with a single biometric tap (Plan 06 D).
  // Any failure quietly leaves the form in place.
  useEffect(() => {
    if (autoPasskeyAttempted || !passkeyAvailable()) return
    autoPasskeyAttempted = true
    void verifyWithPasskey(true)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  return (
    <div className="terminal-verify">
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
          <button type="button" className="button button--secondary" disabled={passkeyBusy || busy} onClick={() => void verifyWithPasskey(false)}>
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
