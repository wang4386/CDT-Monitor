import { useCallback, useEffect, useState } from 'react'
import { Blocks, LoaderCircle, Power, SlidersHorizontal } from 'lucide-react'
import { api } from './api'
import './extensions.css'

type Notify = (message: string, tone?: 'success' | 'error' | 'info') => void

export type ExtensionStatus = {
  id: string
  name: string
  description: string
  version: string
  category: string
  permissions?: string[]
  has_settings?: boolean
  enabled: boolean
}

export function ExtensionsSettings({
  notify,
  onStatusChange,
  onOpenExtension,
  onToggled,
}: {
  notify: Notify
  onStatusChange?: (extensions: ExtensionStatus[]) => void
  onOpenExtension?: (id: string) => void
  onToggled?: (ext: ExtensionStatus, enabled: boolean) => Promise<void> | void
}) {
  const [extensions, setExtensions] = useState<ExtensionStatus[]>([])
  const [loading, setLoading] = useState(true)
  const [toggling, setToggling] = useState<string | null>(null)

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const res = await api<{ extensions: ExtensionStatus[] }>('/api/v1/extensions')
      const list = res.extensions || []
      setExtensions(list)
      onStatusChange?.(list)
    } catch (err) {
      notify(err instanceof Error ? err.message : '加载扩展列表失败', 'error')
    } finally {
      setLoading(false)
    }
  }, [notify, onStatusChange])

  useEffect(() => {
    void load()
  }, [load])

  const toggle = async (ext: ExtensionStatus) => {
    setToggling(ext.id)
    const nextEnabled = !ext.enabled
    const action = ext.enabled ? 'disable' : 'enable'
    try {
      await api(`/api/v1/extensions/${ext.id}/${action}`, { method: 'POST', body: '{}' })
      notify(`${ext.name} 已${ext.enabled ? '停用' : '启用'}`, 'success')
      await Promise.all([load(), Promise.resolve(onToggled?.(ext, nextEnabled))])
    } catch (err) {
      notify(err instanceof Error ? err.message : '切换扩展状态失败', 'error')
    } finally {
      setToggling(null)
    }
  }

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
        内置扩展默认处于停用状态，未启用时不会执行任何后台轮询或对外网络请求；启用后即时生效，将在顶部出现独立设置标签页或添加对应的云厂商选项。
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
              </div>
              <div className="ext-card__actions">
                {ext.enabled && ext.has_settings !== false && onOpenExtension && (
                  <button
                    type="button"
                    className="button button--secondary button--small"
                    onClick={() => onOpenExtension(ext.id)}
                  >
                    <SlidersHorizontal />
                    配置
                  </button>
                )}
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
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
