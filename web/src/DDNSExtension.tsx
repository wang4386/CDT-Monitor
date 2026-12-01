import { useCallback, useEffect, useState } from 'react'
import { ArrowDown, ArrowUp, Edit2, Globe2, KeyRound, LoaderCircle, Plus, RefreshCw, Shield, Trash2, X } from 'lucide-react'
import { api } from './api'
import { Field, Segmented, ToggleRow } from './controls'
import type { Account } from './types'
import './extensions.css'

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
  account_ids?: number[]
  active_account_id?: number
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
  account_ids: defaultAccountId > 0 ? [defaultAccountId] : [],
  enabled: true,
})

function normalizeAccountIDs(rec: DDNSRecord): number[] {
  if (rec.account_ids && rec.account_ids.length > 0) {
    return rec.account_ids.filter((id) => id > 0)
  }
  return rec.account_id > 0 ? [rec.account_id] : []
}

export default function DDNSExtension({ accounts, notify }: { accounts: Account[]; notify: Notify }) {
  const savedAccounts = accounts.filter((a) => a.id > 0)
  const defaultAccountId = savedAccounts[0]?.id ?? 0

  const [records, setRecords] = useState<DDNSRecord[]>([])
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [syncingId, setSyncingId] = useState<number | null>(null)
  const [editing, setEditing] = useState<DDNSRecord | null>(null)
  const [candidateID, setCandidateID] = useState<number>(0)

  const [defaultTokenConfigured, setDefaultTokenConfigured] = useState(false)
  const [defaultTokenInput, setDefaultTokenInput] = useState('')
  const [savingConfig, setSavingConfig] = useState(false)

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const [recRes, cfgRes] = await Promise.all([
        api<{ records: DDNSRecord[] }>('/api/v1/extensions/ddns/records'),
        api<{ default_token_configured: boolean }>('/api/v1/extensions/ddns/config'),
      ])
      setRecords(recRes.records || [])
      setDefaultTokenConfigured(Boolean(cfgRes.default_token_configured))
    } catch (err) {
      notify(err instanceof Error ? err.message : '加载 DDNS 配置失败', 'error')
    } finally {
      setLoading(false)
    }
  }, [notify])

  useEffect(() => {
    void load()
  }, [load])

  const saveGlobalToken = async () => {
    const trimmed = defaultTokenInput.trim()
    if (!trimmed) {
      notify('请输入 Cloudflare API Token', 'error')
      return
    }
    setSavingConfig(true)
    try {
      await api('/api/v1/extensions/ddns/config', {
        method: 'PUT',
        body: JSON.stringify({ api_token: trimmed, clear: false }),
      })
      setDefaultTokenConfigured(true)
      setDefaultTokenInput('')
      notify('全局 Cloudflare API 密钥已保存', 'success')
    } catch (err) {
      notify(err instanceof Error ? err.message : '保存全局密钥失败', 'error')
    } finally {
      setSavingConfig(false)
    }
  }

  const clearGlobalToken = async () => {
    setSavingConfig(true)
    try {
      await api('/api/v1/extensions/ddns/config', {
        method: 'PUT',
        body: JSON.stringify({ clear: true }),
      })
      setDefaultTokenConfigured(false)
      setDefaultTokenInput('')
      notify('已清除全局 Cloudflare API 密钥', 'success')
    } catch (err) {
      notify(err instanceof Error ? err.message : '清除全局密钥失败', 'error')
    } finally {
      setSavingConfig(false)
    }
  }

  const openCreate = () => {
    const form = emptyForm(defaultAccountId)
    setEditing(form)
    const remaining = savedAccounts.filter((a) => !(form.account_ids || []).includes(a.id))
    setCandidateID(remaining[0]?.id ?? 0)
  }

  const openEdit = (rec: DDNSRecord) => {
    const ids = normalizeAccountIDs(rec)
    setEditing({
      ...rec,
      account_id: ids[0] ?? 0,
      account_ids: ids,
      api_token: '',
    })
    const remaining = savedAccounts.filter((a) => !ids.includes(a.id))
    setCandidateID(remaining[0]?.id ?? 0)
  }

  const updatePriorityList = (nextIDs: number[]) => {
    if (!editing) return
    setEditing({
      ...editing,
      account_ids: nextIDs,
      account_id: nextIDs[0] ?? 0,
    })
    const remaining = savedAccounts.filter((a) => !nextIDs.includes(a.id))
    setCandidateID(remaining[0]?.id ?? 0)
  }

  const movePriority = (index: number, delta: -1 | 1) => {
    if (!editing) return
    const ids = [...(editing.account_ids || [])]
    const target = index + delta
    if (target < 0 || target >= ids.length) return
    const [item] = ids.splice(index, 1)
    ids.splice(target, 0, item)
    updatePriorityList(ids)
  }

  const removePriority = (index: number) => {
    if (!editing) return
    const ids = (editing.account_ids || []).filter((_, i) => i !== index)
    updatePriorityList(ids)
  }

  const addCandidate = () => {
    if (!editing || candidateID <= 0) return
    const ids = editing.account_ids || []
    if (ids.includes(candidateID)) return
    updatePriorityList([...ids, candidateID])
  }

  const save = async () => {
    if (!editing) return
    const ids = normalizeAccountIDs(editing)
    if (ids.length === 0) {
      notify('请至少添加一个绑定实例', 'error')
      return
    }
    setSaving(true)
    try {
      const payload: DDNSRecord = {
        ...editing,
        account_id: ids[0],
        account_ids: ids,
      }
      const method = editing.id > 0 ? 'PUT' : 'POST'
      const path = editing.id > 0 ? `/api/v1/extensions/ddns/records/${editing.id}` : '/api/v1/extensions/ddns/records'
      await api(path, { method, body: JSON.stringify(payload) })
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

  const accountShortLabel = (id: number) => {
    const acc = savedAccounts.find((a) => a.id === id)
    return acc ? `${acc.remark || acc.instance_id || `#${acc.id}`}` : `实例 #${id}`
  }

  const accountLabel = (id: number) => {
    const acc = savedAccounts.find((a) => a.id === id)
    return acc ? `${acc.remark || acc.instance_id || `#${acc.id}`} (${acc.region_id})` : `实例 #${id}`
  }

  const availableCandidates = editing
    ? savedAccounts.filter((a) => !(editing.account_ids || []).includes(a.id))
    : []

  return (
    <div className="settings-section">
      <div className="section-title-row">
        <div className="section-title">
          <span><Globe2 /></span>
          <div>
            <p>CLOUDFLARE DDNS</p>
            <h3>动态域名与实例编排</h3>
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8 }}>
          <button type="button" className="button button--secondary button--small" onClick={() => void load()} disabled={loading}>
            {loading ? <LoaderCircle className="spin" /> : <RefreshCw />}刷新
          </button>
          <button type="button" className="button button--primary button--small" onClick={openCreate} disabled={savedAccounts.length === 0}>
            <Plus />新增记录
          </button>
        </div>
      </div>

      <section className="ext-config-card" aria-label="Cloudflare API 密钥">
        <div className="ext-config-card__head">
          <div className="ext-config-card__title">
            <KeyRound />
            <strong>Cloudflare API 密钥</strong>
            <span className={`ext-badge ${defaultTokenConfigured ? 'ext-badge--active' : ''}`}>
              {defaultTokenConfigured ? '已配置全局密钥' : '未配置'}
            </span>
          </div>
          <p className="inline-hint" style={{ margin: '4px 0 0' }}>
            作为所有 DDNS 记录的默认 Token（权限需包含 Zone:DNS:Edit），各记录也可单独覆盖。
          </p>
        </div>
        <div className="ext-config-card__form">
          <Field label={defaultTokenConfigured ? '更新全局 API Token（已加密保存）' : '输入全局 Cloudflare API Token'}>
            <input
              type="password"
              placeholder={defaultTokenConfigured ? '输入新 Token 以覆盖旧密钥' : '粘贴 Zone:DNS:Edit Token'}
              value={defaultTokenInput}
              onChange={(e) => setDefaultTokenInput(e.target.value)}
              autoComplete="off"
            />
          </Field>
          <div className="ext-config-card__btns">
            <button type="button" className="button button--primary button--small" onClick={() => void saveGlobalToken()} disabled={savingConfig}>
              {savingConfig ? <LoaderCircle className="spin" /> : null}保存密钥
            </button>
            {defaultTokenConfigured && (
              <button type="button" className="button button--secondary button--small" onClick={() => void clearGlobalToken()} disabled={savingConfig}>
                清除
              </button>
            )}
          </div>
        </div>
      </section>

      {savedAccounts.length === 0 && (
        <p className="inline-hint" style={{ marginBottom: 14 }}>请先在「实例」设置中保存至少一台阿里云 ECS 实例，再绑定 DDNS 记录。</p>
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
            <Field label={editing.token_configured ? '独立 API Token（已配置，留空保持不变）' : '独立 API Token（可选，留空使用全局密钥）'}>
              <input
                type="password"
                placeholder={editing.token_configured ? '已配置独立密钥，留空保持不变' : (defaultTokenConfigured ? '留空将沿用上方全局密钥' : '未配全局密钥，请填写 Token')}
                value={editing.api_token || ''}
                onChange={(e) => setEditing({ ...editing, api_token: e.target.value })}
                autoComplete="off"
              />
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

          <div className="ext-priority-box">
            <div className="ext-priority-box__head">
              <strong>实例优先级编排（主 → 备自动切换）</strong>
              <span className="inline-hint">按顺序检查实例是否 Running（若填探活端口需 TCP 可达），自动将域名指向最靠前的健康实例，主节点恢复后自动切回。</span>
            </div>
            <div className="ext-priority-list">
              {(editing.account_ids || []).length === 0 ? (
                <p className="inline-hint">尚未添加实例，请在下方选择并添加至少一台实例。</p>
              ) : (
                (editing.account_ids || []).map((id, idx) => (
                  <div key={id} className="ext-priority-item">
                    <span className={`ext-badge ${idx === 0 ? 'ext-badge--active' : ''}`}>
                      {idx === 0 ? '主' : `备 ${idx}`}
                    </span>
                    <span className="ext-priority-item__name">{accountLabel(id)}</span>
                    <div className="ext-priority-item__ops">
                      <button type="button" className="mini-icon" title="上移" aria-label="上移" onClick={() => movePriority(idx, -1)} disabled={idx === 0}>
                        <ArrowUp />
                      </button>
                      <button type="button" className="mini-icon" title="下移" aria-label="下移" onClick={() => movePriority(idx, 1)} disabled={idx === (editing.account_ids || []).length - 1}>
                        <ArrowDown />
                      </button>
                      <button type="button" className="mini-icon icon-button--danger" title="移除" aria-label="移除" onClick={() => removePriority(idx)}>
                        <X />
                      </button>
                    </div>
                  </div>
                ))
              )}
            </div>
            {availableCandidates.length > 0 && (
              <div className="ext-priority-add">
                <select className="ext-select ext-priority-add__select" value={candidateID || availableCandidates[0].id} onChange={(e) => setCandidateID(Number(e.target.value))}>
                  {availableCandidates.map((a) => (
                    <option key={a.id} value={a.id}>{accountLabel(a.id)}</option>
                  ))}
                </select>
                <button type="button" className="button button--secondary button--small" onClick={addCandidate}>
                  <Plus />添加实例
                </button>
              </div>
            )}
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
        <p className="inline-hint">暂无 Cloudflare DDNS 记录，点击「新增记录」即可配置域名与实例优先级编排。</p>
      ) : (
        <div className="ext-records">
          {records.map((rec) => {
            const chain = normalizeAccountIDs(rec)
            return (
              <div key={rec.id} className="ext-record">
                <div className="ext-record__info">
                  <div className="ext-record__title">
                    <strong>{rec.name}</strong>
                    <span className="ext-badge">{rec.record_type}</span>
                    <span className={`ext-badge ${rec.enabled ? 'ext-badge--active' : ''}`}>{rec.enabled ? '自动同步中' : '已暂停'}</span>
                    {rec.proxied && <span className="ext-badge">Proxied</span>}
                    {rec.active_account_id ? <span className="ext-badge ext-badge--active">当前生效：{accountShortLabel(rec.active_account_id)}</span> : null}
                  </div>
                  <div className="ext-record__meta">
                    编排：{chain.map(accountShortLabel).join(' → ')} · TTL：{rec.ttl === 1 ? '自动' : `${rec.ttl}s`}
                    {rec.probe_port > 0 ? ` · 探活 TCP:${rec.probe_port}` : ''}
                    {rec.last_ip ? ` · 当前解析：${rec.last_ip}` : ''}
                  </div>
                  {rec.last_error && <div className="ext-record__error">最近错误：{rec.last_error}</div>}
                </div>
                <div className="ext-record__actions">
                  <button type="button" className="button button--secondary button--small" onClick={() => void sync(rec.id)} disabled={syncingId === rec.id}>
                    {syncingId === rec.id ? <LoaderCircle className="spin" /> : <RefreshCw />}同步
                  </button>
                  <button type="button" className="mini-icon" aria-label="编辑" title="编辑" onClick={() => openEdit(rec)}>
                    <Edit2 />
                  </button>
                  <button type="button" className="mini-icon icon-button--danger" aria-label="删除" title="删除" onClick={() => void remove(rec.id)}>
                    <Trash2 />
                  </button>
                </div>
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}
