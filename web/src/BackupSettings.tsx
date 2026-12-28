import { useCallback, useEffect, useId, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { Archive, Cloud, Database, Download, FileKey2, Fingerprint, FolderArchive, HardDrive, LoaderCircle, LockKeyhole, RefreshCw, ShieldCheck, TriangleAlert, Upload, X } from 'lucide-react'
import { api } from './api'
import { decodeRequestOptions, passkeyAvailable, serializeCredential } from './passkey'
import { Field, ToggleRow } from './controls'
import TimePicker from './TimePicker'
import { defaultConfig } from './types'
import type { BackupConfig, Config, RemoteBackupFile, StorageInfo } from './types'
import { Presence, usePresenceLeaving } from './motion/Presence'
import './backup.css'

type Notify = (message: string, tone?: 'success' | 'error' | 'info') => void
type VerifyCredentials = { password: string } | { verify_token: string }
type PasskeyCeremony = { session_id: string; public_key: { publicKey: Record<string, unknown> } }

function formatBytes(bytes: number) {
  if (!Number.isFinite(bytes) || bytes < 0) return '-'
  if (bytes < 1024) return `${bytes} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let value = bytes / 1024
  let unit = 0
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++ }
  return `${value >= 100 ? Math.round(value) : value.toFixed(1)} ${units[unit]}`
}

function csrfToken() {
  const prefix = 'cdt_csrf='
  const value = document.cookie.split('; ').find((part) => part.startsWith(prefix))
  return value ? decodeURIComponent(value.slice(prefix.length)) : ''
}

async function rawFetch(path: string, init: RequestInit) {
  const headers = new Headers(init.headers)
  const csrf = csrfToken()
  if (csrf) headers.set('X-CDT-CSRF', csrf)
  return fetch(path, { ...init, headers, credentials: 'same-origin' })
}

async function errorMessage(response: Response, fallback: string) {
  const body = await response.json().catch(() => ({})) as { error?: { message?: string } }
  return body?.error?.message ?? `${fallback}（HTTP ${response.status}）`
}

function StorageOverview({ info, loading, onRefresh }: { info: StorageInfo | null; loading: boolean; onRefresh: () => void }) {
  return <section aria-label="存储概览">
    <div className="section-title-row">
      <div className="section-title"><span><HardDrive /></span><div><p>STORAGE</p><h3>存储概览</h3></div></div>
      <button type="button" className="button button--secondary button--small" onClick={onRefresh} disabled={loading}>{loading ? <LoaderCircle className="spin" /> : <RefreshCw />}刷新</button>
    </div>
    {loading && !info ? <div className="subtle-empty"><LoaderCircle className="spin" />读取存储信息</div> : info ? <>
      <div className="backup-stats">
        <div className="backup-stat"><span><Database /></span><div><label>数据库 data.sqlite</label><strong>{formatBytes(info.database_bytes)}</strong></div></div>
        <div className="backup-stat"><span><FolderArchive /></span><div><label>未落盘 WAL</label><strong>{formatBytes(info.wal_bytes)}</strong></div></div>
        <div className="backup-stat"><span><Archive /></span><div><label>数据目录总占用</label><strong>{formatBytes(info.total_bytes)}</strong></div></div>
        <div className="backup-stat"><span><FileKey2 /></span><div><label>主密钥 master.key</label><strong>{info.master_key_present ? '已就绪' : '缺失'}</strong></div></div>
      </div>
      <p className="inline-hint">数据目录：{info.data_dir}。全部数据只包含 data.sqlite 与 master.key 两件，迁移与备份都以它们为准。</p>
    </> : <p className="inline-hint">存储信息读取失败，请点刷新重试。</p>}
  </section>
}

function VerifyDialog({ action, fileName, onVerified, onClose, notify }: {
  action: 'export' | 'import' | 'upload' | 'download'
  fileName?: string
  onVerified: (credentials: VerifyCredentials) => Promise<void>
  onClose: () => void
  notify: Notify
}) {
  const titleId = useId()
  const passwordId = useId()
  const isLeaving = usePresenceLeaving()
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [passkeyBusy, setPasskeyBusy] = useState(false)

  useEffect(() => {
    if (isLeaving) return
    const onEscape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.isComposing) return
      event.preventDefault()
      event.stopPropagation()
      onClose()
    }
    document.addEventListener('keydown', onEscape, true)
    return () => document.removeEventListener('keydown', onEscape, true)
  }, [isLeaving, onClose])

  const confirmPassword = async () => {
    if (!password) { notify('请输入管理员密码', 'error'); return }
    setBusy(true)
    try { await onVerified({ password }) } finally { setBusy(false) }
  }

  const verifyWithPasskey = async () => {
    setPasskeyBusy(true)
    try {
      const begin = await api<PasskeyCeremony>('/api/v1/backup/passkeys/begin', { method: 'POST', body: '{}' })
      const credential = await navigator.credentials.get({ publicKey: decodeRequestOptions(begin.public_key.publicKey) })
      if (!(credential instanceof PublicKeyCredential)) throw new Error('未选择 Passkey')
      const result = await api<{ verify_token: string }>(`/api/v1/backup/passkeys/complete?session_id=${encodeURIComponent(begin.session_id)}`, { method: 'POST', body: JSON.stringify(serializeCredential(credential)) })
      await onVerified({ verify_token: result.verify_token })
    } catch (cause) {
      notify(cause instanceof Error ? cause.message : 'Passkey 验证失败', 'error')
    } finally { setPasskeyBusy(false) }
  }

  return <div className="modal-layer modal-layer--nested backup-modal-layer" role="dialog" aria-modal="true" aria-labelledby={titleId}>
    <div className="modal-scrim" onClick={onClose} />
    <section className="backup-modal">
      <header><div><p className="eyebrow">RE-AUTHENTICATION</p><h2 id={titleId}>{{ export: '导出备份', import: '导入备份', upload: '上传云备份', download: '下载云备份' }[action]}</h2></div>
        <button type="button" className="icon-button" aria-label="关闭" onClick={onClose}><X /></button></header>
      <div className="backup-modal__body">
        {action === 'export' && <p className="muted">备份包包含数据库与主密钥，等于你的全部凭据。导出前需要再次验证身份，下载后请妥善保管该文件。</p>}
        {action === 'import' && <p className="muted backup-danger"><TriangleAlert />导入将覆盖当前全部配置与历史数据，且管理员密码会变为备份时的密码。导入前系统会自动为当前数据留一份保险备份，导入在重启后生效。备份中的已启用扩展（含 AWS 光帆、DDNS、在线终端）也会按备份状态恢复；若曾启用 AWS 光帆，重启后将立即恢复轮询与超限停机。{fileName ? `待导入文件：${fileName}` : ''}</p>}
        {action === 'upload' && <p className="muted">把当前数据库与主密钥打包上传到 WebDAV（使用已保存的云备份配置）。上传前需要再次验证身份。</p>}
        {action === 'download' && <p className="muted backup-danger"><TriangleAlert />从云端下载该备份并暂存导入，重启后将覆盖当前全部配置与历史数据，管理员密码也会变为备份时的密码。导入前系统会自动为当前数据留一份保险备份。备份中的已启用扩展（含 AWS 光帆、DDNS、在线终端）也会按备份状态恢复；若曾启用 AWS 光帆，重启后将立即恢复轮询与超限停机。{fileName ? `待下载文件：${fileName}` : ''}</p>}
        <div className="field"><label htmlFor={passwordId}>管理员密码</label>
          <div className="input-shell"><LockKeyhole /><input id={passwordId} type="password" value={password} autoComplete="current-password" autoFocus onChange={(event) => setPassword(event.target.value)} onKeyDown={(event) => { if (event.key === 'Enter' && !event.nativeEvent.isComposing) void confirmPassword() }} placeholder="输入管理员密码" /></div></div>
      </div>
      <footer className="settings-footer">
        {passkeyAvailable() && <button type="button" className="button button--secondary backup-modal__passkey" disabled={passkeyBusy || busy} onClick={() => void verifyWithPasskey()}>{passkeyBusy ? <LoaderCircle className="spin" /> : <Fingerprint />}用 Passkey 验证</button>}
        <button type="button" className="button button--secondary" onClick={onClose}>取消</button>
        <button type="button" className="button button--primary" disabled={busy || passkeyBusy} onClick={() => void confirmPassword()}>{busy ? <LoaderCircle className="spin" /> : <ShieldCheck />}{{ export: '验证并导出', import: '验证并导入', upload: '验证并上传', download: '验证并下载' }[action]}</button>
      </footer>
    </section>
  </div>
}

function ExportImport({ info, notify, onChanged }: { info: StorageInfo | null; notify: Notify; onChanged: () => void }) {
  const [verifyFor, setVerifyFor] = useState<'export' | 'import' | null>(null)
  const [importFile, setImportFile] = useState<File | null>(null)
  const [dragging, setDragging] = useState(false)
  const [restarting, setRestarting] = useState(false)
  const fileInput = useRef<HTMLInputElement>(null)

  const doExport = async (credentials: VerifyCredentials) => {
    const response = await rawFetch('/api/v1/backup/export', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(credentials),
    })
    if (!response.ok) { notify(await errorMessage(response, '导出失败'), 'error'); return }
    const blob = await response.blob()
    const disposition = response.headers.get('Content-Disposition') || ''
    const matched = /filename="?([^";]+)"?/.exec(disposition)
    const url = URL.createObjectURL(blob)
    const anchor = document.createElement('a')
    anchor.href = url
    anchor.download = matched ? matched[1] : 'cdt-monitor-backup.zip'
    anchor.click()
    URL.revokeObjectURL(url)
    setVerifyFor(null)
    notify('备份已导出，请妥善保管该文件', 'success')
  }

  const doImport = async (credentials: VerifyCredentials) => {
    if (!importFile) return
    const form = new FormData()
    form.set('file', importFile)
    if ('password' in credentials) form.set('password', credentials.password)
    else form.set('verify_token', credentials.verify_token)
    const response = await rawFetch('/api/v1/backup/import', { method: 'POST', body: form })
    if (!response.ok) { notify(await errorMessage(response, '导入失败'), 'error'); return }
    const result = await response.json().catch(() => ({})) as { message?: string }
    setVerifyFor(null)
    setImportFile(null)
    onChanged()
    notify(result.message || '备份已校验并暂存，重启后生效', 'success')
  }

  const restart = async () => {
    setRestarting(true)
    try {
      const result = await api<{ message: string }>('/api/v1/backup/restart', { method: 'POST', body: '{}' })
      notify(result.message, 'info')
      window.setTimeout(() => window.location.reload(), 5000)
    } catch (cause) {
      notify(cause instanceof Error ? cause.message : '重启失败，请手动重启程序', 'error')
      setRestarting(false)
    }
  }

  const pickFile = (file: File | null) => {
    if (!file) return
    if (!file.name.toLowerCase().endsWith('.zip')) { notify('请选择 .zip 备份文件', 'error'); return }
    setImportFile(file)
    setVerifyFor('import')
  }

  return <section aria-label="导出与导入" className="backup-actions-section">
    <div className="section-title"><span><ShieldCheck /></span><div><p>EXPORT & IMPORT</p><h3>导出 / 导入</h3></div></div>

    {info?.pending_import && <div className="backup-pending" role="alert">
      <TriangleAlert />
      <div><b>有一份导入的备份等待生效</b><span>重启程序后将切换到导入的数据；在此之前当前数据不受影响。</span></div>
      <button type="button" className="button button--primary button--small" onClick={() => void restart()} disabled={restarting}>{restarting ? <LoaderCircle className="spin" /> : <RefreshCw />}立即重启</button>
    </div>}

    <div className="backup-actions">
      <div className="backup-action-card">
        <b>导出备份</b>
        <p>把当前数据库与主密钥打成一个 ZIP 包（热备份，导出期间监控照常运行）。</p>
        <button type="button" className="button button--primary" onClick={() => setVerifyFor('export')}><Download />导出备份包</button>
      </div>
      <div className="backup-action-card">
        <b>导入备份</b>
        <p>选择此前导出的 ZIP 包。导入只暂存，重启后才生效；导入前会自动备份当前数据。</p>
        <div className={`backup-drop ${dragging ? 'dragging' : ''}`}
          onDragOver={(event) => { event.preventDefault(); setDragging(true) }}
          onDragLeave={() => setDragging(false)}
          onDrop={(event) => { event.preventDefault(); setDragging(false); pickFile(event.dataTransfer.files?.[0] ?? null) }}>
          <Upload />
          <span>拖放 .zip 到这里，或</span>
          <button type="button" className="button button--secondary button--small" onClick={() => fileInput.current?.click()}>选择文件</button>
          <input ref={fileInput} type="file" accept=".zip,application/zip" hidden onChange={(event) => { pickFile(event.target.files?.[0] ?? null); event.target.value = '' }} />
        </div>
      </div>
    </div>

    {createPortal(
      <Presence show={verifyFor !== null}>
        {verifyFor && <VerifyDialog action={verifyFor} fileName={importFile?.name} notify={notify} onClose={() => setVerifyFor(null)}
          onVerified={async (credentials) => { if (verifyFor === 'export') await doExport(credentials); else await doImport(credentials) }} />}
      </Presence>,
      document.body,
    )}
  </section>
}

function CloudTargetSection({ target, title, enabled, onToggle, notify, onChanged, children }: {
  target: 'webdav' | 'ftp'
  title: string
  enabled: boolean
  onToggle: (checked: boolean) => void
  notify: Notify
  onChanged: () => void
  children: React.ReactNode
}) {
  const [files, setFiles] = useState<RemoteBackupFile[] | null>(null)
  const [listing, setListing] = useState(false)
  const [testing, setTesting] = useState(false)
  const [verifyFor, setVerifyFor] = useState<'upload' | 'download' | null>(null)
  const [downloadName, setDownloadName] = useState('')

  const test = async () => {
    setTesting(true)
    try {
      const result = await api<{ message: string }>('/api/v1/backup/cloud/test', { method: 'POST', body: JSON.stringify({ target }) })
      notify(result.message, 'success')
    } catch (cause) {
      notify(cause instanceof Error ? cause.message : '连接失败', 'error')
    } finally { setTesting(false) }
  }

  const list = useCallback(async () => {
    setListing(true)
    try {
      const result = await api<{ files: RemoteBackupFile[] }>(`/api/v1/backup/cloud/list?target=${target}`)
      setFiles(result.files)
    } catch (cause) {
      notify(cause instanceof Error ? cause.message : '读取远程备份失败', 'error')
    } finally { setListing(false) }
  }, [notify, target])

  const doUpload = async (credentials: VerifyCredentials) => {
    const response = await rawFetch('/api/v1/backup/cloud/upload', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ target, ...credentials }),
    })
    if (!response.ok) { notify(await errorMessage(response, '上传失败'), 'error'); return }
    const result = await response.json() as { message: string }
    setVerifyFor(null)
    notify(result.message, 'success')
    void list()
  }

  const doDownload = async (credentials: VerifyCredentials) => {
    const response = await rawFetch('/api/v1/backup/cloud/download', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ target, name: downloadName, ...credentials }),
    })
    if (!response.ok) { notify(await errorMessage(response, '下载失败'), 'error'); return }
    const result = await response.json().catch(() => ({})) as { message?: string }
    setVerifyFor(null)
    onChanged()
    notify(result.message || '云端备份已下载并暂存，重启后生效', 'success')
  }

  return <div className="backup-target">
    <ToggleRow title={title} icon={<Cloud />} checked={enabled} onChange={onToggle} />
    {enabled && <>
      <div className="form-grid settings-form">{children}</div>
      <div className="backup-cloud-actions">
        <button type="button" className="button button--secondary" onClick={() => void test()} disabled={testing}>{testing ? <LoaderCircle className="spin" /> : <Cloud />}测试连接</button>
        <button type="button" className="button button--primary" onClick={() => setVerifyFor('upload')}><Upload />立即上传</button>
        <button type="button" className="button button--secondary" onClick={() => void list()} disabled={listing}>{listing ? <LoaderCircle className="spin" /> : <RefreshCw />}远程列表</button>
      </div>
      {files !== null && <div className="key-list backup-remote-list">
        {files.length === 0 ? <div className="subtle-empty"><Cloud />云端暂无备份</div> : files.map((file) => <div className="key-row" key={file.name}>
          <div className="key-icon"><Archive /></div>
          <div><b>{file.name}</b><span>{formatBytes(file.size)} · {new Date(file.modified).toLocaleString('zh-CN')}</span></div>
          <button type="button" className="button button--secondary button--small" onClick={() => { setDownloadName(file.name); setVerifyFor('download') }}><Download />下载并暂存</button>
        </div>)}
      </div>}
    </>}
    {createPortal(
      <Presence show={verifyFor !== null}>
        {verifyFor && <VerifyDialog action={verifyFor} fileName={downloadName} notify={notify} onClose={() => setVerifyFor(null)}
          onVerified={async (credentials) => { if (verifyFor === 'upload') await doUpload(credentials); else await doDownload(credentials) }} />}
      </Presence>,
      document.body,
    )}
  </div>
}

function CloudBackup({ config, onChange, notify, onChanged }: {
  config: Config
  onChange: (config: Config) => void
  notify: Notify
  onChanged: () => void
}) {
  const backup: BackupConfig = { ...defaultConfig().backup, ...(config.backup ?? {}) }
  const set = (patch: Partial<BackupConfig>) => onChange({ ...config, backup: { ...backup, ...patch } })
  const anyEnabled = backup.webdav_enabled || backup.ftp_enabled

  return <section aria-label="云备份" className="backup-actions-section">
    <div className="section-title"><span><Cloud /></span><div><p>CLOUD BACKUP</p><h3>云备份</h3></div></div>

    <CloudTargetSection target="webdav" title="WebDAV" enabled={backup.webdav_enabled} onToggle={(checked) => set({ webdav_enabled: checked })} notify={notify} onChanged={onChanged}>
      <Field label="WebDAV 地址"><input value={backup.webdav_url} onChange={(event) => set({ webdav_url: event.target.value })} placeholder="https://dav.example.com/remote.php/dav/files/you" /></Field>
      <Field label="远程目录"><input value={backup.webdav_dir} onChange={(event) => set({ webdav_dir: event.target.value })} placeholder="cdt-monitor" /></Field>
      <Field label="用户名"><input value={backup.webdav_username} onChange={(event) => set({ webdav_username: event.target.value })} autoComplete="username" /></Field>
      <Field label={`密码${backup.webdav_password_configured ? ' · 已配置' : ''}`}><input type="password" value={backup.webdav_password || ''} onChange={(event) => set({ webdav_password: event.target.value })} placeholder={backup.webdav_password_configured ? '留空保持不变' : ''} autoComplete="new-password" /></Field>
    </CloudTargetSection>

    <CloudTargetSection target="ftp" title="FTP" enabled={backup.ftp_enabled} onToggle={(checked) => set({ ftp_enabled: checked })} notify={notify} onChanged={onChanged}>
      <Field label="FTP 主机（可带 :端口）"><input value={backup.ftp_host} onChange={(event) => set({ ftp_host: event.target.value })} placeholder="ftp.example.com:21" /></Field>
      <Field label="远程目录"><input value={backup.ftp_dir} onChange={(event) => set({ ftp_dir: event.target.value })} placeholder="cdt-monitor" /></Field>
      <Field label="用户名"><input value={backup.ftp_username} onChange={(event) => set({ ftp_username: event.target.value })} autoComplete="username" /></Field>
      <Field label={`密码${backup.ftp_password_configured ? ' · 已配置' : ''}`}><input type="password" value={backup.ftp_password || ''} onChange={(event) => set({ ftp_password: event.target.value })} placeholder={backup.ftp_password_configured ? '留空保持不变' : ''} autoComplete="new-password" /></Field>
    </CloudTargetSection>

    {anyEnabled && <div className="form-grid settings-form">
      <ToggleRow title="每日定时备份（全部已启用目标）" icon={<RefreshCw />} checked={backup.schedule_enabled} onChange={(checked) => set({ schedule_enabled: checked })} />
      {backup.schedule_enabled && <TimePicker label="备份时间（按系统时区）" value={backup.schedule_time} onChange={(value) => set({ schedule_time: value })} />}
      <Field label="每个目标最多保留份数"><input type="number" min={1} max={365} value={backup.retention} onChange={(event) => set({ retention: Math.max(1, Math.min(365, Number(event.target.value) || 7)) })} /></Field>
    </div>}
    <p className="inline-hint">备份文件名带日期时间；超保留份数时自动删最旧一份。测试、上传与远程列表使用<b>已保存</b>的配置：改完字段请先点底部「保存更改」。定时备份走热备份，不影响监控运行。</p>
  </section>
}

function MigrationGuides() {
  return <section aria-label="迁移教程" className="backup-guides">
    <div className="section-title"><span><Archive /></span><div><p>MIGRATION GUIDES</p><h3>迁移教程</h3></div></div>

    <details className="backup-guide">
      <summary>Docker：迁移命名卷（默认方式）</summary>
      <div className="backup-guide-body">
        <p>数据存在 Docker 命名卷里，不在项目目录，迁移分四步：</p>
        <ol>
          <li>旧机停容器（必须停，防数据不一致）：
            <code className="backup-cmd">docker compose stop</code></li>
          <li>把卷打包成一个文件（卷名带项目名前缀，如 <code>项目名_cdt-data</code>）：
            <code className="backup-cmd">docker run --rm -v 卷名:/data -v "$PWD":/backup alpine tar czf /backup/cdt-data.tar.gz -C /data .</code></li>
          <li>文件拷到新机；新机先 <code>docker compose up -d</code> 建卷、再停掉，把数据解回去：
            <code className="backup-cmd">docker run --rm -v 卷名:/data -v "$PWD":/backup alpine tar xzf /backup/cdt-data.tar.gz -C /data</code></li>
          <li><code>docker compose up -d</code> 启动，用原密码登录核对数据。</li>
        </ol>
        <p className="backup-warning"><TriangleAlert />警告：<code>docker compose down -v</code> 会连卷一起删，数据不可恢复；换目录部署会新建空卷，老数据还在旧卷里，别误判为丢失。</p>
      </div>
    </details>

    <details className="backup-guide">
      <summary>Docker：改用 ./data 目录</summary>
      <div className="backup-guide-body">
        <p>改成绑定目录后，数据就在项目里，迁移即拷目录：</p>
        <ol>
          <li>compose 里把 <code>cdt-data:/data</code> 改为 <code>./data:/data</code>，删掉底部 <code>volumes:</code> 声明；数据按上一节解到 <code>data/</code>，或整目录拷贝。</li>
          <li>修属主（容器以用户 65532 运行，不修会启动失败）：
            <code className="backup-cmd">sudo chown -R 65532:65532 ./data</code></li>
          <li>启动后登录核对。</li>
        </ol>
      </div>
    </details>

    <details className="backup-guide">
      <summary>二进制：整目录迁移</summary>
      <div className="backup-guide-body">
        <ol>
          <li>停掉 cdt-monitor 进程。</li>
          <li>把数据目录整个拷到新机（默认程序旁的 <code>data/</code>，或 <code>--data</code> / <code>CDT_DATA_DIR</code> 指定处）。</li>
          <li>新机以相同路径启动，数据库结构会自动补齐。</li>
        </ol>
      </div>
    </details>

    <details className="backup-guide">
      <summary>通用铁律</summary>
      <div className="backup-guide-body">
        <ul>
          <li><code>data.sqlite</code> 与 <code>master.key</code> 必须成对：缺主密钥，库里加密的密钥与凭据解不开。</li>
          <li>手工拷文件前先停服务：WAL 模式下运行中拷会漏数据。用页首「导出备份」是热备份，不用停。</li>
          <li>迁完先登录核对账号与历史，再让自动化任务继续。</li>
        </ul>
      </div>
    </details>
  </section>
}

export function BackupSettings({ config, onChange, notify }: { config: Config; onChange: (config: Config) => void; notify: Notify }) {
  const [info, setInfo] = useState<StorageInfo | null>(null)
  const [loading, setLoading] = useState(true)

  const load = useCallback(async () => {
    setLoading(true)
    try {
      setInfo(await api<StorageInfo>('/api/v1/system/storage'))
    } catch (cause) {
      notify(cause instanceof Error ? cause.message : '读取存储信息失败', 'error')
    } finally {
      setLoading(false)
    }
  }, [notify])

  useEffect(() => { void load() }, [load])

  return <div className="settings-section">
    <StorageOverview info={info} loading={loading} onRefresh={() => void load()} />
    <ExportImport info={info} notify={notify} onChanged={() => void load()} />
    <CloudBackup config={config} onChange={onChange} notify={notify} onChanged={() => void load()} />
    <MigrationGuides />
  </div>
}
