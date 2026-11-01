import { FormEvent, useCallback, useEffect, useState } from 'react'
import { Activity, AlertTriangle, Bell, CheckCircle2, Code2, Crosshair, FileClock, HeartPulse, Languages, LogOut, Network, RefreshCw, Server, ShieldCheck, Users, WifiOff } from 'lucide-react'
import { api, APIError, setUnauthorizedHandler } from './api'
import { errorText, say, t } from './i18n'
import type { Admin, Locale, Page } from './types'
import { AdminsPage, DiagnosticsPage, EventsPage, NodesPage, OverviewPage, RevisionPanel, TrafficPage, UsersPage } from './PhasePages'

type BootState = 'checking' | 'ready' | 'offline'

export function App() {
  const [locale, setLocale] = useState<Locale>('zh-CN')
  const [admin, setAdmin] = useState<Admin | null>(null)
  const [boot, setBoot] = useState<BootState>('checking')
  const [bootError, setBootError] = useState('')
  const [bootKey, setBootKey] = useState(0)
  const [page, setPage] = useState<Page>('overview')
  const [status, setStatus] = useState<import('./types').SystemStatus | null>(null)
  const [statusError, setStatusError] = useState('')
  const [nodes, setNodes] = useState<import('./types').Node[]>([])
  const [selectedNode, setSelectedNode] = useState('')
  const [toast, setToast] = useState('')
  const c = t(locale)

  useEffect(() => setUnauthorizedHandler(() => {
    setAdmin(null)
    setStatus(null)
    setPage('overview')
  }), [])

  useEffect(() => {
    let cancelled = false
    setBoot('checking')
    setBootError('')
    api.me().then((result) => {
      if (cancelled) return
      if (!result) throw new Error('the session has no administrator')
      setAdmin(result)
      setBoot('ready')
    }).catch((error) => {
      if (cancelled) return
      if (error instanceof APIError && error.status === 401) {
        setAdmin(null)
        setBoot('ready')
        return
      }
      setBootError(errorText(locale, error))
      setBoot('offline')
    })
    return () => { cancelled = true }
  }, [bootKey, locale])

  const refreshStatus = useCallback(async () => {
    try {
      const next = await api.status()
      setStatus(next)
      setStatusError('')
    } catch (error) {
      if (error instanceof APIError && error.status === 401) return
      setStatusError(errorText(locale, error))
    }
  }, [locale])

  const refreshNodes = useCallback(async () => {
    try {
      const result = await api.controlNodes()
      setNodes(result.nodes)
      setSelectedNode((current) => current || result.nodes.find((node) => node.id === status?.node_id)?.id || result.nodes[0]?.id || '')
    } catch (error) {
      if (!(error instanceof APIError && error.status === 401)) setStatusError(errorText(locale, error))
    }
  }, [locale, status?.node_id])

  useEffect(() => {
    if (!admin) return
    let cancelled = false
    const load = () => { if (!cancelled) { void refreshStatus(); void refreshNodes() } }
    load()
    const timer = window.setInterval(load, 15000)
    return () => { cancelled = true; window.clearInterval(timer) }
  }, [admin, refreshStatus, refreshNodes])

  useEffect(() => {
    if (admin && admin.role !== 'OWNER' && page === 'admins') setPage('overview')
  }, [admin, page])

  if (boot === 'checking') {
    return <div className="center-screen"><RefreshCw className="spin" /> {c.loading}</div>
  }
  if (boot === 'offline') {
    return <div className="center-screen offline-screen"><WifiOff />
      <div><strong>{c.offline}</strong><p>{bootError}</p></div>
      <button className="primary" onClick={() => { void setBootKey((value) => value + 1) }}><RefreshCw size={16} />{c.retry}</button>
    </div>
  }
  if (!admin) {
    return <Login locale={locale} onLocale={setLocale} onLogin={(next) => { setAdmin(next); setPage('overview') }} />
  }

  const healthy = !!status?.readiness.ready && !!status.core.running
  const node = selectedNode || status?.node_id || ''
  const nodeInfo = nodes.find((item) => item.id === node)
  const nav: [Page, string, typeof Server][] = [
    ['overview', c.overview, Activity],
    ['nodes', c.nodes, Network],
    ['inbounds', c.inbounds, Server],
    ['users', c.users, Users],
    ['traffic', c.traffic, Activity],
    ['config', c.config, Code2],
    ['health', c.health, HeartPulse],
    ['events', c.events, Bell],
    ['diagnostics', c.diagnostics, Crosshair],
    ['audit', c.audit, FileClock],
  ]
  if (admin.role === 'OWNER') nav.push(['admins', c.admins, ShieldCheck])

  async function signOut() {
    try { await api.logout() } catch { /* local state is cleared regardless */ }
    setAdmin(null)
    setStatus(null)
    setPage('overview')
  }

  return <div className="app-shell">
    <header className="topbar">
      <div className="brand"><span className="brand-mark"><Server size={18} /></span><strong>NetDock</strong></div>
      <div className="node-picker" title={statusError || undefined}>
        <Dot ok={nodeInfo?.agent_managed ? nodeInfo.agent_status === 'ONLINE' : healthy} />
        <select aria-label={say(locale, '选择节点', 'Select node')} value={node} onChange={(event) => setSelectedNode(event.target.value)}>
          {nodes.length === 0 && <option value="">{say(locale, '等待节点', 'Waiting for nodes')}</option>}
          {nodes.map((item) => <option key={item.id} value={item.id}>{item.name}{item.agent_managed ? ` · ${item.agent_status || 'UNKNOWN'}` : ''}</option>)}
        </select>
      </div>
      <div className="top-actions">
        <span className={`role-chip role-${admin.role.toLowerCase()}`}>{admin.role}</span>
        <span className="admin-name">{admin.username}</span>
        <button title={say(locale, '切换语言', 'Switch language')} onClick={() => setLocale(locale === 'zh-CN' ? 'en' : 'zh-CN')}><Languages size={17} />{locale === 'zh-CN' ? '中文' : 'English'}</button>
        <button title={c.logout} onClick={() => { void signOut() }}><LogOut size={17} /></button>
        <span className="avatar">{admin.username[0]?.toUpperCase()}</span>
      </div>
    </header>
    <aside className="sidebar">
      <div className="node-summary">
        <Dot ok={healthy} />
        <div><strong>{nodeInfo?.name || c.node}</strong><small>{nodeInfo?.advertised_host || node || 'netdock.local'}</small></div>
        <span className={healthy ? 'healthy-label' : 'danger-label'}>{healthy ? say(locale, '健康', 'Healthy') : say(locale, '需处理', 'Degraded')}</span>
      </div>
      <nav>{nav.map(([id, label, Icon]) => <button key={id} className={page === id ? 'active' : ''} onClick={() => setPage(id)}>
        <Icon size={18} /><span>{label}</span>{id === 'health' && status && !healthy && <span className="alert-count">!</span>}
      </button>)}</nav>
      <div className="sidebar-foot"><HeartPulse size={17} /><span>API</span><Dot ok={!!status} /></div>
    </aside>
    <main>
      {toast && <Toast message={toast} close={() => setToast('')} />}
      {statusError && <div className="inline-warning status-banner"><AlertTriangle size={16} /><span>{statusError}</span><button onClick={() => { void refreshStatus() }}>{c.retry}</button></div>}
      {page === 'overview' && <OverviewPage locale={locale} status={status} node={node} fail={setToast} onOpenEvents={() => setPage('events')} />}
      {page === 'nodes' && <NodesPage locale={locale} role={admin.role} selected={node} onSelect={setSelectedNode} onChanged={() => { void refreshNodes() }} fail={setToast} />}
      {page === 'inbounds' && <Inbounds locale={locale} node={node} role={admin.role} fail={setToast} />}
      {page === 'users' && <UsersPage locale={locale} node={node} role={admin.role} fail={setToast} />}
      {page === 'traffic' && <TrafficPage locale={locale} node={node} fail={setToast} />}
      {page === 'config' && <ConfigWithRevisions locale={locale} node={node} role={admin.role} agentManaged={!!nodeInfo?.agent_managed} fail={setToast} />}
      {page === 'health' && <Health locale={locale} status={status} node={node} role={admin.role} agentManaged={!!nodeInfo?.agent_managed} refresh={() => { void refreshStatus() }} fail={setToast} />}
      {page === 'events' && <EventsPage locale={locale} node={node} role={admin.role} fail={setToast} />}
      {page === 'diagnostics' && <DiagnosticsPage locale={locale} node={node} role={admin.role} fail={setToast} />}
      {page === 'audit' && <Audit locale={locale} fail={setToast} />}
      {page === 'admins' && admin.role === 'OWNER' && <AdminsPage locale={locale} current={admin} fail={setToast} />}
    </main>
  </div>
}

function Login({ locale, onLocale, onLogin }: { locale: Locale; onLocale: (l: Locale) => void; onLogin: (a: Admin) => void }) {
  const c = t(locale)
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  async function submit(event: FormEvent) {
    event.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    try {
      onLogin(await api.login(username.trim(), password))
    } catch (cause) {
      setError(errorText(locale, cause))
    } finally {
      setBusy(false)
    }
  }
  return <div className="login-shell">
    <button className="locale-switch" onClick={() => onLocale(locale === 'zh-CN' ? 'en' : 'zh-CN')}><Languages size={16} />{locale === 'zh-CN' ? 'English' : '中文'}</button>
    <form className="login-card" onSubmit={submit}>
      <span className="login-logo"><Server /></span>
      <h1>{c.login}</h1>
      <p>{say(locale, '安全的管理控制台', 'Secure management console')}</p>
      {error && <div className="form-error" role="alert">{error}</div>}
      <label>{c.username}<input autoFocus required autoComplete="username" value={username} onChange={(event) => setUsername(event.target.value)} /></label>
      <label>{c.password}<input required type="password" autoComplete="current-password" value={password} onChange={(event) => setPassword(event.target.value)} /></label>
      <button className="primary" disabled={busy}>{busy ? c.loading : c.signIn}</button>
    </form>
  </div>
}

function Inbounds({ locale, node, role, fail }: { locale: Locale; node: string; role: Admin['role']; fail: (message: string) => void }) {
  const c = t(locale)
  const [items, setItems] = useState<import('./types').Inbound[]>([])
  const [query, setQuery] = useState('')
  const [busy, setBusy] = useState(true)
  const [error, setError] = useState('')
  const [editing, setEditing] = useState<import('./types').Inbound | null | undefined>(undefined)
  const canWrite = role !== 'VIEWER'

  const load = useCallback(() => {
    setBusy(true)
    setError('')
    api.inbounds(node).then((result) => setItems(result.inbounds))
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setBusy(false))
  }, [node, fail, locale])
  useEffect(load, [load])

  const rows = items.filter((item) => `${item.tag} ${item.protocol} ${item.listen_address}:${item.listen_port} ${item.tls.server_name ?? ''}`.toLowerCase().includes(query.toLowerCase()))
  async function remove(item: import('./types').Inbound) {
    if (!window.confirm(say(locale, `删除入站 ${item.tag}？`, `Delete inbound ${item.tag}?`))) return
    try { await api.deleteInbound(item.id, item.revision); load() } catch (cause) { fail(errorText(locale, cause)) }
  }

  return <>
    <Header eyebrow={`${c.node} / ${c.inbounds}`} title={c.inbounds} subtitle={say(locale, '管理 Xray 入站、监听端口与受控 TLS 引用。', 'Manage Xray listeners and controlled TLS references.')}
      action={canWrite ? <button className="primary" onClick={() => setEditing(null)}><PlusIcon />{c.add}</button> : undefined} />
    {!canWrite && <div className="read-only-note">{c.readOnly}</div>}
    <section className="panel">
      <div className="toolbar"><label><SearchIcon /><input value={query} onChange={(event) => setQuery(event.target.value)} placeholder={say(locale, '搜索入站、协议或地址', 'Search tag, protocol or address')} /></label>
        <button className="table-button" onClick={load} disabled={busy}><RefreshCw size={15} className={busy ? 'spin' : ''} />{c.refresh}</button></div>
      {error && <ErrorBlock message={error} retry={load} locale={locale} />}
      <div className="table-wrap"><table>
        <thead><tr><th>{say(locale, '名称', 'Name')}</th><th>{say(locale, '协议', 'Protocol')}</th><th>{say(locale, '监听地址', 'Address')}</th><th>TLS</th><th>{say(locale, '状态', 'Status')}</th><th /></tr></thead>
        <tbody>
          {busy ? <LoadingRow colSpan={6} locale={locale} /> : rows.map((item) => <tr key={item.id}>
            <td><strong>{item.tag}</strong><small className="mono">{item.id}</small></td>
            <td><span className="protocol">{item.protocol}</span></td>
            <td className="mono">{item.listen_address}:{item.listen_port}</td>
            <td><span>{item.tls.server_name || '—'}</span><small>{item.tls.certificate_ref || ''}{item.advertised_port ? ` · :${item.advertised_port}` : ''}</small></td>
            <td><span className={`state ${item.enabled ? 'ok' : 'off'}`}><i />{item.enabled ? say(locale, '已启用', 'Enabled') : say(locale, '已禁用', 'Disabled')}</span></td>
            <td className="row-actions">{canWrite && <><button onClick={() => setEditing(item)}>{c.edit}</button><button className="danger" onClick={() => { void remove(item) }} title={c.remove}><Trash2Icon /></button></>}</td>
          </tr>)}
        </tbody>
      </table>{!busy && !rows.length && <div className="empty">{items.length ? say(locale, '没有匹配的入站。', 'No inbound matches this search.') : say(locale, '尚未创建入站。', 'No inbounds yet.')}</div>}</div>
    </section>
    {editing !== undefined && <InboundForm locale={locale} node={node} value={editing} close={() => setEditing(undefined)} saved={() => { setEditing(undefined); load() }} fail={fail} />}
  </>
}

function InboundForm({ locale, node, value, close, saved, fail }: { locale: Locale; node: string; value: import('./types').Inbound | null; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const c = t(locale)
  const [form, setForm] = useState({
    tag: value?.tag ?? '', protocol: value?.protocol ?? 'TROJAN', listen_address: value?.listen_address ?? '0.0.0.0',
    listen_port: value?.listen_port ?? 443, advertised_port: value?.advertised_port ? String(value.advertised_port) : '', enabled: value?.enabled ?? true,
    server_name: value?.tls.server_name ?? '', certificate_ref: value?.tls.certificate_ref ?? '', key_ref: value?.tls.key_ref ?? '',
  })
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const set = (key: string, next: unknown) => setForm((current) => ({ ...current, [key]: next }))
  async function submit(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError('')
    const tls = { server_name: form.server_name.trim(), certificate_ref: form.certificate_ref.trim(), key_ref: form.key_ref.trim(), alpn: ['h2', 'http/1.1'] }
    try {
      if (value) {
        // protocol is immutable; sending it would be rejected as an unknown field.
        await api.updateInbound(value.id, {
          expected_revision: value.revision, tag: form.tag.trim(), listen_address: form.listen_address.trim(),
          listen_port: Number(form.listen_port), enabled: form.enabled,
          ...(form.advertised_port ? { advertised_port: Number(form.advertised_port) } : {}), tls,
        })
      } else {
        await api.createInbound({
          ...(node ? { node_id: node } : {}), tag: form.tag.trim(), protocol: form.protocol,
          listen_address: form.listen_address.trim(), listen_port: Number(form.listen_port), enabled: form.enabled,
          ...(form.advertised_port ? { advertised_port: Number(form.advertised_port) } : {}), tls,
        })
      }
      saved()
    } catch (cause) {
      const text = errorText(locale, cause); setError(text); fail(text)
    } finally {
      setBusy(false)
    }
  }
  return <div className="modal-backdrop"><form className="modal" onSubmit={submit}>
    <header><h2>{value ? c.edit : c.add} · {c.inbounds}</h2><button type="button" onClick={close}>×</button></header>
    <div className="form-grid">
      <Field label="Tag" value={form.tag} set={(next) => set('tag', next)} />
      <label>{say(locale, '协议', 'Protocol')}<select value={form.protocol} disabled={!!value} onChange={(event) => set('protocol', event.target.value)}><option>TROJAN</option><option>VLESS</option></select></label>
      <Field label={say(locale, '监听地址', 'Listen address')} value={form.listen_address} set={(next) => set('listen_address', next)} />
      <label>{say(locale, '端口', 'Port')}<input required type="number" min="1" max="65535" value={form.listen_port} onChange={(event) => set('listen_port', event.target.value)} /></label>
      <label>{say(locale, '公网端口（订阅用，可选）', 'Advertised port (subscriptions, optional)')}<input type="number" min="1" max="65535" value={form.advertised_port} onChange={(event) => set('advertised_port', event.target.value)} /></label>
      <Field label="Server name (SNI)" value={form.server_name} set={(next) => set('server_name', next)} />
      <Field label={say(locale, '证书引用（tls_dir 内文件名）', 'Certificate ref (file in tls_dir)')} value={form.certificate_ref} set={(next) => set('certificate_ref', next)} />
      <Field label={say(locale, '私钥引用（tls_dir 内文件名）', 'Key ref (file in tls_dir)')} value={form.key_ref} set={(next) => set('key_ref', next)} />
      <label className="check"><input type="checkbox" checked={form.enabled} onChange={(event) => set('enabled', event.target.checked)} />{say(locale, '启用', 'Enabled')}</label>
    </div>
    {error && <div className="form-error modal-error" role="alert">{error}</div>}
    <footer><button type="button" onClick={close}>{c.cancel}</button><button className="primary" disabled={busy}>{busy ? c.loading : c.save}</button></footer>
  </form></div>
}

function ConfigWithRevisions({ locale, node, role, agentManaged, fail }: { locale: Locale; node: string; role: Admin['role']; agentManaged: boolean; fail: (message: string) => void }) {
  return <><Config locale={locale} node={node} role={role} agentManaged={agentManaged} fail={fail} /><RevisionPanel locale={locale} node={node} role={role} agentManaged={agentManaged} fail={fail} /></>
}

function Config({ locale, node, role, agentManaged, fail }: { locale: Locale; node: string; role: Admin['role']; agentManaged: boolean; fail: (message: string) => void }) {
  const c = t(locale)
  const canWrite = role !== 'VIEWER' && !agentManaged
  const [content, setContent] = useState('')
  const [draft, setDraft] = useState<import('./types').Draft | null>(null)
  const [message, setMessage] = useState('')
  const [errors, setErrors] = useState<string[]>([])
  const [busy, setBusy] = useState<'' | 'load' | 'save' | 'validate'>('')
  const canRead = canWrite && !!node

  useEffect(() => {
    if (!canRead) return
    let cancelled = false
    setBusy('load'); setMessage(''); setErrors([])
    api.draft(node).then((next) => {
      if (cancelled) return
      setDraft(next)
      setContent(JSON.stringify(next.content, null, 2))
    }).catch((cause) => {
      if (cancelled) return
      if (cause instanceof APIError && cause.status === 404) {
        setDraft(null); setContent(''); setMessage(say(locale, '该节点尚无草稿。保存一个完整的 Xray JSON 对象即可创建。', 'No draft exists for this node yet. Save a complete Xray JSON object to create one.'))
        return
      }
      fail(errorText(locale, cause))
    }).finally(() => { if (!cancelled) setBusy('') })
    return () => { cancelled = true }
  }, [canRead, node, fail, locale])

  async function save() {
    let parsed: unknown
    try { parsed = JSON.parse(content) } catch (cause) {
      setErrors([say(locale, `JSON 解析失败：${(cause as Error).message}`, `JSON parse failed: ${(cause as Error).message}`)])
      return
    }
    setBusy('save'); setMessage(''); setErrors([])
    try {
      const saved = await api.saveDraft(node, parsed)
      setDraft((current) => ({ ...(current ?? {}), node_id: node, content: parsed, content_sha256: saved.content_sha256, updated_at_ms: saved.updated_at_ms }))
      setMessage(say(locale, '草稿已加密保存。原始草稿不等于已发布配置。', 'Draft encrypted and saved. A draft is not a published configuration.'))
    } catch (cause) {
      fail(errorText(locale, cause))
    } finally { setBusy('') }
  }

  async function validate() {
    setBusy('validate'); setMessage(''); setErrors([])
    try {
      const report = await api.validateDraft(node)
      setMessage(report.valid
        ? say(locale, `校验通过（${report.validator}，含 pinned Xray 检查）。`, `Validation passed (${report.validator}, pinned Xray checked).`)
        : say(locale, `校验未通过（${report.validator}）。`, `Validation failed (${report.validator}).`))
      setErrors(report.errors ?? [])
    } catch (cause) {
      fail(errorText(locale, cause))
    } finally { setBusy('') }
  }

  return <>
    <Header eyebrow={`${c.node} / ${c.config}`} title={say(locale, '原始 Xray JSON 草稿', 'Raw Xray JSON draft')}
      subtitle={say(locale, '草稿加密保存并通过语义与 pinned Xray 校验；正式发布仍通过受控 desired-state 流程。', 'Drafts are encrypted and checked semantically and with the pinned Xray binary; publishing still uses the controlled desired-state path.')} />
    {agentManaged && <div className="read-only-note">{say(locale, 'Agent 节点的原始配置由 Control 以节点无关模板生成；TLS 私钥只存在于 Agent。请通过入站/用户期望状态与远程发布管理，不使用 Control 本地文件草稿。', 'For Agent nodes, Control renders node-independent templates and TLS private keys stay on the Agent. Manage desired state and use remote publishing instead of a local file draft.')}</div>}
    {!agentManaged && !canWrite && <div className="read-only-note">{say(locale, '原始配置草稿仅 OWNER / ADMIN 可读；你仍可查看下方不可变 Revision 与发布记录。', 'Raw drafts are readable by OWNER / ADMIN only; immutable revisions and deployment history remain visible below.')}</div>}
    {canWrite && <>
      {!node && <div className="inline-warning">{say(locale, '正在等待节点标识…', 'Waiting for the node identifier…')}</div>}
      {node && <section className="editor-panel">
        <div className="editor-toolbar">
          <div><Code2 size={17} /><span>{node}.draft.json</span>{draft && <small>SHA {draft.content_sha256.slice(0, 12)}</small>}</div>
          <div>
            <button onClick={() => { void validate() }} disabled={!!busy}>{busy === 'validate' ? <RefreshCw className="spin" size={16} /> : <CheckCircle2 size={16} />}{say(locale, '校验', 'Validate')}</button>
            <button className="primary" onClick={() => { void save() }} disabled={!!busy}>{busy === 'save' ? c.loading : c.save}</button>
          </div>
        </div>
        <textarea className="json-editor" spellCheck={false} value={content} onChange={(event) => setContent(event.target.value)} disabled={busy === 'load'} placeholder={busy === 'load' ? c.loading : '{}'} />
        {message && <div className="save-note">{message}</div>}
        {errors.length > 0 && <ul className="validation-errors">{errors.map((item, index) => <li key={index}>{item}</li>)}</ul>}
      </section>}
    </>}
  </>
}

function Health({ locale, status, node, role, agentManaged, refresh, fail }: { locale: Locale; status: import('./types').SystemStatus | null; node: string; role: Admin['role']; agentManaged: boolean; refresh: () => void; fail: (message: string) => void }) {
  const c = t(locale)
  const [busy, setBusy] = useState('')
  const [nodeSettings, setNodeSettings] = useState(false)
  const canWrite = role !== 'VIEWER'
  async function act(name: 'restart' | 'reconcile') {
    const targetNode = node || status?.node_id
    if (!targetNode) return
    if (name === 'restart' && !window.confirm(say(locale, '重启 Xray 会影响该节点全部连接，确定继续？', 'Restarting Xray affects every connection on this node. Continue?'))) return
    if (name === 'reconcile' && !window.confirm(say(locale, '执行全量用户对账？', 'Run a full user reconciliation?'))) return
    setBusy(name)
    try {
      if (agentManaged) {
        if (name === 'restart') await api.remoteRestart(targetNode)
        else await api.remoteReconcile(targetNode)
      } else {
        if (name === 'restart') await api.restart(targetNode)
        else await api.reconcile(targetNode)
      }
      refresh()
    } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  const healthy = !!status?.readiness.ready && !!status.core.running
  return <>
    <Header eyebrow={`${c.node} / ${c.health}`} title={c.health} subtitle={say(locale, '区分管理 API 存活与核心健康；任何一层无法观测时保持非健康。', 'API liveness and core health are separate; unknown layers are never reported healthy.')}
      action={<div className="head-actions">{canWrite && <button className="table-button" onClick={() => setNodeSettings(true)}><Server size={15} />{say(locale, '节点公网设置', 'Node public settings')}</button>}<button className="table-button" onClick={refresh}><RefreshCw size={15} />{c.refresh}</button></div>} />
    {!status ? <section className="panel panel-loading"><RefreshCw className="spin" size={18} />{c.loading}</section> : <>
      <section className={`notice ${healthy ? '' : 'warning'}`}>
        <div>{healthy ? <CheckCircle2 /> : <AlertTriangle />}<div>
          <strong>{healthy ? say(locale, '就绪且核心运行中', 'Ready and core running') : say(locale, '就绪或核心健康未确认', 'Readiness or core health is not confirmed')}</strong>
          <p>{status.readiness.reason || say(locale, `Desired ${status.desired_generation} · Observed ${status.observed_generation}`, `Desired ${status.desired_generation} · Observed ${status.observed_generation}`)}</p>
        </div></div>
      </section>
      <div className="stat-grid">
        <Card title={say(locale, '管理 API', 'Management API')} ok detail={say(locale, '本页面已通过会话鉴权读取系统状态。', 'This page read system status with an authenticated session.')} />
        <Card title="Xray" ok={!!status.core.running} detail={`PID ${status.core.pid ?? '—'} · ${status.core.version ?? 'unknown'}${status.core.version_verified === false ? say(locale, ' · 版本未验证', ' · version unverified') : ''}`} />
        <Card title={say(locale, 'SQLite', 'SQLite')} ok={!!status.database.available} detail={`Schema v${status.database.schema_version ?? '—'}`} />
      </div>
      <div className="stat-grid two">
        <Card title={say(locale, '流量采集器', 'Traffic collector')} ok={!!status.traffic.collector_healthy} detail={say(locale, `${status.traffic.open_gaps ?? 0} 个未关闭缺口 · ${status.traffic.collector_running ? '运行中' : '未运行'}`, `${status.traffic.open_gaps ?? 0} open gaps · ${status.traffic.collector_running ? 'running' : 'stopped'}`)} />
        <Card title={say(locale, 'Generation', 'Generation')} ok={status.desired_generation === status.observed_generation} detail={say(locale, `期望 ${status.desired_generation} / 观察 ${status.observed_generation}`, `Desired ${status.desired_generation} / observed ${status.observed_generation}`)} />
      </div>
      <section className="panel recovery">
        <h2>{say(locale, '受控恢复操作', 'Controlled recovery actions')}</h2>
        <p>{say(locale, '所有操作均受会话、CSRF、RBAC、节点租约、幂等与审计保护。结果只在观察成功后报告完成。', 'Every action is protected by session, CSRF, RBAC, node leases, idempotency and audit. Completion is reported only after observation.')}</p>
        {canWrite ? <div>
          <button onClick={() => { void act('reconcile') }} disabled={!!busy}><RefreshCw className={busy === 'reconcile' ? 'spin' : ''} />{say(locale, '重新对账', 'Reconcile now')}</button>
          <button className="danger-button" onClick={() => { void act('restart') }} disabled={!!busy}>{(busy === 'restart' ? <RefreshCw className="spin" /> : <RotateIcon />)}{say(locale, '重启 Xray', 'Restart Xray')}</button>
        </div> : <div className="read-only-note inline">{c.readOnly}</div>}
      </section>
      <section className="panel worker-list">
        <h2>{say(locale, '后台 worker', 'Background workers')}</h2>
        {status.workers.length === 0 && <div className="empty">{say(locale, '暂无 worker 状态。', 'No worker state is available.')}</div>}
        {status.workers.map((worker) => <div key={worker.name}><Dot ok={worker.healthy} /><strong>{worker.name}</strong><span>{worker.running ? say(locale, '运行中', 'Running') : say(locale, '已停止', 'Stopped')}</span><small>{worker.last_error || say(locale, `${worker.restarts} 次重启`, `${worker.restarts} restarts`)}</small></div>)}
      </section>
    </>}
    {nodeSettings && status?.node_id && <NodeSettingsModal locale={locale} nodeID={status.node_id} close={() => setNodeSettings(false)} fail={fail} />}
  </>
}


function NodeSettingsModal({ locale, nodeID, close, fail }: { locale: Locale; nodeID: string; close: () => void; fail: (message: string) => void }) {
  const [nodes, setNodes] = useState<import('./types').Node[]>([])
  const [host, setHost] = useState('')
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    api.nodes().then((result) => {
      setNodes(result.nodes)
      setHost(result.nodes.find((item) => item.id === nodeID)?.advertised_host ?? '')
    }).catch((cause) => setError(errorText(locale, cause))).finally(() => setLoading(false))
  }, [nodeID, locale])
  async function save(event: FormEvent) {
    event.preventDefault(); setBusy(true); setError('')
    try { await api.updateNode(nodeID, host.trim()); close() } catch (cause) { setError(errorText(locale, cause)) } finally { setBusy(false) }
  }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={save}>
    <header><h2>{say(locale, '节点公网设置', 'Node public settings')}</h2><button type="button" onClick={close}>×</button></header>
    <div className="form-stack">
      {loading ? <div className="inline-loading"><RefreshCw className="spin" size={15} />{say(locale, '加载中…', 'Loading…')}</div> : <>
        <label>{say(locale, '公网主机名或 IP', 'Public host name or IP')}<input value={host} placeholder="edge.example.com" onChange={(event) => setHost(event.target.value)} /></label>
        <p className="form-help">{say(locale, '订阅与公网诊断只使用该显式值，绝不使用监听地址推断公网地址。留空表示尚未发布，订阅将省略相关入站并给出警告。', 'Subscriptions and public diagnostics use only this explicit value, never a bind address. Empty means unpublished; affected inbounds are omitted with a warning.')}</p>
      </>}
      {error && <div className="form-error" role="alert">{error}</div>}
    </div>
    <footer><button type="button" onClick={close}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy || loading}>{busy ? say(locale, '保存中…', 'Saving…') : say(locale, '保存', 'Save')}</button></footer>
  </form></div>
}

function Audit({ locale, fail }: { locale: Locale; fail: (message: string) => void }) {
  const c = t(locale)
  const [items, setItems] = useState<import('./types').AuditEntry[]>([])
  const [total, setTotal] = useState(0)
  const [action, setAction] = useState('')
  const [outcome, setOutcome] = useState('')
  const [busy, setBusy] = useState(true)
  const [error, setError] = useState('')
  const load = useCallback(() => {
    setBusy(true); setError('')
    api.audits({ limit: 100, action: action.trim() || undefined, outcome: outcome || undefined })
      .then((result) => { setItems(result.logs); setTotal(result.total) })
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setBusy(false))
  }, [action, outcome, fail, locale])
  useEffect(load, [load])
  return <>
    <Header eyebrow={`${c.node} / ${c.audit}`} title={c.audit} subtitle={say(locale, '管理员与系统操作的只读记录；响应经过脱敏。', 'Read-only administrative and system activity with redacted details.')} />
    <section className="panel">
      <div className="toolbar audit-toolbar">
        <input className="filter-input" placeholder={say(locale, '按 action 过滤，例如 user.create', 'Filter by action, e.g. user.create')} value={action} onChange={(event) => setAction(event.target.value)} />
        <select value={outcome} onChange={(event) => setOutcome(event.target.value)}><option value="">{say(locale, '全部结果', 'All outcomes')}</option><option value="SUCCESS">SUCCESS</option><option value="FAILURE">FAILURE</option></select>
        <button className="table-button" onClick={load} disabled={busy}>{busy ? <RefreshCw className="spin" size={15} /> : <RefreshCw size={15} />}{say(locale, '应用', 'Apply')}</button>
        <span className="result-count">{say(locale, `共 ${total} 条，显示最近 ${items.length} 条`, `${total} total, showing the latest ${items.length}`)}</span>
      </div>
      {error && <ErrorBlock message={error} retry={load} locale={locale} />}
      <div className="table-wrap"><table>
        <thead><tr><th>{say(locale, '时间', 'Time')}</th><th>Action</th><th>{say(locale, '操作者', 'Actor')}</th><th>{say(locale, '资源', 'Resource')}</th><th>{say(locale, '结果', 'Outcome')}</th></tr></thead>
        <tbody>{busy ? <LoadingRow colSpan={5} locale={locale} /> : items.map((entry) => <tr key={entry.id}>
          <td>{new Date(entry.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en')}</td>
          <td className="mono">{entry.action}</td>
          <td>{entry.actor_id || entry.actor_type}</td>
          <td><span>{entry.resource_type}</span><small className="mono">{entry.resource_id || '—'}</small></td>
          <td><span className={`state ${entry.outcome === 'SUCCESS' ? 'ok' : 'off'}`}><i />{entry.outcome}</span></td>
        </tr>)}</tbody>
      </table>{!busy && !items.length && <div className="empty">{say(locale, '没有符合条件的审计记录。', 'No audit record matches these filters.')}</div>}</div>
    </section>
  </>
}

function Header({ eyebrow, title, subtitle, action }: { eyebrow: string; title: string; subtitle: string; action?: React.ReactNode }) {
  return <div className="page-head"><div><div className="eyebrow">{eyebrow}</div><h1>{title}</h1><p>{subtitle}</p></div>{action}</div>
}
function Field({ label, value, set }: { label: string; value: string; set: (value: string) => void }) {
  return <label>{label}<input required value={value} onChange={(event) => set(event.target.value)} /></label>
}
function Dot({ ok }: { ok: boolean }) { return <span className={`status-dot ${ok ? '' : 'bad'}`} /> }
function Card({ title, ok, detail }: { title: string; ok: boolean; detail: string }) {
  return <section className="status-card"><Dot ok={ok} /><div><strong>{title}</strong><p>{detail}</p></div><span className={ok ? 'healthy-label' : 'danger-label'}>{ok ? 'OK' : 'Issue'}</span></section>
}
function LoadingRow({ colSpan, locale }: { colSpan: number; locale: Locale }) {
  return <tr><td colSpan={colSpan}><span className="inline-loading"><RefreshCw className="spin" size={15} />{t(locale).loading}</span></td></tr>
}
function ErrorBlock({ message, retry, locale }: { message: string; retry: () => void; locale: Locale }) {
  return <div className="error-block" role="alert"><AlertTriangle size={16} /><span>{message}</span><button onClick={retry}>{t(locale).retry}</button></div>
}
function Toast({ message, close }: { message: string; close: () => void }) {
  return <div className="toast" role="alert"><AlertTriangle size={17} /><span>{message}</span><button onClick={close} aria-label="close">×</button></div>
}
function PlusIcon() { return <span className="icon-inline">+</span> }
function SearchIcon() { return <span className="icon-inline">⌕</span> }
function Trash2Icon() { return <span className="icon-inline">×</span> }
function RotateIcon() { return <RefreshCw size={15} /> }
