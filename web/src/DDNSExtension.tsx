import { useCallback, useEffect, useState } from 'react'
import { Edit2, Globe2, LoaderCircle, Plus, RefreshCw, Shield, Trash2 } from 'lucide-react'
import { api } from './api'
import { Field, Segmented, ToggleRow } from './controls'
import type { Account } from './types'

type Notify = (message: string, tone?: 'success' | 'error' | 'info') => void

export type DDNSRecord = {
  id: number
  name: string
  zone_id: string
  api_token?: string
  token_configured: boolean
  record_type: 'A' | 'AAAA'
  proxied: boolean
  ttl: number
  probe_port: number
  account_id: number
  enabled: boolean
  last_ip?: string
  last_sync_at?: string
  last_error?: string
}

const emptyForm = (defaultAccountId: number): DDNSRecord => ({
  id: 0,
  name: '',
  zone_id: '',
  api_token: '',
  token_configured: false,
  record_type: 'A',
  proxied: false,
  ttl: 60,
  probe_port: 0,
  account_id: defaultAccountId,
  enabled: true,
})

export default function DDNSExtension({ accounts, notify }: { accounts: Account[]; notify: Notify }) {
  const savedAccounts = accounts.filter((a) => a.id > 0)
  const defaultAccountId = savedAccounts[0]?.id ?? 0

  const [records, setRecords] = useState<DDNSRecord[]>([])
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [syncingId, setSyncingId] = useState<number | null>(null)
  const [editing, setEditing] = useState<DDNSRecord | null>(null)

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const res = await api<{ records: DDNSRecord[] }>('/api/v1/extensions/ddns/records')
      setRecords(res.records || [])
    } catch (err) {
      notify(err instanceof Error ? err.message : '加载 DDNS 记录失败', 'error')
    } finally {
      setLoading(false)
    }
  }, [notify])

  useEffect(() => {
    void load()
  }, [load])

  const save = async () => {
    if (!editing) return
    setSaving(true)
    try {
      const method = editing.id > 0 ? 'PUT' : 'POST'
      const path = editing.id > 0 ? `/api/v1/extensions/ddns/records/${editing.id}` : '/api/v1/extensions/ddns/records'
      await api(path, { method, body: JSON.stringify(editing) })
      notify(editing.id > 0 ? 'DDNS 记录已更新' : 'DDNS 记录已创建', 'success')
      setEditing(null)
      await load()
    } catch (err) {
      notify(err instanceof Error ? err.message : '保存 DDNS 记录失败', 'error')
    } finally {
      setSaving(false)
    }
  }

  const remove = async (id: number) => {
    try {
      await api(`/api/v1/extensions/ddns/records/${id}`, { method: 'DELETE' })
      notify('DDNS 记录已删除', 'success')
      if (editing?.id === id) setEditing(null)
      await load()
    } catch (err) {
      notify(err instanceof Error ? err.message : '删除 DDNS 记录失败', 'error')
    }
  }

  const sync = async (id: number) => {
    setSyncingId(id)
    try {
      const res = await api<{ synced: boolean; changed: boolean }>(`/api/v1/extensions/ddns/records/${id}/sync`, { method: 'POST', body: '{}' })
      notify(res.changed ? 'Cloudflare DNS 记录已更新' : 'DNS 记录已同步（IP 未变化）', 'success')
      await load()
    } catch (err) {
      notify(err instanceof Error ? err.message : '同步失败', 'error')
      await load()
    } finally {
      setSyncingId(null)
    }
  }

  const accountLabel = (id: number) => {
    const acc = savedAccounts.find((a) => a.id === id)
    return acc ? `${acc.remark || acc.instance_id || `#${acc.id}`} (${acc.region_id})` : `实例 #${id}`
  }

  return (
    <section className="ext-panel" aria-label="Cloudflare DDNS">
      <div className="section-title-row">
        <div className="section-title">
          <span><Globe2 /></span>
          <div>
            <p>CLOUDFLARE DDNS</p>
            <h3>解析记录管理</h3>
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8 }}>
          <button type="button" className="button button--secondary button--small" onClick={() => void load()} disabled={loading}>
            {loading ? <LoaderCircle className="spin" /> : <RefreshCw />}刷新
          </button>
          <button type="button" className="button button--primary button--small" onClick={() => setEditing(emptyForm(defaultAccountId))} disabled={savedAccounts.length === 0}>
            <Plus />新增记录
          </button>
        </div>
      </div>

      {savedAccounts.length === 0 && (
        <p className="inline-hint">请先在「实例」设置中保存至少一台阿里云 ECS 实例，再绑定 DDNS 记录。</p>
      )}

      {editing && (
        <div className="ext-ddns-form">
          <div className="form-grid settings-form">
            <Field label="域名 FQDN">
              <input placeholder="hk.example.com" value={editing.name} onChange={(e) => setEditing({ ...editing, name: e.target.value })} />
            </Field>
            <Field label="Cloudflare Zone ID">
              <input placeholder="Zone ID" value={editing.zone_id} onChange={(e) => setEditing({ ...editing, zone_id: e.target.value })} />
            </Field>
            <Field label={editing.token_configured ? 'API Token（留空沿用旧密钥）' : 'Cloudflare API Token'}>
              <input type="password" placeholder={editing.token_configured ? '已配置，留空保持不变' : 'Zone:DNS:Edit Token'} value={editing.api_token || ''} onChange={(e) => setEditing({ ...editing, api_token: e.target.value })} autoComplete="off" />
            </Field>
            <Field label="绑定实例">
              <select className="ext-select" value={editing.account_id} onChange={(e) => setEditing({ ...editing, account_id: Number(e.target.value) })}>
                <option value={0} disabled>请选择实例</option>
                {savedAccounts.map((a) => (
                  <option key={a.id} value={a.id}>{a.remark || a.instance_id || `#${a.id}`} ({a.region_id})</option>
                ))}
              </select>
            </Field>
            <div className="field">
              <label>记录类型</label>
              <Segmented value={editing.record_type} options={[['A', 'A (IPv4)'], ['AAAA', 'AAAA (IPv6)']]} onChange={(v) => setEditing({ ...editing, record_type: v as 'A' | 'AAAA' })} />
            </div>
            <Field label={editing.proxied ? 'TTL（代理模式固定为 Auto）' : 'TTL（秒，1 为自动）'}>
              <input type="number" min={1} max={86400} disabled={editing.proxied} value={editing.proxied ? 1 : editing.ttl} onChange={(e) => setEditing({ ...editing, ttl: Number(e.target.value) || 60 })} />
            </Field>
            <Field label="TCP 探活端口（0 关闭）">
              <input type="number" min={0} max={65535} value={editing.probe_port} onChange={(e) => setEditing({ ...editing, probe_port: Math.max(0, Math.min(65535, Number(e.target.value) || 0)) })} />
            </Field>
          </div>
          <div className="toggle-list" style={{ marginTop: 12 }}>
            <ToggleRow title="启用 Cloudflare 代理（橙云，TTL 自动设 Auto）" icon={<Shield />} checked={editing.proxied} onChange={(checked) => setEditing({ ...editing, proxied: checked, ttl: checked ? 1 : (editing.ttl === 1 ? 60 : editing.ttl) })} />
            <ToggleRow title="启用自动同步" icon={<Globe2 />} checked={editing.enabled} onChange={(checked) => setEditing({ ...editing, enabled: checked })} />
          </div>
          <div className="ext-ddns-form__actions">
            <button type="button" className="button button--secondary button--small" onClick={() => setEditing(null)}>取消</button>
            <button type="button" className="button button--primary button--small" onClick={() => void save()} disabled={saving}>
              {saving ? <LoaderCircle className="spin" /> : null}保存记录
            </button>
          </div>
        </div>
      )}

      {loading && records.length === 0 ? (
        <div className="subtle-empty"><LoaderCircle className="spin" />读取 DDNS 记录</div>
      ) : records.length === 0 ? (
        <p className="inline-hint">暂无 Cloudflare DDNS 记录，点击「新增记录」即可将实例公网 IP 自动同步至 Cloudflare。</p>
      ) : (
        <div className="ext-records">
          {records.map((rec) => (
            <div key={rec.id} className="ext-record">
              <div className="ext-record__info">
                <div className="ext-record__title">
                  <strong>{rec.name}</strong>
                  <span className="ext-badge">{rec.record_type}</span>
                  <span className={`ext-badge ${rec.enabled ? 'ext-badge--active' : ''}`}>{rec.enabled ? '自动同步中' : '已暂停'}</span>
                  {rec.proxied && <span className="ext-badge">Proxied</span>}
                </div>
                <div className="ext-record__meta">
                  目标：{accountLabel(rec.account_id)} · TTL：{rec.ttl === 1 ? '自动' : `${rec.ttl}s`}
                  {rec.probe_port > 0 ? ` · 探活 TCP:${rec.probe_port}` : ''}
                  {rec.last_ip ? ` · 当前解析：${rec.last_ip}` : ''}
                </div>
                {rec.last_error && <div className="ext-record__error">最近错误：{rec.last_error}</div>}
              </div>
              <div className="ext-record__actions">
                <button type="button" className="button button--secondary button--small" onClick={() => void sync(rec.id)} disabled={syncingId === rec.id}>
                  {syncingId === rec.id ? <LoaderCircle className="spin" /> : <RefreshCw />}同步
                </button>
                <button type="button" className="mini-icon" aria-label="编辑" title="编辑" onClick={() => setEditing({ ...rec, api_token: '' })}>
                  <Edit2 />
                </button>
                <button type="button" className="mini-icon icon-button--danger" aria-label="删除" title="删除" onClick={() => void remove(rec.id)}>
                  <Trash2 />
                </button>
              </div>
            </div>
          ))}
        </div>
      )}
    </section>
  )
}
