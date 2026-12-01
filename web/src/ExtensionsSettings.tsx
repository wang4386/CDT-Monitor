import { lazy, Suspense, useCallback, useEffect, useState } from 'react'
import { Blocks, LoaderCircle, Power } from 'lucide-react'
import { api } from './api'
import type { Account } from './types'
import './extensions.css'

type Notify = (message: string, tone?: 'success' | 'error' | 'info') => void

export type ExtensionStatus = {
  id: string
  name: string
  description: string
  version: string
  category: string
  permissions?: string[]
  enabled: boolean
}

const DDNSExtension = lazy(() => import('./DDNSExtension'))

export function ExtensionsSettings({ accounts, notify }: { accounts: Account[]; notify: Notify }) {
  const [extensions, setExtensions] = useState<ExtensionStatus[]>([])
  const [loading, setLoading] = useState(true)
  const [toggling, setToggling] = useState<string | null>(null)

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const res = await api<{ extensions: ExtensionStatus[] }>('/api/v1/extensions')
      setExtensions(res.extensions || [])
    } catch (err) {
      notify(err instanceof Error ? err.message : '加载扩展列表失败', 'error')
    } finally {
      setLoading(false)
    }
  }, [notify])

  useEffect(() => {
    void load()
  }, [load])

  const toggle = async (ext: ExtensionStatus) => {
    setToggling(ext.id)
    const action = ext.enabled ? 'disable' : 'enable'
    try {
      await api(`/api/v1/extensions/${ext.id}/${action}`, { method: 'POST', body: '{}' })
      notify(`${ext.name} 已${ext.enabled ? '停用' : '启用'}`, 'success')
      await load()
    } catch (err) {
      notify(err instanceof Error ? err.message : '切换扩展状态失败', 'error')
    } finally {
      setToggling(null)
    }
  }

  const ddnsEnabled = extensions.some((ext) => ext.id === 'ddns' && ext.enabled)

  return (
    <div className="settings-section">
      <div className="section-title-row">
        <div className="section-title">
          <span><Blocks /></span>
          <div>
            <p>OPTIONAL EXTENSIONS</p>
            <h3>扩展模块管理</h3>
          </div>
        </div>
      </div>
      <p className="inline-hint" style={{ marginBottom: 14 }}>
        内置扩展默认处于停用状态，未启用时不会加载模块脚本，也不会执行任何后台轮询或对外网络请求。
      </p>

      {loading && extensions.length === 0 ? (
        <div className="subtle-empty"><LoaderCircle className="spin" />读取扩展列表</div>
      ) : (
        <div className="ext-list">
          {extensions.map((ext) => (
            <div key={ext.id} className="ext-card">
              <div className="ext-card__main">
                <div className="ext-card__head">
                  <strong>{ext.name}</strong>
                  <span className="ext-badge ext-badge--ver">v{ext.version}</span>
                  <span className={`ext-badge ${ext.enabled ? 'ext-badge--active' : ''}`}>
                    {ext.enabled ? '已启用' : '未启用'}
                  </span>
                </div>
                <p className="ext-card__desc">{ext.description}</p>
                {ext.permissions && ext.permissions.length > 0 && (
                  <div className="ext-perms">
                    {ext.permissions.map((perm) => (
                      <span key={perm}>{perm}</span>
                    ))}
                  </div>
                )}
              </div>
              <button
                type="button"
                className={`button button--small ${ext.enabled ? 'button--secondary' : 'button--primary'}`}
                onClick={() => void toggle(ext)}
                disabled={toggling === ext.id}
              >
                {toggling === ext.id ? <LoaderCircle className="spin" /> : <Power />}
                {ext.enabled ? '停用' : '启用'}
              </button>
            </div>
          ))}
        </div>
      )}

      {ddnsEnabled && (
        <Suspense fallback={<div className="subtle-empty" style={{ marginTop: 20 }}><LoaderCircle className="spin" />按需加载 DDNS 模块</div>}>
          <DDNSExtension accounts={accounts} notify={notify} />
        </Suspense>
      )}
    </div>
  )
}
