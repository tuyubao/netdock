import { FormEvent, useCallback, useEffect, useRef, useState } from 'react'
import { Activity, AlertTriangle, Bell, CheckCircle2, Code2, Download, FileClock, HeartPulse, Languages, LogOut, Megaphone, Network, RefreshCw, Server, Settings2, Users, WifiOff } from 'lucide-react'
import { api, APIError, setUnauthorizedHandler } from './api'
import { errorText, say, t } from './i18n'
import { DataTable, type TableAction, type TableColumn } from './DataTable'
import type { Admin, Locale, Page } from './types'
import { EventsPage, NodesPage, OverviewPage, UsersPage } from './PhasePages'
import { SubscriptionConfigPage } from './SubscriptionConfigPage'
import { AnnouncementAdminPage, ClientDownloadAdminPage, ForcedPassword, PortalPage } from './PortalPages'

type BootState = 'checking' | 'ready' | 'offline'
type AppNotice = { id: number; message: string }
let noticeSequence = 0

async function waitForConfigApply(node: string, operationID: string): Promise<import('./types').ConfigApplyOperation> {
  for (;;) {
    const operation = await api.configApply(node, operationID)
    if (operation.state === 'SUCCEEDED') return operation
    if (operation.state === 'FAILED') throw new Error(operation.error_message || operation.error_code || 'Configuration apply failed')
    await new Promise((resolve) => window.setTimeout(resolve, 500))
  }
}

export function App() {
  const [locale, setLocale] = useState<Locale>('zh-CN')
  const [admin, setAdmin] = useState<Admin | null>(null)
  const [boot, setBoot] = useState<BootState>('checking')
  const [bootError, setBootError] = useState('')
  const [bootKey, setBootKey] = useState(0)
  const [page, setPage] = useState<Page>('overview')
  const [status, setStatus] = useState<import('./types').SystemStatus | null>(null)
  const [statusError, setStatusError] = useState('')
  const [nodesError, setNodesError] = useState('')
  const [nodes, setNodes] = useState<import('./types').Node[]>([])
  const [nodesLoaded, setNodesLoaded] = useState(false)
  const [controlMode, setControlMode] = useState(false)
  const [managementNode, setManagementNode] = useState('')
  const [notifications, setNotifications] = useState<AppNotice[]>([])
  const [topMenu, setTopMenu] = useState<'notifications' | 'account' | null>(null)
  const topActionsRef = useRef<HTMLDivElement>(null)
  const notificationTriggerRef = useRef<HTMLButtonElement>(null)
  const accountTriggerRef = useRef<HTMLButtonElement>(null)
  const popoverRef = useRef<HTMLDivElement>(null)
  const c = t(locale)

  const notify = useCallback((message: string) => {
    setNotifications((current) => [{ id: ++noticeSequence, message }, ...current].slice(0, 5))
  }, [])

  useEffect(() => setUnauthorizedHandler(() => {
    setAdmin(null)
    setStatus(null)
    setStatusError('')
    setNodesError('')
    setNodesLoaded(false)
    setNotifications([])
    setTopMenu(null)
    setPage('overview')
  }), [])

  useEffect(() => {
    if (!topMenu) return
    const trigger = topMenu === 'notifications' ? notificationTriggerRef.current : accountTriggerRef.current
    const focusTimer = window.setTimeout(() => popoverRef.current?.querySelector<HTMLElement>('button')?.focus(), 0)
    const close = () => {
      setTopMenu(null)
      window.setTimeout(() => trigger?.focus(), 0)
    }
    const outside = (event: MouseEvent) => {
      if (!topActionsRef.current?.contains(event.target as Node)) close()
    }
    const escape = (event: KeyboardEvent) => { if (event.key === 'Escape') close() }
    document.addEventListener('mousedown', outside)
    document.addEventListener('keydown', escape)
    return () => {
      window.clearTimeout(focusTimer)
      document.removeEventListener('mousedown', outside)
      document.removeEventListener('keydown', escape)
    }
  }, [topMenu])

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
      setControlMode(result.control_mode)
      setNodes(result.nodes)
      setNodesError('')
      setNodesLoaded(true)
      setManagementNode((current) => current && result.nodes.some((node) => node.id === current) ? current : (result.nodes[0]?.id ?? ''))
    } catch (error) {
      if (!(error instanceof APIError && error.status === 401)) {
        setNodesError(errorText(locale, error))
        setNodesLoaded(true)
      }
    }
  }, [locale])

  useEffect(() => {
    if (!admin || admin.role === 'USER') return
    let cancelled = false
    const load = () => { if (!cancelled) { void refreshStatus(); void refreshNodes() } }
    load()
    const timer = window.setInterval(load, 15000)
    return () => { cancelled = true; window.clearInterval(timer) }
  }, [admin, refreshStatus, refreshNodes])

  useEffect(() => {
    if (admin?.role === 'USER' && page !== 'portal') setPage('portal')
  }, [admin, page])

  const prefetchNode = nodes[0]?.id ?? ''
  useEffect(() => {
    if (admin && admin.role !== 'USER' && prefetchNode) void api.prefetchConsolePages(prefetchNode, admin.role === 'OWNER')
  }, [admin, prefetchNode])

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
    return <Login locale={locale} onLocale={setLocale} onLogin={(next) => { setNotifications([]); setNodesLoaded(false); setAdmin(next); setPage('overview') }} />
  }

  const localHealthy = !!status?.readiness.ready && !!status.core.running
  const node = nodes[0]?.id ?? ''
  const nodeInfo = nodes.find((item) => item.id === node)
  const healthy = node ? ((controlMode || nodeInfo?.agent_managed) ? nodeInfo?.agent_status === 'ONLINE' : localHealthy) : nodes.every((item) => item.agent_managed ? item.agent_status === 'ONLINE' : item.status === 'ACTIVE')
  const healthKnown = node ? ((controlMode || nodeInfo?.agent_managed) ? !!nodeInfo : !!status) : nodes.length > 0

  const healthIssue = healthKnown && !healthy
  const notificationCount = notifications.length + Number(!!statusError) + Number(!!nodesError) + Number(healthIssue)
  const nav: [Page, string, typeof Server][] = admin.role === 'USER' ? [
    ['portal', say(locale, '个人中心', 'My subscription'), Users],
  ] : [
    ['overview', c.overview, Activity],
    ['portal', say(locale, '我的订阅', 'My subscription'), Users],
    ['nodes', c.nodes, Network],
    ['inbounds', c.inbounds, Server],
    ['users', c.users, Users],
    ['subscription-config', c.subscriptionConfig, Settings2],
    ['config', c.config, Code2],
    ['health', c.health, HeartPulse],
    ['events', c.events, Bell],
    ['audit', c.audit, FileClock],
    ['announcements', say(locale, '公告管理', 'Announcements'), Megaphone],
    ['clients', say(locale, '客户端下载', 'Client downloads'), Download],
  ]

  async function signOut() {
    try { await api.logout() } catch { /* local state is cleared regardless */ }
    setAdmin(null)
    setStatus(null)
    setNodes([])
    setNodesLoaded(false)
    setNotifications([])
    setTopMenu(null)
    setPage('overview')
  }

  return <div className="app-shell">
    <header className="topbar">
      <div className="brand"><span className="brand-mark"><Server size={18} /></span><strong>NetDock</strong></div>
      <div className="top-actions" ref={topActionsRef}>
        <div className="top-menu">
          <button ref={notificationTriggerRef} className="top-icon-button" aria-label={say(locale, '站内通知', 'Notifications')} aria-haspopup="dialog" aria-expanded={topMenu === 'notifications'} onClick={() => setTopMenu(topMenu === 'notifications' ? null : 'notifications')}>
            <Bell size={18} />{notificationCount > 0 && <span className="notification-count">{notificationCount}</span>}
          </button>
          {topMenu === 'notifications' && <div ref={popoverRef} className="top-popover notification-popover" role="dialog" aria-label={say(locale, '站内通知', 'Notifications')}>
            <div className="popover-heading"><strong>{say(locale, '站内通知', 'Notifications')}</strong>{notificationCount > 0 && <span>{notificationCount}</span>}</div>
            <div className="notification-list">
              {notifications.map((notice) => <div className="notification-item is-error" key={notice.id}><AlertTriangle size={17} /><div><strong>{say(locale, '操作失败', 'Operation failed')}</strong><p>{notice.message}</p></div><button aria-label={say(locale, '关闭通知', 'Dismiss notification')} onClick={() => setNotifications((current) => current.filter((item) => item.id !== notice.id))}>×</button></div>)}
              {statusError && <button className="notification-item is-warning" onClick={() => { setTopMenu(null); void refreshStatus() }}><AlertTriangle size={17} /><div><strong>{say(locale, '状态读取失败', 'Status unavailable')}</strong><p>{statusError}</p></div></button>}
              {nodesError && <button className="notification-item is-warning" onClick={() => { setTopMenu(null); void refreshNodes() }}><AlertTriangle size={17} /><div><strong>{say(locale, '节点列表读取失败', 'Node list unavailable')}</strong><p>{nodesError}</p></div></button>}
              {healthIssue && <button className="notification-item is-warning" onClick={() => { setPage('health'); setTopMenu(null) }}><HeartPulse size={17} /><div><strong>{say(locale, '服务健康异常', 'Service health issue')}</strong><p>{say(locale, '节点或核心当前需要处理。', 'The node or core currently needs attention.')}</p></div></button>}
              {notificationCount === 0 && <div className="notification-empty"><CheckCircle2 size={20} /><span>{say(locale, '暂无新通知', 'No new notifications')}</span></div>}
            </div>
            <button className="popover-footer" onClick={() => { setPage('events'); setTopMenu(null) }}>{say(locale, '查看全部事件', 'View all events')}</button>
          </div>}
        </div>
        <div className="top-menu">
          <button ref={accountTriggerRef} className="avatar-button" aria-label={say(locale, '账户菜单', 'Account menu')} aria-haspopup="dialog" aria-expanded={topMenu === 'account'} onClick={() => setTopMenu(topMenu === 'account' ? null : 'account')}><span className="avatar">{admin.username[0]?.toUpperCase()}</span></button>
          {topMenu === 'account' && <div ref={popoverRef} className="top-popover account-popover" role="dialog" aria-label={say(locale, '账户菜单', 'Account menu')}>
            <div className="account-summary"><span className="avatar avatar-large">{admin.username[0]?.toUpperCase()}</span><div><strong>{admin.username}</strong><span className={`role-chip role-${admin.role.toLowerCase()}`}>{admin.role}</span></div></div>
            <div className="popover-separator" />
            <button aria-label={say(locale, '切换语言', 'Switch language')} onClick={() => { setLocale(locale === 'zh-CN' ? 'en' : 'zh-CN'); setTopMenu(null) }}><Languages size={17} /><span>{say(locale, '切换语言', 'Switch language')}</span></button>
            <div className="popover-separator" />
            <button className="signout-button" aria-label={c.logout} onClick={() => { setTopMenu(null); void signOut() }}><LogOut size={17} /><span>{c.logout}</span></button>
          </div>}
        </div>
      </div>
    </header>
    <aside className="sidebar">
      <nav>{nav.map(([id, label, Icon]) => <button key={id} className={page === id ? 'active' : ''} onClick={() => setPage(id)}>
        <Icon size={18} /><span>{label}</span>{id === 'health' && status && !healthy && <span className="alert-count">!</span>}
      </button>)}</nav>
      <div className="sidebar-foot"><HeartPulse size={17} /><span>API</span><Dot ok={!!status} /></div>
    </aside>
    <main>
      {admin.must_change_password ? <ForcedPassword locale={locale} onChanged={() => setAdmin({ ...admin, must_change_password: false })} /> : admin.role === 'USER' ? <PortalPage locale={locale} fail={notify} /> : !nodesLoaded ? <div className="center-screen"><RefreshCw className="spin" size={20} /> {c.loading}</div> : <>
        {page === 'overview' && <OverviewPage locale={locale} fail={notify} />}
        {page === 'portal' && <PortalPage locale={locale} fail={notify} />}
        {page === 'nodes' && <NodesPage locale={locale} role={admin.role} selected={managementNode} initialNodes={nodes} onSelect={setManagementNode} onChanged={() => { void refreshNodes() }} fail={notify} />}
        {page === 'inbounds' && (nodes.length ? <Inbounds locale={locale} nodes={nodes} role={admin.role} fail={notify} /> : <NodeScopeGate locale={locale} openNodes={() => setPage('nodes')} />)}
        {page === 'users' && (node ? <UsersPage locale={locale} node={node} role={admin.role} fail={notify} /> : <NodeScopeGate locale={locale} openNodes={() => setPage('nodes')} />)}
        {page === 'subscription-config' && <SubscriptionConfigPage locale={locale} role={admin.role} fail={notify} />}
        {page === 'config' && (node ? <ConfigWithRevisions locale={locale} node={node} role={admin.role} agentManaged={controlMode || !!nodeInfo?.agent_managed} fail={notify} /> : <NodeScopeGate locale={locale} openNodes={() => setPage('nodes')} />)}
        {page === 'health' && (node ? <Health locale={locale} status={status} node={node} role={admin.role} agentManaged={controlMode || !!nodeInfo?.agent_managed} refresh={() => { void refreshStatus() }} fail={notify} /> : <NodeScopeGate locale={locale} openNodes={() => setPage('nodes')} />)}
        {page === 'events' && <EventsPage locale={locale} node={node} role={admin.role} fail={notify} />}
        {page === 'audit' && <Audit locale={locale} fail={notify} />}
        {page === 'announcements' && <AnnouncementAdminPage locale={locale} fail={notify} />}
        {page === 'clients' && <ClientDownloadAdminPage locale={locale} fail={notify} />}
      </>}
    </main>
  </div>
}

function NodeScopeGate({ locale, openNodes }: { locale: Locale; openNodes: () => void }) {
  return <div className="scope-gate"><Network size={28}/><h1>{say(locale, '暂无节点', 'No nodes')}</h1><div><button className="primary" onClick={openNodes}>{say(locale, '管理节点', 'Manage nodes')}</button></div></div>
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
      {error && <div className="form-error" role="alert">{error}</div>}
      <label>{c.username}<input autoFocus required autoComplete="username" value={username} onChange={(event) => setUsername(event.target.value)} /></label>
      <label>{c.password}<input required type="password" autoComplete="current-password" value={password} onChange={(event) => setPassword(event.target.value)} /></label>
      <button className="primary" disabled={busy}>{busy ? c.loading : c.signIn}</button>
    </form>
  </div>
}

export function Inbounds({ locale, nodes, role, fail }: { locale: Locale; nodes: import('./types').Node[]; role: Admin['role']; fail: (message: string) => void }) {
  const c = t(locale)
  const [items, setItems] = useState<import('./types').Inbound[]>([])
  const [failedNodes, setFailedNodes] = useState(0)
  const [busy, setBusy] = useState(true)
  const [error, setError] = useState('')
  const [editing, setEditing] = useState<import('./types').Inbound | null | undefined>(undefined)
  const requestRef = useRef(0)
  const nodesRef = useRef(nodes)
  nodesRef.current = nodes
  const nodeIDs = nodes.map((node) => node.id).join('\u0000')
  const canWrite = role !== 'USER'

  const load = useCallback(() => {
    const request = ++requestRef.current
    const currentNodes = nodesRef.current
    setBusy(true)
    setError('')
    Promise.allSettled(currentNodes.map(async (node) => ({ node, result: await api.inbounds(node.id) })))
      .then((results) => {
        if (request !== requestRef.current) return
        const next: import('./types').Inbound[] = []
        let failed = 0
        for (const result of results) {
          if (result.status === 'rejected') { failed++; continue }
          next.push(...result.value.result.inbounds.map((item) => ({ ...item, node_id: result.value.node.id })))
        }
        setItems(next)
        setFailedNodes(failed)
        if (failed === currentNodes.length && failed > 0) {
          const text = say(locale, '所有节点的入站数据都不可用。', 'Inbound data is unavailable for every node.')
          setError(text); fail(text)
        }
      })
      .finally(() => { if (request === requestRef.current) setBusy(false) })
  }, [nodeIDs, fail, locale])
  useEffect(() => { load(); return () => { requestRef.current++ } }, [load])

  async function remove(item: import('./types').Inbound) {
    if (!window.confirm(say(locale, `删除入站 ${item.tag}？`, `Delete inbound ${item.tag}?`))) return
    setBusy(true)
    try { const result = await api.deleteInbound(item.node_id, item.id, item.revision); await waitForConfigApply(item.node_id, result.operation.id); load() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy(false) }
  }
  const columns: TableColumn<import('./types').Inbound>[] = [
    { id: 'name', label: say(locale, '名称', 'Name'), width: 260, minWidth: 190, hideable: false, sortValue: (item) => item.tag, render: (item) => <strong>{item.tag}</strong> },
    { id: 'node', label: say(locale, '节点', 'Node'), width: 200, hideable: false, sortValue: (item) => nodes.find((node) => node.id === item.node_id)?.name ?? '', render: (item) => <strong>{nodes.find((node) => node.id === item.node_id)?.name ?? '—'}</strong> },
    { id: 'protocol', label: say(locale, '协议', 'Protocol'), width: 140, sortValue: (item) => item.protocol, render: (item) => <span className="protocol">{item.protocol}</span> },
    { id: 'address', label: say(locale, '监听地址', 'Address'), width: 220, sortValue: (item) => `${item.listen_address}:${item.listen_port}`, render: (item) => <span className="mono">{item.listen_address}:{item.listen_port}</span> },
    { id: 'tls', label: 'TLS', width: 260, sortValue: (item) => item.tls.server_name ?? '', render: (item) => <span>{item.tls.server_name || '—'}</span> },
    { id: 'status', label: say(locale, '状态', 'Status'), width: 140, sortValue: (item) => item.enabled ? 1 : 0, render: (item) => <span className={`state ${item.enabled ? 'ok' : 'off'}`}><i />{item.enabled ? say(locale, '已启用', 'Enabled') : say(locale, '已禁用', 'Disabled')}</span> },
  ]
  const actions: TableAction<import('./types').Inbound>[] = canWrite ? [
    { label: c.edit, onClick: setEditing },
    { label: c.remove, danger: true, onClick: (item) => { void remove(item) } },
  ] : []

  return <>
    <Header eyebrow={`${c.node} / ${c.inbounds}`} title={c.inbounds} subtitle={say(locale, '管理 Xray 入站、监听端口与受控 TLS 引用。', 'Manage Xray listeners and controlled TLS references.')}
      action={canWrite ? <button className="primary" onClick={() => setEditing(null)}><PlusIcon />{c.add}</button> : undefined} />
    {!canWrite && <div className="read-only-note">{c.readOnly}</div>}
    {failedNodes > 0 && failedNodes < nodes.length && <div className="inline-warning">{say(locale, `${failedNodes} 个节点入站数据不可用`, `Inbound data unavailable for ${failedNodes} nodes`)}</div>}
    <section className="panel">
      {error && <ErrorBlock message={error} retry={load} locale={locale} />}
      <DataTable rows={items} rowKey={(item) => `${item.node_id}:${item.id}`} columns={columns} actions={actions} loading={busy} searchValue={(item) => `${item.tag} ${item.id} ${nodes.find((node) => node.id === item.node_id)?.name ?? ''} ${item.protocol} ${item.listen_address}:${item.listen_port} ${item.tls.server_name ?? ''}`} searchPlaceholder={say(locale, '搜索入站、节点、协议或地址', 'Search tag, node, protocol or address')} empty={items.length ? say(locale, '没有匹配的入站。', 'No inbound matches this search.') : say(locale, '尚未创建入站。', 'No inbounds yet.')} labels={{ sort: (label) => say(locale, `按${label}排序`, `Sort by ${label}`), columns: say(locale, '设置显示列', 'Choose columns'), actions: say(locale, '操作', 'Actions'), loading: c.loading }} />
    </section>
    {editing !== undefined && <InboundForm locale={locale} nodes={nodes} value={editing} close={() => setEditing(undefined)} saved={() => { setEditing(undefined); load() }} fail={fail} />}
  </>
}

export function InboundForm({ locale, nodes, value, close, saved, fail }: { locale: Locale; nodes: import('./types').Node[]; value: import('./types').Inbound | null; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const c = t(locale)
  const [node, setNode] = useState(value?.node_id ?? nodes[0]?.id ?? '')
  const [form, setForm] = useState({
    tag: value?.tag ?? '', protocol: value?.protocol ?? 'TROJAN', listen_address: value?.listen_address ?? '0.0.0.0',
    listen_port: value?.listen_port ?? 443, advertised_port: value?.advertised_port ? String(value.advertised_port) : '', enabled: value?.enabled ?? true,
    server_name: value?.tls.server_name ?? '', certificate_ref: value?.tls.certificate_ref ?? '', key_ref: value?.tls.key_ref ?? '',
  })
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    if (!value && !nodes.some((item) => item.id === node)) setNode(nodes[0]?.id ?? '')
  }, [nodes, node, value])
  const set = (key: string, next: unknown) => setForm((current) => ({ ...current, [key]: next }))
  async function submit(event: FormEvent) {
    event.preventDefault()
    if (!node || !nodes.some((item) => item.id === node)) {
      setError(say(locale, '请选择有效节点。', 'Select a valid node.'))
      return
    }
    setBusy(true)
    setError('')
    const tls = { server_name: form.server_name.trim(), certificate_ref: form.certificate_ref.trim(), key_ref: form.key_ref.trim(), alpn: ['h2', 'http/1.1'] }
    try {
      if (value) {
        // protocol is immutable; sending it would be rejected as an unknown field.
        const result = await api.updateInbound(node, value.id, {
          expected_revision: value.revision, tag: form.tag.trim(), listen_address: form.listen_address.trim(),
          listen_port: Number(form.listen_port), enabled: form.enabled,
          ...(form.advertised_port ? { advertised_port: Number(form.advertised_port) } : {}), tls,
        })
        await waitForConfigApply(node, result.operation.id)
      } else {
        const result = await api.createInbound(node, {
          ...(node ? { node_id: node } : {}), tag: form.tag.trim(), protocol: form.protocol,
          listen_address: form.listen_address.trim(), listen_port: Number(form.listen_port), enabled: form.enabled,
          ...(form.advertised_port ? { advertised_port: Number(form.advertised_port) } : {}), tls,
        })
        await waitForConfigApply(node, result.operation.id)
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
      <label>{say(locale, '节点', 'Node')}<select required value={node} disabled={!!value} onChange={(event) => setNode(event.target.value)}>{nodes.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}</select></label>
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
    <footer><button type="button" onClick={close} disabled={busy}>{c.cancel}</button><button className="primary" disabled={busy}>{busy ? say(locale, '正在发布…', 'Applying…') : say(locale, '保存并应用', 'Save & apply')}</button></footer>
  </form></div>
}

function ConfigWithRevisions({ locale, node, role, agentManaged, fail }: { locale: Locale; node: string; role: Admin['role']; agentManaged: boolean; fail: (message: string) => void }) {
  return <Config locale={locale} node={node} role={role} agentManaged={agentManaged} fail={fail} />
}

export function Config({ locale, node, role, agentManaged: _agentManaged, fail }: { locale: Locale; node: string; role: Admin['role']; agentManaged: boolean; fail: (message: string) => void }) {
  const c = t(locale)
  const canWrite = role !== 'USER'
  const [document, setDocument] = useState<import('./types').EffectiveConfig | null>(null)
  const [editable, setEditable] = useState('')
  const [message, setMessage] = useState('')
  const [errors, setErrors] = useState<string[]>([])
  const [busy, setBusy] = useState<'' | 'load' | 'apply'>('')

  const load = useCallback(() => {
    if (!node) return () => undefined
    let cancelled = false
    setBusy('load'); setMessage(''); setErrors([])
    api.effectiveConfig(node).then((next) => {
      if (cancelled) return
      setDocument(next)
      setEditable(JSON.stringify(next.editable_content, null, 2))
    }).catch((cause) => {
      if (cancelled) return
      fail(errorText(locale, cause))
    }).finally(() => { if (!cancelled) setBusy('') })
    return () => { cancelled = true }
  }, [node, fail, locale])
  useEffect(load, [load])

  async function saveAndApply() {
    let parsed: unknown
    try { parsed = JSON.parse(editable) } catch (cause) {
      setErrors([say(locale, `JSON 解析失败：${(cause as Error).message}`, `JSON parse failed: ${(cause as Error).message}`)])
      return
    }
    if (!document) return
    setBusy('apply'); setMessage(say(locale, '正在校验并应用配置，请勿关闭页面…', 'Validating and applying configuration…')); setErrors([])
    try {
      const operation = await api.applyEffectiveConfig(node, parsed, document.desired_sha256, document.applied_sha256)
      await waitForConfigApply(node, operation.id)
      setMessage(say(locale, '配置已应用，Xray 健康检查通过。', 'Configuration applied and Xray health checks passed.'))
      const next = await api.effectiveConfig(node)
      setDocument(next); setEditable(JSON.stringify(next.editable_content, null, 2))
    } catch (cause) {
      const text = errorText(locale, cause); setErrors([text]); setMessage(''); fail(text)
    } finally { setBusy('') }
  }

  return <>
    <Header eyebrow={`${c.node} / ${c.config}`} title={say(locale, '完整 Xray 配置', 'Full Xray configuration')}
      subtitle={say(locale, '入站、用户和 NetDock 管理段由系统生成并只读；其余原始 JSON 可编辑，点击“保存并应用”后立即生效。', 'Inbounds, users, and NetDock-managed sections are generated and read-only. Edit the remaining raw JSON and use Save & apply to activate it.')} />
    {!canWrite && <div className="read-only-note">{c.readOnly}</div>}
    {node && <>
      <section className="editor-panel">
        <div className="editor-toolbar">
          <div><Code2 size={17} /><span>{node}.editable.json</span></div>
          <div>
            <button onClick={load} disabled={!!busy}><RefreshCw className={busy === 'load' ? 'spin' : ''} size={16} />{c.refresh}</button>
            {canWrite && <button className="primary" onClick={() => { void saveAndApply() }} disabled={!!busy || !document}>{busy === 'apply' ? <RefreshCw className="spin" size={16} /> : <CheckCircle2 size={16} />}{busy === 'apply' ? say(locale, '正在应用…', 'Applying…') : say(locale, '保存并应用', 'Save & apply')}</button>}
          </div>
        </div>
        <textarea className="json-editor" aria-label={say(locale, '可编辑配置', 'Editable configuration')} spellCheck={false} value={editable} onChange={(event) => setEditable(event.target.value)} disabled={!canWrite || busy === 'load'} placeholder={busy === 'load' ? c.loading : '{}'} />
        {message && <div className="save-note">{message}</div>}
        {errors.length > 0 && <ul className="validation-errors">{errors.map((item, index) => <li key={index}>{item}</li>)}</ul>}
      </section>
      <section className="editor-panel managed-config">
        <div className="editor-toolbar"><div><Code2 size={17} /><span>{say(locale, '系统生成的完整配置（只读）', 'Generated full configuration (read-only)')}</span></div><span className="managed-paths">{document?.protected.map((item) => item.path).join(' · ')}</span></div>
        <pre className="json-editor readonly" aria-label={say(locale, '完整配置只读预览', 'Read-only full configuration')}>{document ? JSON.stringify(document.content, null, 2) : c.loading}</pre>
      </section>
    </>}
  </>
}

function Health({ locale, status, node, role, agentManaged, refresh, fail }: { locale: Locale; status: import('./types').SystemStatus | null; node: string; role: Admin['role']; agentManaged: boolean; refresh: () => void; fail: (message: string) => void }) {
  const c = t(locale)
  const [busy, setBusy] = useState('')
  const [nodeSettings, setNodeSettings] = useState(false)
  const [remote, setRemote] = useState<import('./types').NodeStatus | null>(null)
  const canWrite = role !== 'USER'
  const loadRemote = useCallback(async () => {
    if (!agentManaged || !node) return
    try { setRemote(await api.nodeStatus(node)) } catch (cause) { fail(errorText(locale, cause)) }
  }, [agentManaged, node, locale, fail])
  useEffect(() => { void loadRemote() }, [loadRemote])

  async function refreshHealth() {
    refresh()
    if (!agentManaged || !node) return
    setBusy('observe')
    try {
      const previous = remote?.runtime.observed_at_ms ?? 0
      if (canWrite) await api.remoteObserve(node)
      for (let attempt = 0; attempt < (canWrite ? 10 : 1); attempt++) {
        if (attempt > 0) await new Promise((resolve) => window.setTimeout(resolve, 750))
        const next = await api.nodeStatus(node)
        setRemote(next)
        if (!canWrite || (next.runtime.observed_at_ms ?? 0) > previous) break
      }
    } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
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
  const remoteHealthy = !!remote && remote.node.agent_status === 'ONLINE' && remote.runtime.known &&
    !!remote.runtime.core_observed && !!remote.runtime.core_running && remote.node.desired_generation === remote.node.observed_generation
  const healthy = agentManaged ? remoteHealthy : !!status?.readiness.ready && !!status.core.running
  const runtime = remote?.runtime
  const healthNode = remote?.node
  return <>
    <Header eyebrow={`${c.node} / ${c.health}`} title={c.health} subtitle={say(locale, '区分管理 API 存活与核心健康；任何一层无法观测时保持非健康。', 'API liveness and core health are separate; unknown layers are never reported healthy.')}
      action={<div className="head-actions">{canWrite && <button className="table-button" onClick={() => setNodeSettings(true)}><Server size={15} />{say(locale, '节点公网设置', 'Node public settings')}</button>}<button className="table-button" onClick={() => { void refreshHealth() }} disabled={busy === 'observe'}><RefreshCw className={busy === 'observe' ? 'spin' : ''} size={15} />{c.refresh}</button></div>} />
    {!status ? <section className="panel panel-loading"><RefreshCw className="spin" size={18} />{c.loading}</section> : <>
      <section className={`notice ${healthy ? '' : 'warning'}`}>
        <div>{healthy ? <CheckCircle2 /> : <AlertTriangle />}<div>
          <strong>{healthy ? say(locale, '就绪且核心运行中', 'Ready and core running') : say(locale, '就绪或核心健康未确认', 'Readiness or core health is not confirmed')}</strong>
          <p>{agentManaged
            ? (runtime?.known ? say(locale, `Agent 观测于 ${new Date(runtime.observed_at_ms ?? 0).toLocaleString()}`, `Observed by Agent at ${new Date(runtime.observed_at_ms ?? 0).toLocaleString()}`) : say(locale, '尚无 Agent 运行态观测；点击刷新获取。', 'No Agent runtime observation yet; refresh to obtain one.'))
            : (status.readiness.reason || `Desired ${status.desired_generation} · Observed ${status.observed_generation}`)}</p>
        </div></div>
      </section>
      <div className="stat-grid">
        <Card title={say(locale, '管理 API', 'Management API')} ok detail={say(locale, '本页面已通过会话鉴权读取系统状态。', 'This page read system status with an authenticated session.')} />
        <Card title="Xray" ok={agentManaged ? !!runtime?.core_running : !!status.core.running} detail={agentManaged
          ? `PID ${runtime?.pid ?? '—'} · ${runtime?.version ?? 'unknown'}${runtime?.version_verified === false ? say(locale, ' · 版本未验证', ' · version unverified') : ''}`
          : `PID ${status.core.pid ?? '—'} · ${status.core.version ?? 'unknown'}${status.core.version_verified === false ? say(locale, ' · 版本未验证', ' · version unverified') : ''}`} />
        {!agentManaged && <Card title={say(locale, 'SQLite', 'SQLite')} ok={!!status.database.available} detail={`Schema v${status.database.schema_version ?? '—'}`} />}
      </div>
      <div className="stat-grid two">
        <Card title={say(locale, agentManaged ? 'Agent 与流量上报' : '流量采集器', agentManaged ? 'Agent and traffic upload' : 'Traffic collector')} ok={agentManaged ? healthNode?.agent_status === 'ONLINE' : !!status.traffic.collector_healthy} detail={agentManaged
          ? say(locale, `${remote?.traffic.open_gaps ?? 0} 个未关闭缺口 · Agent ${healthNode?.agent_status ?? 'UNKNOWN'}`, `${remote?.traffic.open_gaps ?? 0} open gaps · Agent ${healthNode?.agent_status ?? 'UNKNOWN'}`)
          : say(locale, `${status.traffic.open_gaps ?? 0} 个未关闭缺口 · ${status.traffic.collector_running ? '运行中' : '未运行'}`, `${status.traffic.open_gaps ?? 0} open gaps · ${status.traffic.collector_running ? 'running' : 'stopped'}`)} />
        <Card title={say(locale, 'Generation', 'Generation')} ok={agentManaged ? healthNode?.desired_generation === healthNode?.observed_generation : status.desired_generation === status.observed_generation} detail={agentManaged
          ? say(locale, `期望 ${healthNode?.desired_generation ?? '—'} / 观察 ${healthNode?.observed_generation ?? '—'}`, `Desired ${healthNode?.desired_generation ?? '—'} / observed ${healthNode?.observed_generation ?? '—'}`)
          : say(locale, `期望 ${status.desired_generation} / 观察 ${status.observed_generation}`, `Desired ${status.desired_generation} / observed ${status.observed_generation}`)} />
      </div>
      <section className="panel recovery">
        <h2>{say(locale, '受控恢复操作', 'Controlled recovery actions')}</h2>
        {canWrite ? <div>
          <button onClick={() => { void act('reconcile') }} disabled={!!busy}><RefreshCw className={busy === 'reconcile' ? 'spin' : ''} />{say(locale, '重新对账', 'Reconcile now')}</button>
          <button className="danger-button" onClick={() => { void act('restart') }} disabled={!!busy}>{(busy === 'restart' ? <RefreshCw className="spin" /> : <RotateIcon />)}{say(locale, '重启 Xray', 'Restart Xray')}</button>
        </div> : <div className="read-only-note inline">{c.readOnly}</div>}
      </section>
      <section className="panel worker-list">
        <h2>{say(locale, agentManaged ? 'Control 后台 worker' : '后台 worker', agentManaged ? 'Control background workers' : 'Background workers')}</h2>
        {status.workers.length === 0 && <div className="empty">{say(locale, '暂无 worker 状态。', 'No worker state is available.')}</div>}
        {status.workers.map((worker) => <div key={worker.name}><Dot ok={worker.healthy} /><strong>{worker.name}</strong><span>{worker.running ? say(locale, '运行中', 'Running') : say(locale, '已停止', 'Stopped')}</span></div>)}
      </section>
    </>}
    {nodeSettings && node && <NodeSettingsModal locale={locale} nodeID={node} close={() => setNodeSettings(false)} fail={fail} />}
  </>
}


function NodeSettingsModal({ locale, nodeID, close, fail }: { locale: Locale; nodeID: string; close: () => void; fail: (message: string) => void }) {
  const [nodes, setNodes] = useState<import('./types').Node[]>([])
  const [host, setHost] = useState('')
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    api.controlNodes().then((result) => {
      setNodes(result.nodes)
      setHost(result.nodes.find((item) => item.id === nodeID)?.advertised_host ?? '')
    }).catch((cause) => setError(errorText(locale, cause))).finally(() => setLoading(false))
  }, [nodeID, locale])
  async function save(event: FormEvent) {
    event.preventDefault(); setBusy(true); setError('')
    try { await api.updateControlNode(nodeID, { advertised_host: host.trim() }); close() } catch (cause) { setError(errorText(locale, cause)) } finally { setBusy(false) }
  }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={save}>
    <header><h2>{say(locale, '节点公网设置', 'Node public settings')}</h2><button type="button" onClick={close}>×</button></header>
    <div className="form-stack">
      {loading ? <div className="inline-loading"><RefreshCw className="spin" size={15} />{say(locale, '加载中…', 'Loading…')}</div> : <>
        <label>{say(locale, '公网主机名或 IP', 'Public host name or IP')}<input value={host} placeholder="edge.example.com" onChange={(event) => setHost(event.target.value)} /></label>
      </>}
      {error && <div className="form-error" role="alert">{error}</div>}
    </div>
    <footer><button type="button" onClick={close}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy || loading}>{busy ? say(locale, '保存中…', 'Saving…') : say(locale, '保存', 'Save')}</button></footer>
  </form></div>
}

function Audit({ locale, fail }: { locale: Locale; fail: (message: string) => void }) {
  const c = t(locale)
  const [items, setItems] = useState<import('./types').AuditEntry[]>([])
  const [busy, setBusy] = useState(true)
  const [error, setError] = useState('')
  const load = useCallback(() => {
    setBusy(true); setError('')
    api.audits({ limit: 100 })
      .then((result) => { setItems(result.logs) })
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setBusy(false))
  }, [fail, locale])
  useEffect(load, [load])
  return <>
    <Header eyebrow={`${c.node} / ${c.audit}`} title={c.audit} subtitle={say(locale, '管理员与系统操作的只读记录；响应经过脱敏。', 'Read-only administrative and system activity with redacted details.')} />
    <section className="panel">
      {error && <ErrorBlock message={error} retry={load} locale={locale} />}
      <DataTable rows={items} rowKey={(entry) => entry.id} loading={busy} searchValue={(entry) => `${entry.action} ${entry.actor_id ?? ''} ${entry.actor_type} ${entry.resource_type} ${entry.resource_id ?? ''} ${entry.outcome}`} searchPlaceholder={say(locale, '搜索操作、操作者或资源', 'Search action, actor or resource')} empty={say(locale, '没有符合条件的审计记录。', 'No audit record matches these filters.')} labels={{ sort: (label) => say(locale, `按${label}排序`, `Sort by ${label}`), columns: say(locale, '设置显示列', 'Choose columns'), actions: say(locale, '操作', 'Actions'), loading: c.loading }} columns={[
        { id: 'time', label: say(locale, '时间', 'Time'), width: 220, sortValue: (entry) => entry.created_at_ms, render: (entry) => new Date(entry.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
        { id: 'action', label: 'Action', width: 230, hideable: false, sortValue: (entry) => entry.action, render: (entry) => <span className="mono">{entry.action}</span> },
        { id: 'actor', label: say(locale, '操作者', 'Actor'), width: 190, sortValue: (entry) => entry.actor_id || entry.actor_type, render: (entry) => entry.actor_id || entry.actor_type },
        { id: 'resource', label: say(locale, '资源', 'Resource'), width: 230, sortValue: (entry) => entry.resource_type, render: (entry) => <span>{entry.resource_type}</span> },
        { id: 'outcome', label: say(locale, '结果', 'Outcome'), width: 150, sortValue: (entry) => entry.outcome, render: (entry) => <span className={`state ${entry.outcome === 'SUCCESS' ? 'ok' : 'off'}`}><i />{entry.outcome}</span> },
      ]} />
    </section>
  </>
}

function Header({ title, subtitle, action }: { eyebrow?: string; title: string; subtitle: string; action?: React.ReactNode }) {
  return <div className="page-head"><div><h1>{title}</h1></div>{action}</div>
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
function PlusIcon() { return <span className="icon-inline">+</span> }
function SearchIcon() { return <span className="icon-inline">⌕</span> }
function Trash2Icon() { return <span className="icon-inline">×</span> }
function RotateIcon() { return <RefreshCw size={15} /> }
