import { useCallback, useEffect, useState } from 'react'
import { LoaderCircle, ShieldOff, SquareTerminal, Trash2 } from 'lucide-react'
import { APIError } from './api'
import { fetchTerminalWindowVerified, terminalApi, TerminalVerifyForm } from './TerminalShared'
import './extensions.css'

type Notify = (message: string, tone?: 'success' | 'error' | 'info') => void

type SavedProfile = {
  account_id: number
  host: string
  port: number
  username?: string
  auth_type?: string
  secret_configured?: boolean
  updated_at?: number
  remark?: string
  instance_id?: string
  fingerprint?: string
  trust_only?: boolean
}

export function TerminalSettings({ notify }: { notify: Notify }) {
  const [verified, setVerified] = useState(false)
  const [profiles, setProfiles] = useState<SavedProfile[]>([])
  const [loading, setLoading] = useState(false)
  const [confirmDelete, setConfirmDelete] = useState<number | null>(null)

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const res = await terminalApi<{ profiles: SavedProfile[] }>('/api/v1/extensions/terminal/profiles')
      setProfiles(Array.isArray(res.profiles) ? res.profiles : [])
    } catch (error) {
      if (error instanceof APIError && error.code === 'terminal_verify_required') {
        setVerified(false)
        return
      }
      notify(error instanceof Error ? error.message : '加载已保存连接失败', 'error')
    } finally { setLoading(false) }
  }, [notify])

  // The window lives on the server (Plan 06): check it on mount so this
  // tab opens verified after a reload whenever a window is open.
  useEffect(() => {
    let cancelled = false
    void (async () => {
      if (await fetchTerminalWindowVerified()) {
        if (!cancelled) setVerified(true)
      }
    })()
    return () => { cancelled = true }
  }, [])

  useEffect(() => { if (verified) void load() }, [verified, load])

  const remove = async (id: number) => {
    try {
      await terminalApi(`/api/v1/extensions/terminal/profiles/${id}`, { method: 'DELETE' })
      notify('已删除保存的连接配置', 'success')
      setConfirmDelete(null)
      await load()
    } catch (error) {
      notify(error instanceof Error ? error.message : '删除失败', 'error')
    }
  }

  const resetTrust = async (profile: SavedProfile) => {
    try {
      await terminalApi(`/api/v1/extensions/terminal/profiles/${profile.account_id}/trust/reset`, { method: 'POST', body: JSON.stringify({ host: profile.host, port: profile.port }) })
      notify('已重置主机指纹信任，下次连接将重新确认', 'success')
      await load()
    } catch (error) {
      notify(error instanceof Error ? error.message : '重置失败', 'error')
    }
  }

  return (
    <div className="settings-section">
      <div className="section-title-row">
        <div className="section-title">
          <span><SquareTerminal /></span>
          <div>
            <p>SSH TERMINAL</p>
            <h3>在线终端</h3>
          </div>
        </div>
      </div>
      <p className="inline-hint" style={{ marginBottom: 14 }}>
        从实例卡片右下角的终端按钮打开 Web 终端。这里管理已保存的连接配置：凭据使用独立密钥加密存储，备份包只含密文、不含解密密钥，恢复到新机器后需重新录入凭据；删除配置会同时清除该实例的主机指纹信任。
      </p>

      {!verified ? (
        <TerminalVerifyForm notify={notify} onVerified={() => setVerified(true)} />
      ) : loading && profiles.length === 0 ? (
        <div className="subtle-empty"><LoaderCircle className="spin" />读取已保存连接</div>
      ) : profiles.length === 0 ? (
        <div className="subtle-empty"><SquareTerminal />暂无已保存的连接配置</div>
      ) : (
        <div className="terminal-profile-list">
          {profiles.map((profile) => (
            <article key={`${profile.account_id}|${profile.host}|${profile.port}`} className="terminal-profile-row">
              <div className="terminal-profile-row__main">
                <strong>{profile.remark || profile.instance_id || `实例 #${profile.account_id}`}</strong>
                {profile.trust_only ? (
                  <>
                    <span className="terminal-mono">{profile.host}:{profile.port}</span>
                    <span>仅保存主机指纹（未保存凭据）</span>
                  </>
                ) : (
                  <>
                    <span className="terminal-mono">{profile.username}@{profile.host}:{profile.port}</span>
                    <span>{profile.auth_type === 'key' ? '密钥认证' : '密码认证'}{profile.secret_configured ? ' · 凭据已保存' : ''}</span>
                  </>
                )}
                {profile.fingerprint && <span className="terminal-mono terminal-profile-row__fp">{profile.fingerprint}</span>}
              </div>
              <div className="terminal-profile-row__actions">
                {profile.fingerprint && (
                  <button type="button" className="button button--secondary" onClick={() => void resetTrust(profile)}><ShieldOff />重置指纹</button>
                )}
                {!profile.trust_only && (confirmDelete === profile.account_id ? (
                  <>
                    <button type="button" className="button button--danger" onClick={() => void remove(profile.account_id)}>确认删除</button>
                    <button type="button" className="button button--secondary" onClick={() => setConfirmDelete(null)}>取消</button>
                  </>
                ) : (
                  <button type="button" className="button button--secondary" onClick={() => setConfirmDelete(profile.account_id)}><Trash2 />删除</button>
                ))}
              </div>
            </article>
          ))}
        </div>
      )}
    </div>
  )
}
