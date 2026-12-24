import { useCallback, useEffect, useId, useState } from 'react'
import { ArrowDown, ArrowUp, Edit2, Waypoints, KeyRound, LoaderCircle, Plus, RefreshCw, Shield, ShieldCheck, Trash2, X } from 'lucide-react'
import { api } from './api'
import { ElegantSelect, Field, Segmented, SelectField, ToggleRow } from './controls'
import type { Account } from './types'
import './extensions.css'

type Notify = (message: string, tone?: 'success' | 'error' | 'info') => void

export type DDNSRecord = {
  id: number
  name: string
  zone_id: string
  api_token?: string
  token_configured: boolean
  provider_account_id: number
  provider?: string
  color: string
  strategy: string
  balance_threshold_gb: number
  exhaust_percent: number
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

type CredentialField = { key: string; label: string; required: boolean; secret: boolean; hint?: string }
type ProviderMeta = { id: string; name: string; fields: CredentialField[] }
type ProviderAccount = {
  id: number
  name: string
  provider: string
  credentials?: Record<string, string>
  credentials_configured: Record<string, boolean>
}

const GROUP_COLORS = ['#3b82f6', '#22c55e', '#f59e0b', '#ef4444', '#8b5cf6', '#ec4899', '#14b8a6', '#f97316']

const emptyRecordForm = (defaultAccountId: number): DDNSRecord => ({
  id: 0,
  name: '',
  zone_id: '',
  api_token: '',
  token_configured: false,
  provider_account_id: 0,
  color: '',
  strategy: 'priority',
  balance_threshold_gb: 10,
  exhaust_percent: 95,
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

  const [subtab, setSubtab] = useState<'records' | 'accounts'>('records')
  const [records, setRecords] = useState<DDNSRecord[]>([])
  const [providers, setProviders] = useState<ProviderMeta[]>([])
  const [dnsAccounts, setDNSAccounts] = useState<ProviderAccount[]>([])
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [syncingId, setSyncingId] = useState<number | null>(null)
  const [editing, setEditing] = useState<DDNSRecord | null>(null)
  const [candidateID, setCandidateID] = useState<number>(0)
  const candidateSelectId = useId()

  const [defaultTokenConfigured, setDefaultTokenConfigured] = useState(false)
  const [defaultTokenInput, setDefaultTokenInput] = useState('')
  const [savingConfig, setSavingConfig] = useState(false)

  const [editingAccount, setEditingAccount] = useState<ProviderAccount | null>(null)
  const [accountTest, setAccountTest] = useState<{ key: string; ok: boolean; message: string } | null>(null)
  const [testingKey, setTestingKey] = useState<string | null>(null)
  const [savingAccount, setSavingAccount] = useState(false)

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const [recRes, cfgRes, acctRes, provRes] = await Promise.all([
        api<{ records: DDNSRecord[] }>('/api/v1/extensions/ddns/records'),
        api<{ default_token_configured: boolean }>('/api/v1/extensions/ddns/config'),
        api<{ accounts: ProviderAccount[] }>('/api/v1/extensions/ddns/accounts'),
        api<{ providers: ProviderMeta[] }>('/api/v1/extensions/ddns/providers'),
      ])
      setRecords(Array.isArray(recRes.records) ? recRes.records : [])
      setDefaultTokenConfigured(Boolean(cfgRes.default_token_configured))
      setDNSAccounts(Array.isArray(acctRes.accounts) ? acctRes.accounts : [])
      setProviders(Array.isArray(provRes.providers) ? provRes.providers : [])
    } catch (err) {
      notify(err instanceof Error ? err.message : '加载 DDNS 配置失败', 'error')
    } finally {
      setLoading(false)
    }
  }, [notify])

  useEffect(() => {
    void load()
  }, [load])

  const providerName = (id?: string) => providers.find((p) => p.id === id)?.name || id || ''
  const dnsAccountOf = (rec: DDNSRecord) => dnsAccounts.find((a) => a.id === rec.provider_account_id)
  const recordProviderID = (rec: DDNSRecord): string => {
    if (rec.provider_account_id > 0) return dnsAccountOf(rec)?.provider || rec.provider || ''
    return 'cloudflare'
  }

  // --- global Cloudflare token (legacy default) ---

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

  const testGlobalToken = async () => {
    const typed = defaultTokenInput.trim()
    if (!typed && !defaultTokenConfigured) {
      notify('请先输入或保存全局 Cloudflare Token', 'error')
      return
    }
    await testCredentials('global', typed
      ? { provider: 'cloudflare', credentials: { api_token: typed } }
      : { use_stored_global_token: true })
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

  // --- records ---

  const openCreate = () => {
    const form = emptyRecordForm(defaultAccountId)
    if (dnsAccounts.length > 0) form.provider_account_id = dnsAccounts[0].id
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
    updatePriorityList((editing.account_ids || []).filter((_, i) => i !== index))
  }

  const addCandidate = () => {
    if (!editing || candidateID <= 0) return
    const ids = editing.account_ids || []
    if (ids.includes(candidateID)) return
    updatePriorityList([...ids, candidateID])
  }

  const saveRecord = async () => {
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

  const removeRecord = async (id: number) => {
    try {
      await api(`/api/v1/extensions/ddns/records/${id}`, { method: 'DELETE' })
      notify('DDNS 记录已删除', 'success')
      if (editing?.id === id) setEditing(null)
      await load()
    } catch (err) {
      notify(err instanceof Error ? err.message : '删除 DDNS 记录失败', 'error')
    }
  }

  const syncRecord = async (id: number) => {
    setSyncingId(id)
    try {
      const res = await api<{ synced: boolean; changed: boolean }>(`/api/v1/extensions/ddns/records/${id}/sync`, { method: 'POST', body: '{}' })
      notify(res.changed ? 'DNS 记录已更新' : 'DNS 记录已同步（IP 未变化）', 'success')
      await load()
    } catch (err) {
      notify(err instanceof Error ? err.message : '同步失败', 'error')
      await load()
    } finally {
      setSyncingId(null)
    }
  }

  // --- provider accounts ---

  const openCreateAccount = () => {
    setAccountTest(null)
    setEditingAccount({
      id: 0,
      name: '',
      provider: providers[0]?.id || 'cloudflare',
      credentials: {},
      credentials_configured: {},
    })
  }

  const openEditAccount = (acct: ProviderAccount) => {
    setAccountTest(null)
    setEditingAccount({ ...acct, credentials: {} })
  }

  const testCredentials = async (key: string, payload: { account_id?: number; provider?: string; credentials?: Record<string, string>; use_stored_global_token?: boolean }) => {
    setTestingKey(key)
    setAccountTest(null)
    try {
      const res = await api<{ ok: boolean; summary: string }>('/api/v1/extensions/ddns/accounts/test', {
        method: 'POST',
        body: JSON.stringify(payload),
      })
      setAccountTest({ key, ok: true, message: res.summary })
    } catch (err) {
      setAccountTest({ key, ok: false, message: err instanceof Error ? err.message : '校验失败' })
    } finally {
      setTestingKey(null)
    }
  }

  const saveAccount = async () => {
    if (!editingAccount) return
    if (!editingAccount.name.trim()) {
      notify('请填写账号名称', 'error')
      return
    }
    setSavingAccount(true)
    try {
      const method = editingAccount.id > 0 ? 'PUT' : 'POST'
      const path = editingAccount.id > 0 ? `/api/v1/extensions/ddns/accounts/${editingAccount.id}` : '/api/v1/extensions/ddns/accounts'
      await api(path, { method, body: JSON.stringify(editingAccount) })
      notify(editingAccount.id > 0 ? 'DNS 账号已更新' : 'DNS 账号已添加', 'success')
      setEditingAccount(null)
      setAccountTest(null)
      await load()
    } catch (err) {
      notify(err instanceof Error ? err.message : '保存 DNS 账号失败', 'error')
    } finally {
      setSavingAccount(false)
    }
  }

  const removeAccount = async (id: number) => {
    try {
      await api(`/api/v1/extensions/ddns/accounts/${id}`, { method: 'DELETE' })
      notify('DNS 账号已删除', 'success')
      if (editingAccount?.id === id) setEditingAccount(null)
      await load()
    } catch (err) {
      notify(err instanceof Error ? err.message : '删除 DNS 账号失败', 'error')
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

  const editingProvider = editing ? recordProviderID(editing) : 'cloudflare'
  const editingMeta = providers.find((p) => p.id === (editingAccount?.provider || ''))

  return (
    <div className="settings-section">
      <div className="section-title-row">
        <div className="section-title">
          <span><Waypoints /></span>
          <div>
            <p>DDNS</p>
            <h3>动态域名与实例编排</h3>
          </div>
        </div>
      </div>

      <div className="ext-toolbar">
        <div className="ext-subtabs" role="tablist" aria-label="DDNS 设置分类">
          <button type="button" role="tab" aria-selected={subtab === 'records'} className={subtab === 'records' ? 'active' : ''} onClick={() => setSubtab('records')}>编排</button>
          <button type="button" role="tab" aria-selected={subtab === 'accounts'} className={subtab === 'accounts' ? 'active' : ''} onClick={() => setSubtab('accounts')}>账号</button>
        </div>
        <div className="ext-actions">
          <button type="button" className="button button--secondary button--small" onClick={() => void load()} disabled={loading}>
            {loading ? <LoaderCircle className="spin" /> : <RefreshCw />}<span className="ext-actions__label">刷新</span>
          </button>
          {subtab === 'records' ? (
            <button type="button" className="button button--primary button--small" onClick={openCreate} disabled={savedAccounts.length === 0}>
              <Plus />新增记录
            </button>
          ) : (
            <button type="button" className="button button--primary button--small" onClick={openCreateAccount}>
              <Plus />新增账号
            </button>
          )}
        </div>
      </div>

      {subtab === 'records' && (
        <>
          {savedAccounts.length === 0 && (
            <p className="inline-hint" style={{ marginBottom: 14 }}>请先在「实例」设置中保存至少一台云端实例（阿里云 ECS 或 AWS 光帆），再绑定 DDNS 记录。</p>
          )}
          {dnsAccounts.length === 0 && (
            <p className="inline-hint" style={{ marginBottom: 14 }}>尚未添加 DNS 供应商账号，新记录将使用全局默认密钥（Cloudflare）；也可以在「账号」页添加 DNSPod / 阿里云 / 华为云账号。</p>
          )}

          {editing && (
            <div className="ext-ddns-form">
              <div className="form-grid settings-form">
                <Field label="域名 FQDN">
                  <input placeholder="hk.example.com" value={editing.name} onChange={(e) => setEditing({ ...editing, name: e.target.value })} />
                </Field>
                <SelectField
                  label="DNS 账号"
                  value={String(editing.provider_account_id)}
                  options={[{ value: '0', label: '全局默认密钥（Cloudflare）' }, ...dnsAccounts.map((a) => ({ value: String(a.id), label: `${a.name} · ${providerName(a.provider)}` }))]}
                  onChange={(v) => setEditing({ ...editing, provider_account_id: Number(v) })}
                />
                {editing.provider_account_id === 0 ? (
                  <>
                    <Field label="Cloudflare Zone ID">
                      <input placeholder="Zone ID" value={editing.zone_id} onChange={(e) => setEditing({ ...editing, zone_id: e.target.value })} />
                    </Field>
                    <Field label={editing.token_configured ? '独立 API Token（已配置，留空保持不变）' : '独立 API Token（可选，留空使用全局密钥）'}>
                      <input
                        type="password"
                        placeholder={editing.token_configured ? '已配置独立密钥，留空保持不变' : (defaultTokenConfigured ? '留空将沿用全局密钥' : '未配全局密钥，请填写 Token')}
                        value={editing.api_token || ''}
                        onChange={(e) => setEditing({ ...editing, api_token: e.target.value })}
                        autoComplete="off"
                      />
                    </Field>
                  </>
                ) : (
                  <Field label="Zone ID（留空自动发现，同步后回填）">
                    <input placeholder="自动发现" value={editing.zone_id} onChange={(e) => setEditing({ ...editing, zone_id: e.target.value })} />
                  </Field>
                )}
                <div className="field">
                  <label>记录类型</label>
                  <Segmented value={editing.record_type} options={[['A', 'A (IPv4)'], ['AAAA', 'AAAA (IPv6)']]} onChange={(v) => setEditing({ ...editing, record_type: v as 'A' | 'AAAA' })} />
                </div>
                <Field label={editing.proxied && editingProvider === 'cloudflare' ? 'TTL（代理模式固定为 Auto）' : 'TTL（秒）'}>
                  <input type="number" min={1} max={86400} disabled={editing.proxied && editingProvider === 'cloudflare'} value={editing.proxied && editingProvider === 'cloudflare' ? 1 : editing.ttl} onChange={(e) => setEditing({ ...editing, ttl: Number(e.target.value) || 60 })} />
                </Field>
                <Field label="TCP 探活端口（0 关闭）">
                  <input type="number" min={0} max={65535} value={editing.probe_port} onChange={(e) => setEditing({ ...editing, probe_port: Math.max(0, Math.min(65535, Number(e.target.value) || 0)) })} />
                </Field>
                <SelectField
                  label="切换策略"
                  value={editing.strategy || 'priority'}
                  options={[
                    { value: 'priority', label: '优先级故障切换' },
                    { value: 'balance', label: '流量差值均衡' },
                    { value: 'exhaust', label: '额度耗尽接力' },
                  ]}
                  onChange={(v) => setEditing({ ...editing, strategy: v })}
                />
                {editing.strategy === 'balance' && (
                  <Field label="差值阈值（GB）">
                    <input type="number" min={1} max={100000} value={editing.balance_threshold_gb} onChange={(e) => setEditing({ ...editing, balance_threshold_gb: Math.max(1, Number(e.target.value) || 10) })} />
                  </Field>
                )}
                {editing.strategy === 'exhaust' && (
                  <Field label="耗尽阈值（用量 %）">
                    <input type="number" min={50} max={100} value={editing.exhaust_percent} onChange={(e) => setEditing({ ...editing, exhaust_percent: Math.min(100, Math.max(50, Number(e.target.value) || 95)) })} />
                  </Field>
                )}
                <div className="field">
                  <label>标识颜色（区分不同记录）</label>
                  <div className="ext-color-picker">
                    <button type="button" aria-label="无颜色" className={`ext-color-dot ext-color-dot--none ${editing.color === '' ? 'selected' : ''}`} onClick={() => setEditing({ ...editing, color: '' })} />
                    {GROUP_COLORS.map((c) => (
                      <button key={c} type="button" aria-label={`颜色 ${c}`} className={`ext-color-dot ${editing.color === c ? 'selected' : ''}`} style={{ background: c }} onClick={() => setEditing({ ...editing, color: c })} />
                    ))}
                  </div>
                </div>
              </div>

              <div className="ext-priority-box">
                <div className="ext-priority-box__head">
                  <strong>实例优先级编排（主 → 备自动切换）</strong>
                  <span className="inline-hint">{editing.strategy === 'balance'
                    ? '候选按优先级排列；当前成员与用量最低成员的当月用量差超过阈值时，自动切换到用量最低的健康成员。成员的定时启停时段会自动避让。'
                    : editing.strategy === 'exhaust'
                      ? '当前成员当月用量达到耗尽阈值后，按优先级由下一位健康成员接力；全部接近耗尽时回退首位。成员的定时启停时段会自动避让。'
                      : '按顺序检查实例是否 Running（若填探活端口需 TCP 可达），自动将域名指向最靠前的健康实例，主节点恢复后自动切回。成员的定时启停时段会自动避让。'}</span>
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
                    <div className="ext-priority-add__select">
                      <ElegantSelect id={candidateSelectId} value={String(candidateID || availableCandidates[0].id)} options={availableCandidates.map((a) => ({ value: String(a.id), label: accountLabel(a.id) }))} onChange={(v) => setCandidateID(Number(v))} searchable={false} searchPlaceholder="" />
                    </div>
                    <button type="button" className="button button--secondary button--small" onClick={addCandidate}>
                      <Plus />添加实例
                    </button>
                  </div>
                )}
              </div>

              <div className="toggle-list" style={{ marginTop: 12 }}>
                {editingProvider === 'cloudflare' && (
                  <ToggleRow title="启用 Cloudflare 代理（橙云，TTL 自动设 Auto）" icon={<Shield />} checked={editing.proxied} onChange={(checked) => setEditing({ ...editing, proxied: checked, ttl: checked ? 1 : (editing.ttl === 1 ? 60 : editing.ttl) })} />
                )}
                <ToggleRow title="启用自动同步" icon={<Waypoints />} checked={editing.enabled} onChange={(checked) => setEditing({ ...editing, enabled: checked })} />
              </div>
              <div className="ext-ddns-form__actions">
                <button type="button" className="button button--secondary button--small" onClick={() => setEditing(null)}>取消</button>
                <button type="button" className="button button--primary button--small" onClick={() => void saveRecord()} disabled={saving}>
                  {saving ? <LoaderCircle className="spin" /> : null}保存记录
                </button>
              </div>
            </div>
          )}

          {loading && records.length === 0 ? (
            <div className="subtle-empty"><LoaderCircle className="spin" />读取 DDNS 记录</div>
          ) : records.length === 0 ? (
            <p className="inline-hint">暂无 DDNS 记录，点击「新增记录」即可配置域名与实例优先级编排。</p>
          ) : (
            <div className="ext-records">
              {records.map((rec) => {
                const chain = normalizeAccountIDs(rec)
                const acct = dnsAccountOf(rec)
                return (
                  <div key={rec.id} className="ext-record">
                    <div className="ext-record__info">
                      <div className="ext-record__title">
                        {rec.color && <i className="ext-record__dot" style={{ background: rec.color }} />}
                        <strong>{rec.name}</strong>
                        <span className="ext-badge">{rec.record_type}</span>
                        <span className="ext-badge">{acct ? `${acct.name} · ${providerName(acct.provider)}` : '全局默认 · Cloudflare'}</span>
                        <span className={`ext-badge ${rec.enabled ? 'ext-badge--active' : ''}`}>{rec.enabled ? '自动同步中' : '已暂停'}</span>
                        {rec.proxied && <span className="ext-badge">Proxied</span>}
                        {rec.active_account_id ? <span className="ext-badge ext-badge--active">当前生效：{accountShortLabel(rec.active_account_id)}</span> : null}
                      </div>
                      <div className="ext-record__meta">
                        编排：{chain.map(accountShortLabel).join(' → ')} · TTL：{rec.ttl === 1 ? '自动' : `${rec.ttl}s`}
                        {rec.strategy === 'balance' ? ` · 差值均衡（阈值 ${rec.balance_threshold_gb} GB）` : rec.strategy === 'exhaust' ? ` · 耗尽接力（${rec.exhaust_percent}%）` : ''}
                        {rec.probe_port > 0 ? ` · 探活 TCP:${rec.probe_port}` : ''}
                        {rec.last_ip ? ` · 当前解析：${rec.last_ip}` : ''}
                      </div>
                      {rec.last_error && <div className="ext-record__error">最近错误：{rec.last_error}</div>}
                    </div>
                    <div className="ext-record__actions">
                      <button type="button" className="button button--secondary button--small" onClick={() => void syncRecord(rec.id)} disabled={syncingId === rec.id}>
                        {syncingId === rec.id ? <LoaderCircle className="spin" /> : <RefreshCw />}同步
                      </button>
                      <button type="button" className="mini-icon" aria-label="编辑" title="编辑" onClick={() => openEdit(rec)}>
                        <Edit2 />
                      </button>
                      <button type="button" className="mini-icon icon-button--danger" aria-label="删除" title="删除" onClick={() => void removeRecord(rec.id)}>
                        <Trash2 />
                      </button>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </>
      )}

      {subtab === 'accounts' && (
        <>
          <section className="ext-config-card" aria-label="Cloudflare 全局密钥">
            <div className="ext-config-card__head">
              <div className="ext-config-card__title">
                <KeyRound />
                <strong>Cloudflare 全局密钥</strong>
                <span className={`ext-badge ${defaultTokenConfigured ? 'ext-badge--active' : ''}`}>
                  {defaultTokenConfigured ? '已配置全局密钥' : '未配置'}
                </span>
              </div>
              <p className="inline-hint" style={{ margin: '4px 0 0' }}>
                未绑定 DNS 账号的记录使用此 Token（权限需包含 Zone:DNS:Edit）；绑定了账号的记录使用账号凭据。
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
                <button type="button" className="button button--secondary button--small" onClick={() => void testGlobalToken()} disabled={testingKey === 'global'}>
                  {testingKey === 'global' ? <LoaderCircle className="spin" /> : <ShieldCheck />}校验
                </button>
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
            {accountTest?.key === 'global' && (
              <p className={`ext-test-result ${accountTest.ok ? 'ext-test-result--ok' : 'ext-test-result--err'}`}>
                {accountTest.ok ? <ShieldCheck /> : <X />}{accountTest.message}
              </p>
            )}
          </section>

          {editingAccount && (
            <div className="ext-ddns-form">
              <div className="form-grid settings-form">
                <Field label="账号名称">
                  <input placeholder="如：主域名 DNSPod" value={editingAccount.name} onChange={(e) => setEditingAccount({ ...editingAccount, name: e.target.value })} />
                </Field>
                {editingAccount.id > 0 ? (
                  <Field label="供应商">
                    <input value={providerName(editingAccount.provider)} disabled />
                  </Field>
                ) : (
                  <SelectField
                    label="供应商"
                    value={editingAccount.provider}
                    options={providers.map((p) => ({ value: p.id, label: p.name }))}
                    onChange={(v) => setEditingAccount({ ...editingAccount, provider: v, credentials: {} })}
                  />
                )}
                {(editingMeta?.fields || []).map((f) => {
                  const configured = Boolean(editingAccount.credentials_configured?.[f.key])
                  return (
                    <Field key={f.key} label={configured ? `${f.label}（已配置，留空保持不变）` : f.label}>
                      <input
                        type={f.secret ? 'password' : 'text'}
                        placeholder={configured ? '已加密保存，留空保持不变' : (f.hint || f.label)}
                        value={editingAccount.credentials?.[f.key] || ''}
                        onChange={(e) => setEditingAccount({
                          ...editingAccount,
                          credentials: { ...(editingAccount.credentials || {}), [f.key]: e.target.value },
                        })}
                        autoComplete="off"
                      />
                    </Field>
                  )
                })}
              </div>
              {accountTest?.key === 'form' && (
                <p className={`ext-test-result ${accountTest.ok ? 'ext-test-result--ok' : 'ext-test-result--err'}`}>
                  {accountTest.ok ? <ShieldCheck /> : <X />}{accountTest.message}
                </p>
              )}
              <div className="ext-ddns-form__actions">
                <button type="button" className="button button--secondary button--small" onClick={() => { setEditingAccount(null); setAccountTest(null) }}>取消</button>
                <button
                  type="button"
                  className="button button--secondary button--small"
                  disabled={testingKey === 'form'}
                  onClick={() => void testCredentials('form', {
                    account_id: editingAccount.id > 0 ? editingAccount.id : undefined,
                    provider: editingAccount.provider,
                    credentials: editingAccount.credentials || {},
                  })}
                >
                  {testingKey === 'form' ? <LoaderCircle className="spin" /> : <ShieldCheck />}校验凭据
                </button>
                <button type="button" className="button button--primary button--small" onClick={() => void saveAccount()} disabled={savingAccount}>
                  {savingAccount ? <LoaderCircle className="spin" /> : null}保存账号
                </button>
              </div>
            </div>
          )}

          {dnsAccounts.length === 0 && !editingAccount ? (
            <p className="inline-hint">暂无 DNS 供应商账号。添加后，新建记录时即可选用该账号，Zone 将在同步时自动发现。</p>
          ) : (
            <div className="ext-records">
              {dnsAccounts.map((acct) => {
                const meta = providers.find((p) => p.id === acct.provider)
                const configuredLabels = (meta?.fields || []).filter((f) => acct.credentials_configured?.[f.key]).map((f) => f.label)
                const key = `acct-${acct.id}`
                return (
                  <div key={acct.id} className="ext-record">
                    <div className="ext-record__info">
                      <div className="ext-record__title">
                        <strong>{acct.name}</strong>
                        <span className="ext-badge">{providerName(acct.provider)}</span>
                        <span className="ext-badge ext-badge--active">凭据已加密保存</span>
                      </div>
                      <div className="ext-record__meta">
                        {configuredLabels.length > 0 ? `已配置：${configuredLabels.join('、')}` : '尚未配置凭据'}
                      </div>
                      {accountTest?.key === key && (
                        <p className={`ext-test-result ${accountTest.ok ? 'ext-test-result--ok' : 'ext-test-result--err'}`} style={{ marginTop: 6 }}>
                          {accountTest.ok ? <ShieldCheck /> : <X />}{accountTest.message}
                        </p>
                      )}
                    </div>
                    <div className="ext-record__actions">
                      <button type="button" className="button button--secondary button--small" disabled={testingKey === key} onClick={() => void testCredentials(key, { account_id: acct.id })}>
                        {testingKey === key ? <LoaderCircle className="spin" /> : <ShieldCheck />}校验
                      </button>
                      <button type="button" className="mini-icon" aria-label="编辑" title="编辑" onClick={() => openEditAccount(acct)}>
                        <Edit2 />
                      </button>
                      <button type="button" className="mini-icon icon-button--danger" aria-label="删除" title="删除" onClick={() => void removeAccount(acct.id)}>
                        <Trash2 />
                      </button>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </>
      )}
    </div>
  )
}
