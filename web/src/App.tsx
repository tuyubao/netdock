import {BookOpen,KeyRound} from "lucide-react"
import {endpoint, InboundImpact} from './ResourceTools'
import { HistoryPager, batchSize } from './HistoryPager'
import { QuickFind } from './QuickFind'
import { FormEvent, useCallback, useEffect, useRef, useState } from 'react'
import { Activity, Radio, ArrowLeftRight, FileCheck2, Menu, X, Layers, LayoutDashboard, Ticket, AlertTriangle, Bell, CheckCircle2, Code2, Download, FileClock, HeartPulse, Languages, LogOut, Megaphone, Network, RefreshCw, Server, Settings2, Users, WifiOff } from 'lucide-react'
import { api, APIError, setUnauthorizedHandler } from './api'
import { ConfigPreview } from './ConfigPreview'
import { displayLabel, errorText, say, t } from './i18n'
import { DataTable, type TableAction, type TableColumn } from './DataTable'
import type { Admin, Locale, Page } from './types'
import { EventsPage, NodesPage, OverviewPage, UsersPage } from './PhasePages'
import { SubscriptionConfigPage } from './SubscriptionConfigPage'
import { GuidesPage, AnnouncementAdminPage, ClientDownloadAdminPage, ForcedPassword, PortalPage } from './PortalPages'
import { COPY_SUCCESS_EVENT } from './clipboard'
import packageInfo from '../package.json'

type BootState = 'checking' | 'ready' | 'offline'
type AppNotice = { id: number; message: string }
let noticeSequence = 0

async function waitForConfigApply(node: string, operationID: string): Promise<import('./types').ConfigApplyOperation> {
  const deadline = Date.now() + 90000
  for (;;) {
    if (Date.now() >= deadline) throw new APIError(408, 'WRITE_TIMEOUT', 'Operation still pending')
    const operation = await api.configApply(node, operationID)
    if (operation.state === 'SUCCEEDED') return operation
    if (operation.state === 'FAILED') throw new Error(operation.error_message || operation.error_code || 'Configuration apply failed')
    await new Promise((resolve) => window.setTimeout(resolve, 500))
  }
}

export function App() {
  const [locale, setLocale] = useState<Locale>('zh-CN')
  const [passwordOpen,setPasswordOpen]=useState(false)
  const [passwordSaved,setPasswordSaved]=useState(false)
  useEffect(()=>{
    if(!passwordSaved)return
    const timer=setTimeout(()=>setPasswordSaved(false),3000)
    return ()=>clearTimeout(timer)
  },[passwordSaved])
  const [admin, setAdmin] = useState<Admin | null>(null)
  const [boot, setBoot] = useState<BootState>('checking')
  const [bootError, setBootError] = useState<unknown>(null)
  const [bootKey, setBootKey] = useState(0)
  const [page, setPage] = useState<Page>('overview')
  function warmSettings() {
    if (admin && !admin.must_change_password && admin.role !== 'USER' && page !== 'subscription-config') {
      void api.subscriptionConfig().catch(() => {}) // Opening the page retries failed reads.
    }
  }
  const [subscriptionConfigDirty, setSubscriptionConfigDirty] = useState(false)
  const [status, setStatus] = useState<import('./types').SystemStatus | null>(null)
  const [statusError, setStatusError] = useState('')
  const [nodesError, setNodesError] = useState('')
  const [nodes, setNodes] = useState<import('./types').Node[]>([])
  const [nodesLoaded, setNodesLoaded] = useState(false)
  const [controlMode, setControlMode] = useState(false)
  const [hostID, setHostID] = useState('')
  const [inboundScope,setInboundScope]=useState('')
  const [userScope,setUserScope]=useState('')
  const [eventNode, setEventNode] = useState('')
  const [selectedNode, setSelectedNode] = useState('')
  const [notifications, setNotifications] = useState<AppNotice[]>([])
  const [copyNotice, setCopyNotice] = useState(0)
  const [drawer, setDrawer] = useState(false)
  useEffect(() => {
    if (!drawer) return
    const close = (e: KeyboardEvent) => { if (e.key === 'Escape') setDrawer(false) }
    document.addEventListener('keydown', close)
    return () => document.removeEventListener('keydown', close)
  }, [drawer])
  const [topMenu, setTopMenu] = useState<'notifications' | 'account' | null>(null)
  const topActionsRef = useRef<HTMLDivElement>(null)
  const notificationTriggerRef = useRef<HTMLButtonElement>(null)
  const accountTriggerRef = useRef<HTMLButtonElement>(null)
  const popoverRef = useRef<HTMLDivElement>(null)
  const c = t(locale)
  const changePage = (next: Page) => {
    if (next !== page && page === 'subscription-config' && subscriptionConfigDirty && !window.confirm(say(locale, '订阅配置尚未保存，确定离开吗？', 'Subscription settings have unsaved changes. Leave anyway?'))) return false
    if (next !== page) setSubscriptionConfigDirty(false)
    setDrawer(false)
    if (next !== page) {
      document.documentElement.scrollTop = 0
      document.body.scrollTop = 0
    }
    setEventNode(''); setInboundScope(''); setUserScope('')
    setPage(next)
    return true
  }

  const notify = useCallback((message: string) => {
    setNotifications((current) => [{ id: ++noticeSequence, message }, ...current].slice(0, 5))
  }, [])

  useEffect(() => setUnauthorizedHandler(() => {
    setPasswordOpen(false); setPasswordSaved(false)
    setAdmin(null)
    setSelectedNode('')
    setHostID('')
    setNodes([])
    setStatus(null)
    setStatusError('')
    setNodesError('')
    setNodesLoaded(false)
    setNotifications([])
    setTopMenu(null)
    setPage('overview')
  }), [])

  useEffect(() => {
    let timer = 0
    const copied = () => {
      setCopyNotice((current) => current + 1)
      window.clearTimeout(timer)
      timer = window.setTimeout(() => setCopyNotice(0), 1800)
    }
    window.addEventListener(COPY_SUCCESS_EVENT, copied)
    return () => { window.clearTimeout(timer); window.removeEventListener(COPY_SUCCESS_EVENT, copied) }
  }, [])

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
      setBootError(error)
      setBoot('offline')
    })
    return () => { cancelled = true }
  }, [bootKey])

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
      const host = result.management_node_id ?? ''
      setHostID(host)
      // Keep a removed selection unresolved until the operator chooses a replacement.
      setSelectedNode((current) => current || host || (result.nodes.length === 1 ? result.nodes[0].id : ''))
    } catch (error) {
      if (!(error instanceof APIError && error.status === 401)) {
        setNodesError(errorText(locale, error))
        setNodesLoaded(true)
      }
    }
  }, [locale])

  useEffect(() => {
    if (!admin || admin.role === 'USER') return
    let active = true
    let pending = false
    let timer = 0
    const load = async () => {
      window.clearTimeout(timer)
      if (!active || document.hidden || pending) return
      pending = true
      await Promise.all([refreshStatus(), refreshNodes()])
      pending = false
      if (active && !document.hidden) timer = window.setTimeout(load, 15000)
    }
    document.addEventListener('visibilitychange', load)
    void load()
    return () => {
      active = false
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', load)
    }
  }, [admin, refreshStatus, refreshNodes])

  useEffect(() => {
    if (admin?.role === 'USER' && page !== 'portal') setPage('portal')
  }, [admin, page])

  if (boot === 'checking') {
    return <div className="center-screen"><RefreshCw className="spin" /> {c.loading}</div>
  }
  if (boot === 'offline') {
    return <div className="center-screen offline-screen"><WifiOff />
      <div><strong>{c.offline}</strong><p>{errorText(locale, bootError)}</p></div>
      <button className="primary" onClick={() => { void setBootKey((value) => value + 1) }}><RefreshCw size={16} />{c.retry}</button>
    </div>
  }
  if (!admin) {
    return <Login locale={locale} onLocale={setLocale} onLogin={(next) => { setNotifications([]); setNodesLoaded(false); setAdmin(next); setPage('overview') }} />
  }

  const localHealthy = !!status?.readiness.ready && !!status.core.running
  const nodeInfo = nodes.find((item) => item.id === selectedNode)
  const node = nodeInfo?.id ?? ''
  const scoped = ['users', 'config', 'health'].includes(page)
  const hostName = nodes.find((item) => item.id === hostID)?.name
  const healthy = node ? ((controlMode || nodeInfo?.agent_managed) ? nodeInfo?.agent_status === 'ONLINE' : localHealthy) : nodes.every((item) => item.agent_managed ? item.agent_status === 'ONLINE' : item.status === 'ACTIVE')
  const healthKnown = node ? ((controlMode || nodeInfo?.agent_managed) ? !!nodeInfo : !!status) : nodes.length > 0

  const healthIssue = healthKnown && !healthy
  const notificationCount = notifications.length + Number(!!statusError) + Number(!!nodesError) + Number(healthIssue)
  const nav: [Page, string, typeof Server][] = admin.role === 'USER' ? [
    ['portal', say(locale, '个人中心', 'My subscription'), Ticket],
  ] : [
    ['overview', c.overview, LayoutDashboard],
    ['portal', say(locale, '我的订阅', 'My subscription'), Ticket],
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
    ["guides", say(locale, "文档管理", "Client guides"), BookOpen],
  ]

  async function signOut() {
    try { await api.logout() } catch { /* local state is cleared regardless */ }
    setPasswordOpen(false); setPasswordSaved(false)
    setAdmin(null)
    setSelectedNode('')
    setHostID('')
    setNodes([])
    setStatus(null)
    setNodesLoaded(false)
    setNotifications([])
    setTopMenu(null)
    setPage('overview')
  }

  return <div className={admin.role==='USER'?'app-shell member-shell':'app-shell'}>
    {passwordOpen&&<ForcedPassword locale={locale} onCancel={()=>setPasswordOpen(false)} onChanged={()=>{setPasswordOpen(false);setPasswordSaved(true)}}/>}
    {passwordSaved&&<div className="operation-toast" role="status"><CheckCircle2 size={18}/>{say(locale,'密码已修改','Password updated')}</div>}
    {copyNotice > 0 && <div key={copyNotice} className="operation-toast" role="status" aria-live="polite"><CheckCircle2 size={18}/>{say(locale, '已复制到剪贴板', 'Copied to clipboard')}</div>}
    <header className="topbar">
      {admin.role!=='USER' && <button className="nav-toggle"  aria-expanded={drawer} aria-controls="main-nav" aria-label={say(locale,'菜单','Menu')} onClick={() => setDrawer(!drawer)}>{drawer ? <X /> : <Menu />}</button>}
      <div className="brand"><span className="brand-mark"><Layers size={20} /></span><strong>NetDock</strong></div>
      {scoped && !admin.must_change_password && admin.role !== 'USER' && nodes.length > 0 && <div className="node-context">
        <Server size={15} />
        {nodes.length === 1 && nodeInfo ? <span>{nodeInfo.name}</span> :
          <select aria-label={say(locale, '操作节点', 'Target node')} value={node} onChange={event => {setUserScope('');setSelectedNode(event.target.value)}}>
            {!node && <option value="" disabled>{say(locale,'选择节点','Select node')}</option>}
            {nodes.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
          </select>}
      </div>}
      <div className="top-actions" ref={topActionsRef}>
        {admin.role !== 'USER' && !admin.must_change_password && <QuickFind pages={nav} nodes={nodes} locale={locale} navigate={(id, target) => {
          if (!changePage(id)) return false
          if (target) setSelectedNode(target)
          setTopMenu(null)
          return true
        }} />}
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
              {healthIssue && <button className="notification-item is-warning" onClick={() => { if (changePage('health')) setTopMenu(null) }}><HeartPulse size={17} /><div><strong>{say(locale, '服务健康异常', 'Service health issue')}</strong><p>{say(locale, '节点或核心当前需要处理。', 'The node or core currently needs attention.')}</p></div></button>}
              {notificationCount === 0 && <div className="notification-empty"><CheckCircle2 size={20} /><span>{say(locale, '暂无新通知', 'No new notifications')}</span></div>}
            </div>
            {admin.role!=='USER' && <button className="popover-footer" onClick={() => { if (changePage('events')) setTopMenu(null) }}>{say(locale, '查看全部事件', 'View all events')}</button>}
          </div>}
        </div>
        <div className="top-menu">
          <button ref={accountTriggerRef} className="avatar-button" aria-label={say(locale, '账户菜单', 'Account menu')} aria-haspopup="dialog" aria-expanded={topMenu === 'account'} onClick={() => setTopMenu(topMenu === 'account' ? null : 'account')}><span className="avatar">{admin.username[0]?.toUpperCase()}</span></button>
          {topMenu === 'account' && <div ref={popoverRef} className="top-popover account-popover" role="dialog" aria-label={say(locale, '账户菜单', 'Account menu')}>
            <div className="account-summary"><span className="avatar avatar-large">{admin.username[0]?.toUpperCase()}</span><div><strong>{admin.username}</strong><span className={`role-chip role-${admin.role.toLowerCase()}`}>{displayLabel(locale, admin.role)}</span></div></div>
            <div className="popover-separator" />
            {!admin.must_change_password&&<button onClick={()=>{setTopMenu(null);setPasswordOpen(true)}}><KeyRound size={17}/><span>{say(locale,'修改密码','Change password')}</span></button>}
            <button aria-label={say(locale, '切换语言', 'Switch language')} onClick={() => { setLocale(locale === 'zh-CN' ? 'en' : 'zh-CN'); setTopMenu(null) }}><Languages size={17} /><span>{say(locale, '切换语言', 'Switch language')}</span></button>
            <div className="popover-separator" />
            <button className="signout-button" aria-label={c.logout} onClick={() => { if (page === 'subscription-config' && subscriptionConfigDirty && !window.confirm(say(locale, '订阅配置尚未保存，确定退出吗？', 'Subscription settings have unsaved changes. Sign out anyway?'))) return; setTopMenu(null); void signOut() }}><LogOut size={17} /><span>{c.logout}</span></button>
          </div>}
        </div>
      </div>
    </header>
    {drawer && <button className="nav-shade" aria-label={say(locale,'关闭菜单','Close menu')} onClick={() => setDrawer(false)} />}
    {admin.role!=='USER' && <aside id="main-nav"  className={drawer ? 'sidebar is-open' : 'sidebar'}>
      <nav>{nav.map(([id, label, Icon]) => <div key={id} className="nav-entry">
        {id === 'nodes' && <div className="nav-label">{say(locale,'资源管理','Resources')}</div>}
        {id === 'health' && <div className="nav-label">{say(locale,'运行监控','Monitoring')}</div>}
        {id === 'announcements' && <div className="nav-label">{say(locale,'用户服务','User services')}</div>}
        <button data-page={id} onPointerEnter={id === 'subscription-config' ? warmSettings : undefined} onFocus={id === 'subscription-config' ? warmSettings : undefined} aria-current={page === id ? 'page' : undefined} className={page === id ? 'active' : ''} onClick={() => { changePage(id) }}>
        <Icon size={18} /><span>{label}</span>{id === 'health' && status && !healthy && <span className="alert-count">!</span>}
      </button></div>)}</nav>
      <div className="sidebar-foot"><Server size={17} /><span>NetDock v{packageInfo.version}</span></div>
    </aside>}
    <main className={['events','health','audit'].includes(page) ? 'monitor-view' : ['users','inbounds','nodes','announcements','clients','guides'].includes(page) ? 'resource-view' : undefined}>
      {admin.must_change_password ? <ForcedPassword locale={locale} onChanged={() => setAdmin({ ...admin, must_change_password: false })} /> : admin.role === 'USER' ? <PortalPage locale={locale} fail={notify} /> : !nodesLoaded && ['nodes', 'inbounds', 'users', 'config', 'health'].includes(page) ? <div className="center-screen"><RefreshCw className="spin" size={20} /> {c.loading}</div> : <>
        {page === 'overview' && <OverviewPage navigate={(target, id) => { if (changePage(target) && id) setSelectedNode(id) }} hostID={hostID} hostName={hostName} locale={locale} fail={notify} />}
        {page === 'portal' && <PortalPage locale={locale} fail={notify} />}
        {page === 'nodes' && <NodesPage openInbounds={id=>{changePage('inbounds');setInboundScope(id)}} openHealth={id=>{changePage('health');setSelectedNode(id)}} hostID={hostID} locale={locale} role={admin.role} selected={selectedNode} initialNodes={nodes} onSelect={setSelectedNode} onChanged={() => { void refreshNodes() }} fail={notify} />}
        {page === 'inbounds' && (nodes.length ? <Inbounds key={inboundScope} initialNode={inboundScope} openUsers={(id,binding)=>{changePage('users');setSelectedNode(id);setUserScope(binding)}} locale={locale} nodes={nodes} role={admin.role} fail={notify} /> : <NodeScopeGate locale={locale} openNodes={() => setPage('nodes')} />)}
        {scoped && nodes.length > 0 && !node && <div className="scope-gate" role="alert">
          <Network size={28} />{selectedNode ? say(locale, '原节点不可用，请重新选择。', 'Previous node unavailable. Select again.') : say(locale, '请先在顶部选择节点。', 'Choose a node above to continue.')}
        </div>}
        {page === 'users' && (!nodes.length || node) && (node ? <UsersPage initialInbound={userScope} key={node+":"+userScope} locale={locale} node={node} role={admin.role} fail={notify} /> : <NodeScopeGate locale={locale} openNodes={() => setPage('nodes')} />)}
        {page === 'subscription-config' && <SubscriptionConfigPage locale={locale} role={admin.role} fail={notify} onDirtyChange={setSubscriptionConfigDirty} />}
        {page === 'config' && (!nodes.length || node) && (node ? <ConfigWithRevisions key={node} locale={locale} node={node} role={admin.role} agentManaged={controlMode || !!nodeInfo?.agent_managed} fail={notify} /> : <NodeScopeGate locale={locale} openNodes={() => setPage('nodes')} />)}
        {page === 'health' && (!nodes.length || node) && (node ? <Health openEvents={() => {changePage('events'); setEventNode(node)}} statusError={statusError} key={node} locale={locale} status={status} node={node} role={admin.role} agentManaged={controlMode || !!nodeInfo?.agent_managed} refresh={() => { void refreshStatus() }} fail={notify} /> : <NodeScopeGate locale={locale} openNodes={() => setPage('nodes')} />)}
        {page === 'events' && <EventsPage key={eventNode} nodes={nodes} openHealth={id => { setSelectedNode(id); changePage('health') }} locale={locale} node={eventNode} role={admin.role} fail={notify} />}
        {page === 'audit' && <Audit locale={locale} />}
        {page === 'announcements' && <AnnouncementAdminPage locale={locale} fail={notify} />}
        {page === 'clients' && <ClientDownloadAdminPage locale={locale} fail={notify} />}
        {page === "guides" && <GuidesPage locale={locale} fail={notify} />}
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
      <span className="login-logo"><Layers /></span>
      <h1>{c.login}</h1>
      {error && <div className="form-error" role="alert">{error}</div>}
      <label>{c.username}<input autoFocus required autoComplete="username" value={username} onChange={(event) => setUsername(event.target.value)} /></label>
      <label>{c.password}<input required type="password" autoComplete="current-password" value={password} onChange={(event) => setPassword(event.target.value)} /></label>
      <button className="primary" disabled={busy}>{busy ? c.loading : c.signIn}</button>
    </form>
  </div>
}

export function Inbounds({ initialNode='',openUsers,locale, nodes, role, fail }: { initialNode?:string; openUsers?:(id:string,binding:string)=>void; locale: Locale; nodes: import('./types').Node[]; role: Admin['role']; fail: (message: string) => void }) {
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
    // Bound concurrent reads and preserve node order even on a slow connection.
    const batches: import('./types').Inbound[][] = []
    let cursor = 0
    let failed = 0
    const worker = async () => {
      while (request === requestRef.current && cursor < currentNodes.length) {
        const index = cursor++
        const node = currentNodes[index]
        try {
          const result = await api.inbounds(node.id)
          batches[index] = result.inbounds.map((item) => ({ ...item, node_id: node.id }))
        } catch {
          failed++
        }
      }
    }
    Promise.all(Array.from({ length: Math.min(4, currentNodes.length) }, worker))
      .then(() => {
        if (request !== requestRef.current) return
        setItems(batches.flat())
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
  const [stateFilter, setStateFilter] = useState('all')
  const nodeMap = new Map(nodes.map(node => [node.id, node]))
  const [nodeFilter,setNodeFilter] = useState(initialNode)
  const filtered = items.filter(item => (!nodeFilter || nodeFilter===item.node_id) && (stateFilter==='all' || (stateFilter==='missing'
    ? item.enabled && !endpoint(nodeMap.get(item.node_id)?.advertised_host,item.advertised_port)
    : (stateFilter==='enabled')===item.enabled)))
  const columns: TableColumn<import('./types').Inbound>[] = [
    { id: 'name', label: say(locale, '名称', 'Name'), width: 260, minWidth: 190, hideable: false, sortValue: (item) => item.tag, render: (item) => <div><strong>{item.tag}</strong>{openUsers && <button className="trace-link row-detail" onClick={()=>openUsers(item.node_id,item.id)}>{say(locale,'已分配用户','Assigned users')} →</button>}</div> },
    { id: 'node', label: say(locale, '节点', 'Node'), width: 200, hideable: false, sortValue: (item) => nodeMap.get(item.node_id)?.name ?? '', render: (item) => <strong>{nodeMap.get(item.node_id)?.name ?? '—'}</strong> },
    { id: 'protocol', label: say(locale, '协议', 'Protocol'), width: 140, sortValue: (item) => item.protocol, render: (item) => <span className="protocol">{item.protocol}</span> },
    { id: 'address', label: say(locale, '监听端口', 'Listener'), width: 155, sortValue: item => item.listen_port, render: item => <div><strong>{item.listen_port}</strong><span className="row-detail">{item.listen_address}</span></div> },
    { id:'public',label:say(locale,'订阅地址','Client endpoint'),width:285,sortValue:i=>i.advertised_port ?? 0,render:i=>{
      const host=nodeMap.get(i.node_id)?.advertised_host
      return !i.enabled ? '—' : endpoint(host,i.advertised_port) || <span className="warn-text">{!host ? say(locale,'缺少节点地址','Missing host') : say(locale,'缺少订阅端口','Missing port')}</span>
    }},
    { id: 'tls', label: say(locale, '证书域名 (SNI)', 'TLS name (SNI)'), width: 230, sortValue: item => item.tls.server_name ?? '', render: item => item.tls.server_name || '—' },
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
      <DataTable proportional toolbar={<>
        <select aria-label={say(locale,'按节点筛选','Filter by node')} value={nodeFilter} onChange={e=>setNodeFilter(e.target.value)}>
          <option value="">{say(locale,'全部节点','All nodes')}</option>
          {nodes.map(n=><option key={n.id} value={n.id}>{n.name}</option>)}
        </select>
        <select aria-label={say(locale,'筛选入站','Filter inbounds')} value={stateFilter} onChange={e => setStateFilter(e.target.value)}>
        <option value="all">{say(locale,'全部入站','All inbounds')}</option>
        <option value="enabled">{say(locale,'已启用','Enabled')}</option>
        <option value="disabled">{say(locale,'已禁用','Disabled')}</option>
        <option value="missing">{say(locale,'订阅地址不完整','Missing endpoint')}</option>
      </select></>} rows={filtered} rowKey={(item) => `${item.node_id}:${item.id}`} columns={columns} actions={actions} loading={busy} searchValue={(item) => `${item.tag} ${item.id} ${nodeMap.get(item.node_id)?.advertised_host ?? ''} ${nodeMap.get(item.node_id)?.name ?? ''} ${item.protocol} ${item.listen_address}:${item.listen_port} ${item.advertised_port ?? ''} ${item.tls.server_name ?? ''}`} searchPlaceholder={say(locale, '搜索入站、节点、协议或地址', 'Search tag, node, protocol or address')} empty={items.length ? say(locale, '没有匹配的入站。', 'No inbound matches this search.') : say(locale, '尚未创建入站。', 'No inbounds yet.')} labels={{ sort: (label) => say(locale, `按${label}排序`, `Sort by ${label}`), columns: say(locale, '设置显示列', 'Choose columns'), actions: say(locale, '操作', 'Actions'), previous: say(locale, '上一页', 'Previous'), next: say(locale, '下一页', 'Next'), loading: c.loading }} />
    </section>
    {editing !== undefined && <InboundForm initialNode={nodeFilter} locale={locale} nodes={nodes} value={editing} close={() => setEditing(undefined)} saved={() => { setEditing(undefined); load() }} fail={fail} />}
  </>
}

export function InboundForm({ initialNode,locale, nodes, value, close, saved, fail }: { initialNode?:string; locale: Locale; nodes: import('./types').Node[]; value: import('./types').Inbound | null; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const c = t(locale)
  const [node, setNode] = useState(value?.node_id ?? (initialNode || (nodes.length === 1 ? nodes[0].id : '')))
  const [form, setForm] = useState({
    tag: value?.tag ?? '', protocol: value?.protocol ?? 'TROJAN', listen_address: value?.listen_address ?? '0.0.0.0',
    listen_port: value?.listen_port ?? 443, advertised_port: value?.advertised_port ? String(value.advertised_port) : '', enabled: value?.enabled ?? true,
    server_name: value?.tls.server_name ?? '', certificate_ref: value?.tls.certificate_ref ?? '', key_ref: value?.tls.key_ref ?? '',
  })
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    if (!value && !nodes.some((item) => item.id === node)) setNode('')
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
    const tls = { server_name: form.server_name.trim(), certificate_ref: form.certificate_ref.trim(), key_ref: form.key_ref.trim(), alpn: value?.tls.alpn ?? ['h2', 'http/1.1'] }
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
      <label>{say(locale, '节点', 'Node')}<select required value={node} disabled={!!value} onChange={(event) => setNode(event.target.value)}>{!nodes.some((item) => item.id === node) && <option value="" disabled>{say(locale, '请选择节点', 'Select a node')}</option>}{nodes.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}</select></label>
      <Field label={say(locale, '入站名称 (Tag)', 'Name (Tag)')} value={form.tag} set={(next) => set('tag', next)} />
      <label>{say(locale, '协议', 'Protocol')}<select value={form.protocol} disabled={!!value} onChange={(event) => set('protocol', event.target.value)}><option>TROJAN</option><option>VLESS</option></select></label>
      <label className="check"><input type="checkbox" checked={form.enabled} onChange={(event) => set('enabled', event.target.checked)} />{say(locale, '启用', 'Enabled')}</label>
      <h3 className="field-section">{say(locale,'监听与订阅','Listener and subscription')}</h3>
      <Field label={say(locale, '监听地址', 'Listen address')} value={form.listen_address} set={(next) => set('listen_address', next)} />
      <label>{say(locale, '端口', 'Port')}<input required type="number" min="1" max="65535" value={form.listen_port} onChange={(event) => set('listen_port', event.target.value)} /></label>
      <label>{say(locale, '订阅端口', 'Subscription port')}<input type="number" min="1" max="65535" required={!!value?.advertised_port} value={form.advertised_port} onChange={(event) => set('advertised_port', event.target.value)} /></label>
      <button className="table-button match-port" type="button" onClick={()=>set('advertised_port',String(form.listen_port))}>{say(locale,'使用监听端口','Use listener port')}</button>
      <div className="connection-preview">
        <strong>{say(locale,'订阅中的连接地址','Endpoint in subscription')}</strong>
        <span>{!form.enabled ? say(locale,'已禁用，不会出现在订阅中','Disabled and omitted') :
          endpoint(nodes.find(n=>n.id===node)?.advertised_host,Number(form.advertised_port)) ||
          say(locale,'节点地址和订阅端口都要填写，否则订阅会跳过这条线路。','Both host and public port are required for inclusion.')}</span>
        {value && <InboundImpact value={value} locale={locale}/>}
      </div>
      <h3 className="field-section">TLS</h3>
      <Field label={say(locale, '证书域名 (SNI)', 'Server name (SNI)')} value={form.server_name} set={(next) => set('server_name', next)} />
      <Field label={say(locale, '证书引用（tls_dir 内文件名）', 'Certificate ref (file in tls_dir)')} value={form.certificate_ref} set={(next) => set('certificate_ref', next)} />
      <Field label={say(locale, '私钥引用（tls_dir 内文件名）', 'Key ref (file in tls_dir)')} value={form.key_ref} set={(next) => set('key_ref', next)} />

    </div>
    {error && <div className="form-error modal-error" role="alert">{error}</div>}
    <footer><button type="button" onClick={close} disabled={busy}>{c.cancel}</button><button className="primary" disabled={busy}>{busy ? say(locale, '正在发布…', 'Applying…') : say(locale, '保存并应用', 'Save & apply')}</button></footer>
  </form></div>
}

function ConfigWithRevisions({ locale, node, role, agentManaged, fail }: { locale: Locale; node: string; role: Admin['role']; agentManaged: boolean; fail: (message: string) => void }) {
  return <Config locale={locale} node={node} role={role} agentManaged={agentManaged} fail={fail} />
}

export function Config({ locale, node, role: _role, agentManaged: _agentManaged, fail }: { locale: Locale; node: string; role: Admin['role']; agentManaged: boolean; fail: (message: string) => void }) {
  const c = t(locale)
  const [document, setDocument] = useState<import('./types').EffectiveConfig | null>(null)
  const [busy, setBusy] = useState(true)
  const [error, setError] = useState('')
  const [revision, setRevision] = useState(0)
  useEffect(() => {
    let cancelled = false
    setBusy(true)
    setError('')
    const controller = new AbortController()
    api.effectiveConfig(node, controller.signal).then((next) => {
      if (!cancelled) setDocument(next)
    }).catch((cause) => {
      if (cancelled) return
      const message = errorText(locale, cause)
      setError(message)
      fail(message)
    }).finally(() => { if (!cancelled) setBusy(false) })
    return () => { cancelled = true; controller.abort() }
  }, [node, fail, locale, revision])

  return <>
    <Header title={say(locale, '完整配置', 'Full configuration')} subtitle=""
      action={<button className="table-button" onClick={() => setRevision(n => n + 1)} disabled={busy}><RefreshCw className={busy ? 'spin' : ''} size={15} />{c.refresh}</button>} />
    {error && <div className="form-error" role="alert">{error}</div>}
    {document ? <ConfigPreview content={document.content} locale={locale} /> : busy && <div className="panel settings-placeholder" aria-label={c.loading}><i/><i/><i/></div>}
  </>
}

function Health({ openEvents, locale, statusError, status, node, role, agentManaged, refresh, fail }: { openEvents: () => void; locale: Locale; statusError: string; status: import('./types').SystemStatus | null; node: string; role: Admin['role']; agentManaged: boolean; refresh: () => void; fail: (message: string) => void }) {
  const c = t(locale)
  const [busy, setBusy] = useState('')
  const [remoteError, setRemoteError] = useState('')
  const [now, setNow] = useState(Date.now)
  const [remote, setRemote] = useState<import('./types').NodeStatus | null>(null)
  const canWrite = role !== 'USER'
  useEffect(() => {
    if (!agentManaged || !node || busy) return
    let active = true
    let pending = false
    async function read() {
      if (pending || document.hidden) return
      pending = true
      try {
        const next = await api.nodeStatus(node)
        if (active) { setRemote(next); setRemoteError('') }
      } catch (cause) {
        if (active) setRemoteError(errorText(locale, cause))
      } finally {
        pending = false
        if (active) setNow(Date.now())
      }
    }
    void read()
    const timer = window.setInterval(read, 30000)
    document.addEventListener('visibilitychange', read)
    return () => {
      active = false
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', read)
    }
  }, [agentManaged, node, locale, busy])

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
        setRemote(next); setRemoteError(''); setNow(Date.now())
        if (!canWrite || (next.runtime.observed_at_ms ?? 0) > previous) break
      }
    } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  async function act(name: 'restart' | 'reconcile') {
    const targetNode = node || status?.node_id
    if (!targetNode) return
    if (name === 'restart' && !window.confirm(say(locale, '重启 Xray 会影响该节点全部连接，确定继续？', 'Restarting Xray affects every connection on this node. Continue?'))) return
    if (name === 'reconcile' && !window.confirm(say(locale, '将所有用户的最新设置同步到此节点？', 'Run a full user reconciliation?'))) return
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
  const runtime = remote?.runtime
  const observed = runtime?.observed_at_ms ?? 0
  const healthNode = remote?.node
  const heartbeat = healthNode?.last_seen_at_ms ?? 0
  const connected = !remoteError && healthNode?.agent_status === 'ONLINE' && Math.abs(now - heartbeat) <= 90000
  const fresh = connected && runtime?.known && runtime.core_observed && Math.abs(now - observed) <= 300000
  const core = agentManaged ? runtime : status?.core
  const running = agentManaged ? fresh && runtime?.core_running : status?.core.running
  const source = agentManaged ? healthNode : status
  const synced = !!source && (!agentManaged || connected) && source.desired_generation === source.observed_generation
  const gaps = agentManaged ? remote?.traffic.open_gaps : status?.traffic.open_gaps
  const recent = agentManaged ? remote?.traffic.recent_gaps : gaps
  const trafficOK = (agentManaged ? connected : status?.traffic.collector_healthy) && (recent ?? gaps) === 0
  const workers = status?.workers ?? []
  const issues = workers.filter(w => !w.running || !w.healthy).length
  const ready = !statusError && !!status?.readiness.ready && (agentManaged ? connected : status.database.available)
  const checks = [ready, running, synced, trafficOK]
  const passed = checks.filter(Boolean).length
  const healthy = passed === checks.length && !issues
  const stamp = (ms: number) => new Date(ms).toLocaleString(locale)
  return <>
    <Header title={c.health} eyebrow="" subtitle=""
      action={<div className="head-actions"><button className="table-button" onClick={openEvents}><Bell size={15}/>{say(locale,'节点事件','Node events')}</button><button className="table-button" onClick={() => { void refreshHealth() }} disabled={!!busy}><RefreshCw className={busy === 'observe' ? 'spin' : ''} size={15} />{c.refresh}</button></div>} />
    {statusError || remoteError ? <div className="form-error" role="alert">{statusError || remoteError}</div> :
      !status || (agentManaged && !remote) ? <section className="panel panel-loading"><RefreshCw className="spin" size={18} />{c.loading}</section> : <>
      <div className="health-layout"><section className="panel service-checks">
        <div className={`checks-heading ${healthy ? 'checks-ok' : 'checks-warn'}`}>
          <h2>{healthy ? <CheckCircle2 color="#168258" /> : <AlertTriangle color="#b56a11" />}{healthy ? say(locale, '服务运行正常', 'All checks passed') : say(locale, '有项目需要检查', 'Checks need attention')}</h2>
          <div className="check-summary"><strong>{say(locale,`通过 ${passed} / ${checks.length} 项检查`,`${passed} of ${checks.length} checks passed`)}</strong>
          {agentManaged && heartbeat > 0 && <span>{say(locale, '最近心跳', 'Last heartbeat')} {stamp(heartbeat)}</span>}</div>
        </div>
        <div className="component-grid">
        <Card icon={<Radio/>} locale={locale} title={agentManaged ? say(locale, '节点连接', 'Node connection') : 'SQLite'} ok={ready}
          detail={!status.readiness.ready ? say(locale,'控制台尚未就绪','Console not ready') : agentManaged ? (connected ? say(locale,'节点在线','Online') : say(locale,'节点离线或心跳超时','Offline or stale heartbeat')) : (status.database.available ? say(locale,'数据库可用','Available') : say(locale,'数据库不可用','Unavailable'))} />
        <Card icon={<Activity/>} locale={locale} title="Xray" unknown={agentManaged && !fresh} ok={!!running} detail={agentManaged && !fresh
          ? (observed ? stamp(observed) + ' · ' : '') + say(locale,'当前状态未知，请刷新检查','Status unknown. Refresh to check.')
          : (running ? (core?.version || say(locale,'运行中','Running')) : say(locale,'已停止','Stopped')) + (core?.version_verified === false ? say(locale,' · 版本未验证',' · Unverified version') : '')} />
        <Card icon={<ArrowLeftRight/>} locale={locale} title={say(locale, '流量统计', 'Traffic records')} unknown={agentManaged && !connected} ok={!!trafficOK}
          detail={agentManaged && !connected ? say(locale,'等待节点恢复上报','Waiting for node reports') : !agentManaged && !status.traffic.collector_healthy ? say(locale,'流量采集异常','Collector unhealthy') : recent === 0 && !gaps ? say(locale,'未发现缺失记录','No missing intervals') : recent == null || !agentManaged ? say(locale, `${gaps ?? '—'} 段记录不完整`, `${gaps ?? '—'} incomplete intervals`) :
          say(locale, `近 24 小时有 ${recent} 段记录不完整`, `${recent} incomplete intervals in 24h`) +
          ((gaps ?? 0) > recent ? say(locale, ` · 更早 ${Number(gaps) - recent} 段`, ` · ${Number(gaps) - recent} older`) : '')} />
        <Card icon={<FileCheck2/>} locale={locale} title={say(locale, '配置同步', 'Configuration')} unknown={agentManaged && !connected} ok={synced}
          detail={say(locale, `当前版本 ${source?.observed_generation ?? '—'} · 目标版本 ${source?.desired_generation ?? '—'}`, `Current ${source?.observed_generation ?? '—'} · Target ${source?.desired_generation ?? '—'}`)} />
        </div>
        {canWrite && <div className="recovery"><div>
          <button onClick={() => { void act('reconcile') }} disabled={!!busy || (agentManaged && !connected)}><RefreshCw size={15} className={busy === 'reconcile' ? 'spin' : ''} />{say(locale, '同步用户', 'Sync users')}</button>
          <button className="danger-button" onClick={() => { void act('restart') }} disabled={!!busy || (agentManaged && !connected)}><RotateIcon />{say(locale, '重启 Xray', 'Restart Xray')}</button>
        </div></div>}
      </section>
      <details className="panel worker-list" open={issues > 0 || window.innerWidth >= 1240}>
        <summary>{say(locale,'后台任务','Background tasks')} · {issues ? say(locale,`${issues} 项异常`,`${issues} need attention`) : workers.length}</summary>
        {workers.map(w => <div key={w.name}><Dot ok={w.healthy && w.running} /><strong>{displayLabel(locale,w.name)}</strong><span>{!w.running ? say(locale,'已停止','Stopped') : w.healthy ? say(locale,'运行中','Running') : say(locale,'需检查','Check')}</span></div>)}
      </details></div>
    </>}
  </>
}

function Audit({ locale }: { locale: Locale }) {
  const c = t(locale)
  const [items, setItems] = useState<import('./types').AuditEntry[]>([])
  const [busy, setBusy] = useState(true)
  const [error, setError] = useState('')
  const [offset, move] = useState(0)
  const [total,setTotal] = useState(0)
  const [days, setDays] = useState(0)
  const [outcome, setOutcome] = useState('')
  const [scope, setScope] = useState<{actor?:string;resource?:string;action?:string;label:string}>()
  const request = useRef(0)
  const load = useCallback(() => {
    const id = ++request.current
    setBusy(true); setError(''); setItems([])
    api.audits({ limit: batchSize, offset, outcome, actor: scope?.actor, action:scope?.action, resource: scope?.resource, since: days ? Date.now()-days*86400000 : undefined })
      .then(result => { if (id === request.current) { setItems(result.logs); setTotal(result.total ?? result.logs.length) } })
      .catch(cause => { if (id === request.current) { setError(errorText(locale,cause)); setTotal(0) } })
      .finally(() => { if (id === request.current) setBusy(false) })
  }, [locale, days, outcome, scope, offset])
  useEffect(load, [load])
  return <>
    <Header eyebrow="" title={c.audit} subtitle="" action={<button className="table-button" disabled={busy} onClick={load}><RefreshCw size={15}/>{c.refresh}</button>} />
    <section className="panel">
      {error && <ErrorBlock message={error} retry={load} locale={locale} />}
      {scope && <button className="scope-chip" onClick={() => {setScope(undefined);move(0)}}>{scope.label} <X size={14}/></button>}
      <DataTable proportional inspect={e=><>
        <div className="record-title"><FileClock size={16}/>{say(locale,'操作详情','Activity details')}</div>
        <h2>{displayLabel(locale,e.action)}</h2>
        <p>{new Date(e.created_at_ms).toLocaleString(locale)} · {displayLabel(locale,e.outcome)}</p>
        <dl>
          <dt>{say(locale,'操作者','Actor')}</dt><dd>{e.actor_name ? '@'+e.actor_name : displayLabel(locale,e.actor_type)}</dd>
          <dt>{say(locale,'操作对象','Target')}</dt><dd>{displayLabel(locale,e.resource_type)}</dd>
          {e.resource_id && <><dt>{say(locale,'资源编号','Resource ID')}</dt><dd><button className="trace-link" onClick={()=>{setScope({resource:e.resource_id,label:e.resource_id!});move(0)}}>{e.resource_id}</button></dd></>}
          {typeof e.details?.error_code==='string' && <><dt>{say(locale,'失败原因','Failure code')}</dt><dd>{displayLabel(locale,e.details.error_code)}</dd></>}
          {typeof e.details?.node_id==='string' && <><dt>{say(locale,'相关节点','Node ID')}</dt><dd>{e.details.node_id}</dd></>}
          {e.request_id && <><dt>{say(locale,'请求编号','Request ID')}</dt><dd>{e.request_id}</dd></>}
          <dt>{say(locale,'审计编号','Audit ID')}</dt><dd>{e.id}</dd>
        </dl>
        <button className="table-button" onClick={()=>{setScope({action:e.action,label:displayLabel(locale,e.action)});move(0)}}>{say(locale,'筛选同类操作','Filter by this action')}</button>
      </>} toolbar={<>
        <select aria-label={say(locale,'时间范围','Time range')} value={days} onChange={e=>{setDays(Number(e.target.value));move(0)}}>
          <option value={0}>{say(locale,'全部时间','All time')}</option>
          <option value={1}>{say(locale,'近 24 小时','Last 24 hours')}</option>
          <option value={7}>{say(locale,'近 7 天','Last 7 days')}</option>
          <option value={30}>{say(locale,'近 30 天','Last 30 days')}</option>
        </select>
        <select aria-label={say(locale,'操作结果','Outcome')} value={outcome} onChange={e=>{setOutcome(e.target.value);move(0)}}>
          <option value="">{say(locale,'全部结果','All outcomes')}</option>
          {['SUCCESS','FAILURE'].map(v=><option key={v} value={v}>{displayLabel(locale,v)}</option>)}
        </select>
        <span className="result-count">{busy ? '—' : say(locale,`共 ${total} 条`,`${total} records`)}</span>
      </>} rows={items} rowKey={(entry) => entry.id} loading={busy} searchValue={(entry) => `${displayLabel(locale,entry.action)} ${displayLabel(locale,entry.resource_type)} ${displayLabel(locale,entry.outcome)} ${entry.action} ${entry.actor_name ?? ''} ${entry.actor_id ?? ''} ${entry.actor_type} ${entry.resource_type} ${entry.resource_id ?? ''} ${entry.outcome}`} searchPlaceholder={say(locale, '在本页搜索操作、操作者或资源', 'Search this page')} empty={say(locale, '没有符合条件的审计记录。', 'No audit record matches these filters.')} labels={{ sort: (label) => say(locale, `按${label}排序`, `Sort by ${label}`), columns: say(locale, '设置显示列', 'Choose columns'), actions: say(locale, '操作', 'Actions'), previous: say(locale, '上一页', 'Previous'), next: say(locale, '下一页', 'Next'), loading: c.loading }} columns={[
        { id: 'action', label: say(locale, '操作', 'Action'), width: 230, hideable: false, sortValue: (entry) => entry.action, render: (entry) => <div><strong>{displayLabel(locale, entry.action)}</strong><span className="row-detail">{displayLabel(locale,entry.resource_type)}</span></div> },
        { id: 'time', label: say(locale, '时间', 'Time'), width: 220, sortValue: (entry) => entry.created_at_ms, render: (entry) => new Date(entry.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
        { id: 'actor', label: say(locale, '操作者', 'Actor'), width: 190, sortValue: (entry) => entry.actor_name || entry.actor_id || entry.actor_type, render: (entry) => entry.actor_name && entry.actor_id ? <button className="trace-link" title={say(locale,'查看此人的操作','Filter by actor')} onClick={() => {setScope({actor:entry.actor_id,label:entry.actor_name!});move(0)}}>{entry.actor_name}</button> : entry.actor_name || (entry.actor_type === 'SYSTEM' ? say(locale, '系统', 'System') : entry.actor_id || entry.actor_type) },
        { id: 'outcome', label: say(locale, '结果', 'Outcome'), width: 115, sortValue: (entry) => entry.outcome, render: (entry) => <span className={`state ${entry.outcome === 'SUCCESS' ? 'ok' : 'audit-failed'}`}><i />{displayLabel(locale, entry.outcome)}</span> },
      ]} />
      <HistoryPager locale={locale} offset={offset} total={total} busy={busy} move={move}/>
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
function Card({ icon, title, ok, detail, locale, unknown }: { icon: React.ReactNode; unknown?: boolean; locale: Locale; title: string; ok: boolean; detail: string }) {
  return <section className={`component-tile ${unknown ? 'unknown' : ok ? 'passed' : 'warning'}`}>
    <div>{icon}<strong>{title}</strong><span>{unknown ? say(locale,'待检测','Unknown') : ok ? say(locale,'正常','OK') : say(locale,'需检查','Check')}</span></div>
    <p>{detail}</p>
  </section>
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
