import { useCallback, useEffect, useRef, useState } from 'react'
import { Archive, Database, Download, FileKey2, Fingerprint, FolderArchive, HardDrive, LoaderCircle, LockKeyhole, RefreshCw, ShieldCheck, TriangleAlert, Upload, X } from 'lucide-react'
import { api } from './api'
import { decodeRequestOptions, passkeyAvailable, serializeCredential } from './passkey'
import type { StorageInfo } from './types'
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
  action: 'export' | 'import'
  fileName?: string
  onVerified: (credentials: VerifyCredentials) => Promise<void>
  onClose: () => void
  notify: Notify
}) {
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [passkeyBusy, setPasskeyBusy] = useState(false)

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

  return <div className="modal-layer modal-layer--nested" role="dialog" aria-modal="true" aria-label="备份二次验证">
    <div className="modal-scrim" onClick={onClose} />
    <section className="glass-card backup-modal">
      <header><div><p className="eyebrow">RE-AUTHENTICATION</p><h2>{action === 'export' ? '导出备份' : '导入备份'}</h2></div>
        <button type="button" className="icon-button" aria-label="关闭" onClick={onClose}><X /></button></header>
      {action === 'export'
        ? <p className="muted">备份包包含数据库与主密钥，等于你的全部凭据。导出前需要再次验证身份，下载后请妥善保管该文件。</p>
        : <p className="muted backup-danger"><TriangleAlert />导入将覆盖当前全部配置与历史数据，且管理员密码会变为备份时的密码。导入前系统会自动为当前数据留一份保险备份，导入在重启后生效。{fileName ? `待导入文件：${fileName}` : ''}</p>}
      <div className="field"><label htmlFor="backup-verify-password">管理员密码</label>
        <div className="input-shell"><LockKeyhole /><input id="backup-verify-password" type="password" value={password} autoComplete="current-password" onChange={(event) => setPassword(event.target.value)} onKeyDown={(event) => { if (event.key === 'Enter') void confirmPassword() }} placeholder="输入管理员密码" /></div></div>
      <footer className="settings-footer">
        {passkeyAvailable() && <button type="button" className="button button--secondary" disabled={passkeyBusy || busy} onClick={() => void verifyWithPasskey()}>{passkeyBusy ? <LoaderCircle className="spin" /> : <Fingerprint />}用 Passkey 验证</button>}
        <button type="button" className="button button--secondary" onClick={onClose}>取消</button>
        <button type="button" className="button button--primary" disabled={busy || passkeyBusy} onClick={() => void confirmPassword()}>{busy ? <LoaderCircle className="spin" /> : <ShieldCheck />}{action === 'export' ? '验证并导出' : '验证并导入'}</button>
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
    setVerifyFor(null)
    setImportFile(null)
    onChanged()
    notify('备份已校验并暂存，重启后生效', 'success')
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

    {verifyFor && <VerifyDialog action={verifyFor} fileName={importFile?.name} notify={notify} onClose={() => setVerifyFor(null)}
      onVerified={async (credentials) => { if (verifyFor === 'export') await doExport(credentials); else await doImport(credentials) }} />}
  </section>
}

function MigrationGuides() {
  return <section aria-label="迁移教程" className="backup-guides">
    <div className="section-title"><span><Archive /></span><div><p>MIGRATION GUIDES</p><h3>迁移教程</h3></div></div>

    <details className="backup-guide">
      <summary>Docker 部署：迁移命名卷（默认部署方式）</summary>
      <div className="backup-guide-body">
        <p>默认 compose 使用命名卷 <code>cdt-data</code> 存数据。卷不在项目目录里，而是由 Docker 管理（Linux 上位于 <code>/var/lib/docker/volumes/</code> 下，且 compose 会给卷名加上项目名前缀，如 <code>项目名_cdt-data</code>），换机器时需要手动搬运：</p>
        <ol>
          <li>在旧机器停掉容器：<code>docker compose stop</code>（拷贝前必须停，避免 WAL 未落盘导致数据不一致）。</li>
          <li>用临时容器把卷打包：<code>docker run --rm -v 旧卷名:/data -v "$PWD":/backup alpine tar czf /backup/cdt-data.tar.gz -C /data .</code></li>
          <li>把 <code>cdt-data.tar.gz</code> 拷到新机器，在新机器先 <code>docker compose up -d</code> 建好卷后停掉，再解包回去：<code>docker run --rm -v 新卷名:/data -v "$PWD":/backup alpine tar xzf /backup/cdt-data.tar.gz -C /data</code></li>
          <li>重新 <code>docker compose up -d</code>，用原管理员密码登录，核对账号与历史数据。</li>
        </ol>
        <p className="backup-warning"><TriangleAlert />注意：<code>docker compose down -v</code> 会连卷一起删除，数据无法恢复；换目录重新部署会新建空卷，老数据还在旧卷里，不要误以为数据丢失。</p>
      </div>
    </details>

    <details className="backup-guide">
      <summary>Docker 部署：改用 ./data 绑定目录</summary>
      <div className="backup-guide-body">
        <p>把 compose 的卷改成绑定挂载后，数据就落在项目目录里，迁移即拷目录：</p>
        <ol>
          <li>停容器后，把卷里的内容按上一节的方法解到项目目录的 <code>data/</code> 文件夹（或从旧部署直接拷贝整个 <code>data/</code>）。</li>
          <li>compose 里把 <code>cdt-data:/data</code> 改为 <code>./data:/data</code>，并删掉底部的 <code>volumes:</code> 声明。</li>
          <li>修权限：容器以非 root 用户 65532 运行，宿主机目录属主不对会启动失败。执行 <code>sudo chown -R 65532:65532 ./data</code> 后再启动。</li>
          <li>之后迁移只需停容器、拷贝整个 <code>data/</code> 目录到新机器同样位置即可。</li>
        </ol>
      </div>
    </details>

    <details className="backup-guide">
      <summary>二进制部署：整目录迁移</summary>
      <div className="backup-guide-body">
        <ol>
          <li>停掉正在运行的 cdt-monitor 进程。</li>
          <li>把数据目录（默认程序旁的 <code>data/</code>，或 <code>--data</code> / <code>CDT_DATA_DIR</code> 指定的目录）整个拷贝到新机器。</li>
          <li>新机器上用同样的 <code>--data</code> 路径启动新版程序，首次启动会自动补齐数据库结构。</li>
        </ol>
      </div>
    </details>

    <details className="backup-guide">
      <summary>通用铁律（所有部署方式）</summary>
      <div className="backup-guide-body">
        <ul>
          <li><code>data.sqlite</code> 与 <code>master.key</code> 必须成对迁移：只有数据库没有主密钥，里面加密保存的 AccessKey Secret 与通知凭据将无法解密。</li>
          <li>拷贝前必须停服务：数据库是 WAL 模式，运行中直接拷文件可能漏掉未落盘的数据。用上面的「导出备份」则不需要停服务，它走热备份快照。</li>
          <li>迁移完成后先登录核对账号、历史流量与通知配置，再让自动化任务继续运行。</li>
        </ul>
      </div>
    </details>
  </section>
}

export function BackupSettings({ notify }: { notify: Notify }) {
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
    <MigrationGuides />
  </div>
}
