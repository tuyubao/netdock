import {NodeUsage,endpoint} from './ResourceTools'
import { HistoryPager, batchSize } from './HistoryPager'
import { TrafficPanel } from './TrafficPanel'
import { FormEvent, useCallback, useEffect, useRef, useState } from 'react'
import { Activity, ArrowDown, ArrowUp, Bell, CheckCircle2, Copy, Cpu, HardDrive, KeyRound, MemoryStick, Network, Pencil, Plus, RefreshCw, RotateCcw, Server, ShieldCheck, Trash2, UserRound, X } from 'lucide-react'
import { api, invalidateReadCache } from './api'
import { DataTable, type TableAction, type TableColumn } from './DataTable'
import { displayLabel, errorText, say } from './i18n'
import { copyText } from './clipboard'
import type { Admin, AgentCertificate, AgentCommand, CreatedSubscription, Deployment, DiagnosticRun, DiagnosticTarget, EnrollmentToken, Inbound, Locale, ManagedAdmin, ManagedUser, MonitorEvent, MonitorSummary, Node, Overview, OverviewNode, OverviewUser, PolicyAction, PolicyStatus, Revision, SubscriptionToken, SystemStatus, WebhookView } from './types'

const bytes = (n: number) => n < 1024 ? `${n} B` : n < 1048576 ? `${(n / 1024).toFixed(1)} KiB` : n < 1073741824 ? `${(n / 1048576).toFixed(1)} MiB` : `${(n / 1073741824).toFixed(2)} GiB`
const rate = (bytesPerSecond: number) => { const bits = bytesPerSecond * 8; return bits < 1000 ? `${bits.toFixed(0)} bps` : bits < 1000000 ? `${(bits / 1000).toFixed(1)} Kbps` : bits < 1000000000 ? `${(bits / 1000000).toFixed(1)} Mbps` : `${(bits / 1000000000).toFixed(2)} Gbps` }
const tableLabels = (locale: Locale) => ({ sort: (label: string) => say(locale, `按${label}排序`, `Sort by ${label}`), columns: say(locale, '设置显示列', 'Choose columns'), actions: say(locale, '操作', 'Actions'), previous: say(locale, '上一页', 'Previous'), next: say(locale, '下一页', 'Next'), loading: say(locale, '加载中…', 'Loading…') })

export function OverviewPage({ locale, fail, hostID, hostName, navigate }: { navigate?: (page: "users"|"nodes"|"inbounds"|"health", id?: string) => void; hostID?: string; hostName?: string; locale: Locale; fail: (message: string) => void }) {
  const [overview, setOverview] = useState<Overview | null>(null)
  const [offline, setOffline] = useState(false)
  const [attention, setAttention] = useState(false)
  const [range, setRange] = useState(24)
  const requestRef = useRef(0)
  const pending = useRef<AbortController>()
  const [busy, setBusy] = useState(true)
  const [error, setError] = useState('')
  const load = useCallback(() => {
    pending.current?.abort()
    pending.current = new AbortController()
    const request = ++requestRef.current
    setBusy(true); setError('')
    const until = Math.floor(Date.now() / 60000) * 60000; const since = until - range * 3600000
    api.overview(since, until, pending.current.signal).then((result) => { if (request === requestRef.current) setOverview(result) })
      .catch((cause) => { if (request === requestRef.current) { const text = errorText(locale, cause); setError(text); fail(text) } })
      .finally(() => { if (request === requestRef.current) setBusy(false) })
  }, [range, fail, locale])
  useEffect(() => {
    load()
    return () => { requestRef.current++; pending.current?.abort() }
  }, [load])
  const host = overview?.management
  const memoryPercent = host?.memory_total_bytes ? host.memory_used_bytes / host.memory_total_bytes * 100 : 0
  const storagePercent = host?.storage_total_bytes ? host.storage_used_bytes / host.storage_total_bytes * 100 : 0
  const summary = overview?.summary
  const soon = Date.now() + 7 * 86400000
  const nodeRows = (overview?.nodes ?? []).filter(n => !offline || !n.online)
  const userRows = (overview?.users ?? []).filter(u => !attention || u.status !== 'ACTIVE' ||
    (u.expires_at_ms != null && u.expires_at_ms <= soon) ||
    (u.traffic_limit_bytes != null && u.traffic_limit_bytes > 0 && u.used_bytes >= u.traffic_limit_bytes * 0.9))
  const nodeColumns: TableColumn<OverviewNode>[] = [
    { id: 'node', label: say(locale, '节点', 'Node'), width: 180, hideable: false, sortValue: (item) => item.name, render: (item) => <div className="primary-cell"><i className={`status-dot ${item.online ? '' : 'bad'}`} /><strong>{item.name}</strong>{item.id === hostID && <span className="host-badge">{say(locale, '本机', 'Local')}</span>}</div> },
    { id: 'address', label: say(locale, '地址', 'Address'), width: 225, render: (item) => item.advertised_host || '—' },
    { id: 'inbounds', label: say(locale, '入站', 'Inbounds'), width: 150, sortValue: (item) => item.inbound_count, render: (item) => `${item.inbound_count} · ${item.protocols.join(' / ') || '—'}` },
    { id: 'cpu', label: 'CPU', width: 100, render: (item) => item.host?.available ? `${item.host.cpu_usage_percent.toFixed(1)}%` : '—' },
    { id: 'memory', label: say(locale, '内存', 'Memory'), width: 180, render: (item) => item.host?.available ? `${formatBytes(item.host.memory_used_bytes)} / ${formatBytes(item.host.memory_total_bytes)}` : '—' },
    { id: 'disk', label: say(locale, '磁盘', 'Disk'), width: 180, render: (item) => item.host?.available ? `${formatBytes(item.host.storage_used_bytes)} / ${formatBytes(item.host.storage_total_bytes)}` : '—' },
    { id: 'bandwidth', label: say(locale, '当前带宽', 'Bandwidth'), width: 190, render: (item) => `↑ ${rate(item.bandwidth_up_bps)}  ↓ ${rate(item.bandwidth_down_bps)}` },
    { id: 'status', label: say(locale, '状态', 'Status'), width: 110, render: (item) => <Badge locale={locale} value={item.online ? 'ONLINE' : item.agent_status || 'OFFLINE'} /> },
  ]
  const userColumns: TableColumn<OverviewUser>[] = [
    { id: 'user', label: say(locale, '用户', 'User'), width: 180, hideable: false, sortValue: (item) => item.display_name, render: (item) => <strong>{item.display_name}</strong> },
    { id: 'bandwidth', label: say(locale, '当前带宽', 'Bandwidth'), width: 190, render: (item) => `↑ ${rate(item.bandwidth_up_bps)}  ↓ ${rate(item.bandwidth_down_bps)}` },
    { id: 'usage', label: say(locale, '流量使用', 'Traffic usage'), width: 180, sortValue: item => item.used_bytes, render: (item) => `${bytes(item.used_bytes)} / ${item.traffic_limit_bytes == null ? '∞' : bytes(item.traffic_limit_bytes)}` },
    { id: 'protocol', label: say(locale, '入站类型', 'Inbound type'), width: 140, render: (item) => item.protocols.join(' / ') || '—' },
    { id: 'nodes', label: say(locale, '分配节点', 'Assigned nodes'), width: 120, render: (item) => item.node_count },
    { id: 'expiry', label: say(locale, '到期时间', 'Expires'), width: 180, sortValue: item => item.expires_at_ms ?? Number.MAX_SAFE_INTEGER, render: (item) => item.expires_at_ms ? new Date(item.expires_at_ms).toLocaleString(locale) : '—' },
    { id: 'status', label: say(locale, '状态', 'Status'), width: 110, render: (item) => <Badge locale={locale} value={item.status} /> },
  ]
  return <>
    <Header title={say(locale, '概述', 'Overview')} sub=""
      action={<div className="head-actions"><select aria-label={say(locale, '时间范围', 'Time range')} value={range} onChange={(event) => setRange(Number(event.target.value))}><option value={24}>{say(locale, '24 小时', '24 hours')}</option><option value={168}>{say(locale, '7 天', '7 days')}</option><option value={720}>{say(locale, '30 天', '30 days')}</option></select><button className="table-button" onClick={() => { invalidateReadCache('/api/v2/overview'); invalidateReadCache('/api/v1/traffic/series'); load() }} disabled={busy}><RefreshCw size={15} className={busy ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button></div>} />
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    <section className="panel overview-section overview-metrics workspace"><div className="resource-grid overview-summary">
      <CountMetric icon={<Network />} label={say(locale, '在线节点', 'Online nodes')} value={!summary ? '—' : `${summary.nodes_online} / ${summary.nodes_total}`} />
      <CountMetric icon={<UserRound />} label={say(locale, '已启用用户', 'Enabled users')} value={!summary ? '—' : `${summary.active_users}`} />
      <CountMetric icon={<Server />} label={say(locale, '入站', 'Inbounds')} value={!summary ? '—' : `${summary.inbounds}`} />
      <CountMetric icon={<Activity />} label={range === 24 ? say(locale, '24 小时流量', '24h traffic') : range === 168 ? say(locale, '7 天流量', '7d traffic') : say(locale, '30 天流量', '30d traffic')} value={!summary ? '—' : bytes(summary.traffic_bytes)} />
    </div>
      {overview && overview.nodes.length > 0 && <TrafficPanel overview={overview} locale={locale} format={bytes} hostID={hostID} openHealth={navigate && (id => navigate('health', id))} />}
      {overview && !overview.nodes.length && <section className="traffic-panel start-here"><h2>{say(locale,'连接第一台服务器','Connect your first server')}</h2><button className="primary" onClick={() => navigate?.('nodes')}>{say(locale,'添加节点','Add node')}</button></section>}
      <div className="resource-grid overview-resources" role="group" aria-label={say(locale, '本机资源', 'Console host') + ' ' + (hostName ?? '')}>
      <div className="host-heading"><h2>{say(locale,'本机资源','Console host')}</h2><span>{hostName || (host?.available && host.uptime_seconds != null ? formatUptime(host.uptime_seconds, locale) : '—')}</span></div>
      <ResourceMetric icon={<Cpu />} label="CPU" value={host?.available ? `${host.cpu_usage_percent.toFixed(1)}%` : '—'} progress={host?.cpu_usage_percent ?? 0} />
      <ResourceMetric icon={<MemoryStick />} label={say(locale, '内存', 'Memory')} value={host?.available ? `${formatBytes(host.memory_used_bytes)} / ${formatBytes(host.memory_total_bytes)}` : '—'} progress={memoryPercent} />
      <ResourceMetric icon={<HardDrive />} label={say(locale, '磁盘', 'Disk')} value={host?.available ? `${formatBytes(host.storage_used_bytes)} / ${formatBytes(host.storage_total_bytes)}` : '—'} progress={storagePercent} />
      <ResourceMetric icon={<Network />} label={say(locale, '当前带宽', 'Current bandwidth')} value={host?.available ? `↑ ${rate(host.network_up_bps)}  ↓ ${rate(host.network_down_bps)}` : '—'} progress={0} />
    </div></section>
    <section className="panel overview-section overview-table"><div className="section-title"><h2>{say(locale, '节点状态', 'Node status')}</h2><button className="text-action" onClick={() => navigate?.('nodes')}>{say(locale,'管理节点','Manage nodes')} →</button></div><DataTable toolbar={<button className="filter-toggle" aria-pressed={offline} onClick={() => setOffline(v => !v)}>{say(locale,'仅离线','Offline only')}</button>} rows={nodeRows} rowKey={(item) => item.id} columns={nodeColumns} loading={busy} searchValue={(item) => `${item.name} ${item.advertised_host ?? ''} ${item.protocols.join(' ')} ${item.agent_status} ${displayLabel(locale, item.online ? 'ONLINE' : item.agent_status || 'OFFLINE')}`} searchPlaceholder={say(locale, '搜索节点、地址、协议或状态', 'Search node, IP, protocol or status')} empty={offline ? say(locale,'没有离线节点','No offline nodes') : say(locale,'暂无节点','No nodes')} labels={tableLabels(locale)} /></section>
    <section className="panel overview-section overview-table"><div className="section-title"><h2>{say(locale, '用户状态', 'User status')}</h2><button className="text-action" onClick={() => navigate?.('users')}>{say(locale,'管理用户','Manage users')} →</button></div><DataTable toolbar={<button className="filter-toggle" title={say(locale,'非正常状态、7 天内到期或流量已用 90% 以上','Inactive, due within 7 days or at least 90% used')} aria-pressed={attention} onClick={() => setAttention(v => !v)}>{say(locale,'需关注','Needs attention')}</button>} rows={userRows} rowKey={(item) => item.id} columns={userColumns} loading={busy} searchValue={(item) => `${item.display_name} ${item.status} ${displayLabel(locale,item.status)} ${item.protocols.join(' ')}`} searchPlaceholder={say(locale, '搜索用户、协议或状态', 'Search user, protocol or status')} empty={attention ? say(locale,'没有需要关注的用户','No users need attention') : say(locale,'暂无用户','No users')} labels={tableLabels(locale)} /></section>
  </>
}

const formatBytes = (value: number) => value >= 1099511627776 ? `${(value / 1099511627776).toFixed(1)} TiB` : value >= 1073741824 ? `${(value / 1073741824).toFixed(1)} GiB` : value >= 1048576 ? `${(value / 1048576).toFixed(1)} MiB` : `${Math.round(value / 1024)} KiB`
const formatUptime = (seconds: number, locale: Locale) => { const days = Math.floor(seconds / 86400); const hours = Math.floor(seconds % 86400 / 3600); return locale === 'zh-CN' ? `${days} 天 ${hours} 小时` : `${days}d ${hours}h` }
function ResourceMetric({ icon, label, value, progress }: { icon: React.ReactNode; label: string; value: string; progress: number }) { return <section className="resource-card"><div className="resource-card-head"><span>{icon}</span><span className="resource-label">{label}</span></div><strong>{value}</strong><div className="resource-progress"><i style={{ backgroundColor: progress >= 90 ? "#d97706" : undefined, width: `${Math.min(100, Math.max(0, progress))}%` }} /></div></section> }
function CountMetric({ icon, label, value }: { icon: React.ReactNode; label: string; value: string }) { return <section className="resource-card count-card"><div className="resource-card-head"><span>{icon}</span><span className="resource-label">{label}</span></div><strong>{value}</strong></section> }

export function UsersPage({ initialInbound='',locale, node, role, fail }: { initialInbound?:string; locale: Locale; node: string; role: Admin['role']; fail: (message: string) => void }) {
  const [items, setItems] = useState<ManagedUser[]>([])
  const [policies, setPolicies] = useState<Record<string, PolicyStatus>>({})
  const [bindingFilter,setBindingFilter]=useState(initialInbound)
  const [filter, setFilter] = useState('all')
  const now = Date.now()
  const visibleUsers = items.filter(u => {
    if (bindingFilter && !u.credentials.some(c=>c.assigned && c.inbound_id===bindingFilter)) return false
    if (filter==='drift') return u.credentials.some(c=>c.assigned && c.sync_state!=='IN_SYNC')
    if (filter === 'quota') {
      const policy = policies[u.id]
      return !!policy?.traffic_limit_bytes && policy.used_bytes >= policy.traffic_limit_bytes * 0.9
    }
    if (filter === 'unassigned') return !u.credentials.some(c => c.assigned)
    if (filter === 'expiring') return !!u.expires_at_ms && u.expires_at_ms > now && u.expires_at_ms <= now + 7 * 86400000
    if (filter === 'expired') return !!u.expires_at_ms && u.expires_at_ms <= now
    if (filter === 'inactive') return u.status !== 'ACTIVE'
    return true
  })
  const [inbounds, setInbounds] = useState<Inbound[]>([])
  const [runtime, setRuntime] = useState(true)
  const [reason, setReason] = useState('')
  const [form, setForm] = useState(false)
  const [editingUser, setEditingUser] = useState<ManagedUser | null>(null)
  const [resetUser, setResetUser] = useState<ManagedUser | null>(null)
  const [rotatingUser, setRotatingUser] = useState<ManagedUser | null>(null)
  const [subscriptionUser, setSubscriptionUser] = useState<ManagedUser | null>(null)
  const [policyUser, setPolicyUser] = useState<ManagedUser | null>(null)
  const [busy, setBusy] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const canWrite = role !== 'USER'
  const assignedCredentials = (user: ManagedUser) => user.credentials.filter((credential) => credential.assigned)
  const load = useCallback(() => {
    setLoading(true); setError('')
    api.users(node)
      .then((u) => {
        setItems(u.users.map((user) => ({ ...user, credentials: user.credentials ?? [] }))); setRuntime(u.runtime_available); setReason(u.readiness_reason)
      })
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setLoading(false))
    Promise.all([api.inbounds(node), api.policies()])
      .then(([i, p]) => {
        setInbounds(i.inbounds)
        const byUser: Record<string, PolicyStatus> = {}
        for (const policy of p.policies) byUser[policy.user_id] = policy
        setPolicies(byUser)
      })
      .catch((cause) => fail(errorText(locale, cause)))
  }, [node, fail, locale])
  useEffect(load, [load])

  async function action(user: ManagedUser, name: 'suspend' | 'resume' | 'revoke' | 'rotate') {
    if (name === 'revoke' && !window.confirm(say(locale, `撤销 ${user.display_name} 的新连接权限？`, `Revoke new connections for ${user.display_name}?`))) return
    setBusy(user.id + name)
    try { await api.userAction(node, user.id, name); await load() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  async function archive(user: ManagedUser) {
    if (!window.confirm(say(locale, `删除用户 ${user.display_name}？账号将停止访问并归档。`, `Delete ${user.display_name}? Access will stop and history will be archived.`))) return
    try { await api.archiveUser(user.id); await load() } catch (cause) { fail(errorText(locale, cause)) }
  }
  const inboundByID = new Map(inbounds.map(i => [i.id, i]))
  const columns: TableColumn<ManagedUser>[] = [
    { id: 'user', label: say(locale,'用户','User'), width: 205, hideable: false, sortValue: u => u.display_name, render: u => <>
      <strong>{u.display_name}</strong>
      <span className="row-detail">{[u.username !== u.display_name && u.username, displayLabel(locale,u.role)].filter(Boolean).join(' · ')}</span>
    </> },
    { id: 'status', label: say(locale,'访问状态','Access'), width: 145, sortValue: u => u.status, render: u => <>
      <Badge locale={locale} value={u.status}/>
      <span className="row-detail">{u.login_enabled ? say(locale,'允许登录','Login enabled') : say(locale,'登录关闭','Login disabled')}</span>
    </> },
    { id: 'credentials', label: say(locale,'入站与同步','Inbounds & sync'), width: 285, render: u => assignedCredentials(u).length ? assignedCredentials(u).map(c => <div className="access-line" key={c.id}>
      <strong>{inboundByID.get(c.inbound_id)?.tag || c.inbound_id}</strong>
      <span><Badge locale={locale} value={c.sync_state}/> <Badge locale={locale} value={c.credential_verified}/></span>
    </div>) : say(locale,'未分配','Unassigned') },
    { id: 'expiry', label: say(locale,'到期时间','Expires'), width: 165, sortValue: u => u.expires_at_ms ?? Number.MAX_SAFE_INTEGER, render: u => u.expires_at_ms ? <span className={u.expires_at_ms <= now ? 'warn-text' : ''}>{new Date(u.expires_at_ms).toLocaleDateString(locale)}<span className="row-detail">{new Date(u.expires_at_ms).toLocaleTimeString(locale)}</span></span> : '—' },
    { id: 'policy', label: say(locale, '用量与策略', 'Usage & policy'), width: 215, sortValue: u => policies[u.id]?.used_bytes ?? -1, render: (user) => <PolicySummary locale={locale} policy={policies[user.id]} /> },
  ]
  const actions: TableAction<ManagedUser>[] = canWrite ? [
    { label: say(locale, '编辑账号', 'Edit account'), disabled: () => !!busy, onClick: setEditingUser },
    { label: say(locale, '重置密码', 'Reset password'), disabled: () => !!busy, onClick: setResetUser },
    { label: (user) => user.status === 'ACTIVE' ? say(locale, '暂停', 'Suspend') : say(locale, '恢复', 'Resume'), disabled: (user) => !!busy || assignedCredentials(user).length === 0, onClick: (user) => { void action(user, user.status === 'ACTIVE' ? 'suspend' : 'resume') } },
    { label: say(locale, '轮换凭据', 'Rotate credential'), disabled: (user) => !!busy || assignedCredentials(user).length === 0, onClick: setRotatingUser },
    { label: say(locale, '订阅', 'Subscription'), disabled: () => !!busy, onClick: setSubscriptionUser },
    { label: say(locale, '策略', 'Policy'), disabled: () => !!busy, onClick: setPolicyUser },
    { label: say(locale, '撤销', 'Revoke'), danger: true, disabled: (user) => !!busy || assignedCredentials(user).length === 0 || user.status === 'REVOKED', onClick: (user) => { void action(user, 'revoke') } },
    { label: say(locale, '删除用户', 'Delete user'), danger: true, disabled: (user) => !!busy || user.role === 'OWNER', onClick: (user) => { void archive(user) } },
  ] : []

  return <>
    <Header title={say(locale, '用户管理', 'User management')} sub={say(locale, '管理期望凭据状态，并查看权威运行态同步结果。操作是异步的，完成前不会标记为成功。', 'Manage desired credentials and inspect authoritative runtime synchronization. Mutations are asynchronous and never reported complete early.')}
      action={canWrite ? <button className="primary" disabled={inbounds.length === 0} title={inbounds.length === 0 ? say(locale, '请先创建入站', 'Create an inbound first') : undefined} onClick={() => setForm(true)}><Plus size={17} />{say(locale, '添加用户', 'Add user')}</button> : undefined} />
    {!canWrite && <div className="read-only-note">{say(locale, '只读角色不能创建、暂停、恢复、轮换或撤销用户。', 'A viewer cannot create, suspend, resume, rotate or revoke users.')}</div>}
    {!runtime && <div className="inline-warning">{say(locale, '暂时无法获取节点状态。', 'Authoritative runtime unavailable: ')}{reason || say(locale, '请稍后刷新。', 'no reason provided')}</div>}
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    <section className="panel"><DataTable proportional toolbar={<>
      <select aria-label={say(locale,'按入站筛选','Filter by inbound')} value={bindingFilter} onChange={e=>setBindingFilter(e.target.value)}>
        <option value="">{say(locale,'全部入站','All inbounds')}</option>
        {inbounds.map(i=><option key={i.id} value={i.id}>{i.tag}</option>)}
      </select>
      <select aria-label={say(locale,'筛选用户','Filter users')} value={filter} onChange={e => setFilter(e.target.value)}>
      <option value="all">{say(locale,'全部用户','All users')}</option>
      <option value="expiring">{say(locale,'7 天内到期','Expires in 7 days')}</option>
      <option value="quota">{say(locale,'已用 90% 以上','90% or more used')}</option>
      <option value="expired">{say(locale,'已到期','Expired')}</option>
      <option value="unassigned">{say(locale,'未分配入站','No inbound')}</option>
      <option value="inactive">{say(locale,'未启用或已暂停','Inactive')}</option>
      <option value="drift">{say(locale,'入站未同步','Out of sync')}</option>
    </select></>} rows={visibleUsers} rowKey={(user) => user.id} columns={columns} actions={actions} loading={loading} searchValue={(user) => `${user.display_name} ${user.username ?? ''} ${displayLabel(locale,user.status)} ${user.id} ${user.status} ${assignedCredentials(user).map((credential) => `${credential.protocol} ${credential.inbound_id} ${inboundByID.get(credential.inbound_id)?.tag ?? ''}`).join(' ')}`} searchPlaceholder={say(locale, '搜索用户、状态或入站', 'Search users, status or inbound')} empty={say(locale, '暂无用户。', 'No users yet.')} labels={tableLabels(locale)} /></section>
    {form && <UserForm initialInbound={bindingFilter} locale={locale} node={node} inbounds={inbounds} close={() => setForm(false)} saved={() => { setForm(false); load() }} fail={fail} />}
    {editingUser && <UserAccountForm locale={locale} node={node} inbounds={inbounds} user={editingUser} actorRole={role} close={() => setEditingUser(null)} saved={() => { setEditingUser(null); void load() }} fail={fail} />}
    {resetUser && <PasswordResetForm locale={locale} user={resetUser} close={() => setResetUser(null)} saved={() => { void load() }} fail={fail} />}
    {rotatingUser && <CredentialRotateForm locale={locale} node={node} user={rotatingUser} close={() => setRotatingUser(null)} saved={() => { setRotatingUser(null); void load() }} fail={fail} />}
    {subscriptionUser && <SubscriptionModal locale={locale} user={subscriptionUser} close={() => setSubscriptionUser(null)} fail={fail} />}
    {policyUser && <PolicyModal locale={locale} user={policyUser} close={() => setPolicyUser(null)} fail={fail} saved={load} />}
  </>
}

async function waitForUserInbounds(node: string, userID: string, inboundIDs: string[], trackedInboundIDs: string[]): Promise<void> {
  const wanted = [...inboundIDs].sort().join('\u0000')
  for (let attempt = 0; attempt < 120; attempt++) {
    invalidateReadCache(`/api/v2/nodes/${encodeURIComponent(node)}/users`)
    const result = await api.users(node)
    const user = result.users.find((item) => item.id === userID)
    if (!user) throw new Error('the updated user is unavailable')
    const assigned = (user.credentials ?? []).filter((item) => item.assigned)
    const actual = assigned.map((item) => item.inbound_id).sort().join('\u0000')
    const tracked = (user.credentials ?? []).filter((item) => trackedInboundIDs.includes(item.inbound_id))
    if (actual === wanted && tracked.length === trackedInboundIDs.length && tracked.every((item) => item.sync_state === 'IN_SYNC')) return
    if (tracked.some((item) => item.sync_state === 'ERROR' || item.sync_state === 'DRIFTED')) throw new Error('Xray credential synchronization failed')
    await new Promise((resolve) => setTimeout(resolve, 500))
  }
  throw new Error('Xray credential synchronization timed out')
}

function UserAccountForm({ locale, node, inbounds, user, actorRole, close, saved, fail }: { locale: Locale; node: string; inbounds: Inbound[]; user: ManagedUser; actorRole: Admin['role']; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const [username, setUsername] = useState(user.username || user.display_name)
  const [displayName, setDisplayName] = useState(user.display_name)
  const [accountRole, setAccountRole] = useState(user.role)
  const [expires, setExpires] = useState(user.expires_at_ms ? toLocalInput(user.expires_at_ms) : '')
  const [limitGB, setLimitGB] = useState(user.traffic_limit_bytes ? String(user.traffic_limit_bytes / 1073741824) : '')
  const originalInboundIDs = user.credentials.filter((item) => item.assigned).map((item) => item.inbound_id)
  const unresolvedRemovalIDs = user.credentials.filter((item) => !item.assigned && item.sync_state !== 'IN_SYNC').map((item) => item.inbound_id)
  const [selectedInbounds, setSelectedInbounds] = useState(() => new Set(originalInboundIDs))
  const [busy, setBusy] = useState(false); const [error, setError] = useState('')
  async function submit(event: FormEvent) { event.preventDefault(); setBusy(true); setError(''); try {
    await api.updateUserAccount(user.id, { username: username.trim(), display_name: displayName.trim(), role: accountRole })
    const expiry = user.expires_at_ms && expires === toLocalInput(user.expires_at_ms) ? user.expires_at_ms : expires ? new Date(expires).getTime() : undefined
    const limit = limitGB ? Math.round(Number(limitGB) * 1073741824) : undefined
    await api.updatePolicy(user.id, { ...(expiry ? { expires_at_ms: expiry } : { clear_expiry: true }), ...(limit ? { traffic_limit_bytes: limit } : { clear_limit: true }), expiry_action: user.expiry_action || 'NONE', quota_action: user.quota_action || 'NONE' })
    const inboundIDs = [...selectedInbounds]
    const result = await api.replaceUserInbounds(user.id, node, inboundIDs)
    await waitForUserInbounds(node, user.id, inboundIDs, [...new Set([...originalInboundIDs, ...unresolvedRemovalIDs, ...inboundIDs])])
    saved()
  } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy(false) } }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={submit}><header><h2>{say(locale, '编辑用户', 'Edit user')}</h2><button type="button" onClick={close}><X /></button></header><div className="form-stack">
    <label>{say(locale, '登录用户名', 'Login username')}<input required autoFocus value={username} onChange={event => setUsername(event.target.value)} /></label>
    <label>{say(locale, '显示名称', 'Display name')}<input required value={displayName} onChange={event => setDisplayName(event.target.value)} /></label>
    <label>{say(locale, '角色', 'Role')}<select value={accountRole} disabled={actorRole !== 'OWNER' || user.role === 'OWNER'} onChange={event => setAccountRole(event.target.value as ManagedUser['role'])}>{user.role === 'OWNER' && <option value="OWNER">{displayLabel(locale, 'OWNER')}</option>}<option value="USER">{displayLabel(locale, 'USER')}</option><option value="ADMIN">{displayLabel(locale, 'ADMIN')}</option></select></label>
    <h3 className="field-section">{say(locale,'使用限制 · 本地时间','Limits · local time')}</h3>
    <label>{say(locale, '到期时间', 'Expiration')}<input type="datetime-local" value={expires} onChange={event => setExpires(event.target.value)} /></label>
    <label>{say(locale, '流量额度（GiB）', 'Traffic quota (GiB)')}<input type="number" min="0" step="0.1" value={limitGB} onChange={event => setLimitGB(event.target.value)} /></label>
    <fieldset className="inbound-picker"><legend>{say(locale, '入站（可多选）', 'Inbounds (multiple)')}</legend>{inbounds.map((inbound) => <label key={inbound.id}><input type="checkbox" checked={selectedInbounds.has(inbound.id)} onChange={() => setSelectedInbounds((current) => { const next = new Set(current); next.has(inbound.id) ? next.delete(inbound.id) : next.add(inbound.id); return next })} /><span><strong>{inbound.tag}</strong><em>{inbound.protocol} · {inbound.listen_port}{!inbound.enabled && say(locale,' · 已禁用',' · Disabled')}</em></span></label>)}</fieldset>
    {error && <div className="form-error" role="alert">{error}</div>}
  </div><footer><button type="button" onClick={close} disabled={busy}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{busy ? say(locale, '正在保存并应用…', 'Saving & applying…') : say(locale, '保存并应用', 'Save & apply')}</button></footer></form></div>
}

function PasswordResetForm({ locale, user, close, saved, fail }: { locale: Locale; user: ManagedUser; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const [username, setUsername] = useState(user.username || user.display_name); const [password, setPassword] = useState(''); const [busy, setBusy] = useState(false); const [error, setError] = useState('')
  const finish = () => { if (password) saved(); close() }
  async function submit(event: FormEvent) { event.preventDefault(); setBusy(true); setError(''); try { const result = await api.resetUserPassword(user.id, username.trim()); setPassword(result.temporary_password) } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy(false) } }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={submit}><header><h2>{say(locale, '重置密码', 'Reset password')}</h2><button type="button" onClick={finish}><X /></button></header><div className="form-stack">{password ? <div className="secret-once"><strong>{say(locale, '临时密码仅显示一次', 'Temporary password is shown once')}</strong><div className="secret-row"><code>{password}</code><button type="button" onClick={() => void copyText(password).catch((cause) => fail(errorText(locale, cause)))}><Copy size={15}/>{say(locale, '复制', 'Copy')}</button></div></div> : <label>{say(locale, '登录用户名', 'Login username')}<input required readOnly={!!user.username} autoFocus={!user.username} value={username} onChange={event => setUsername(event.target.value)} /></label>}{error && <div className="form-error" role="alert">{error}</div>}</div><footer>{password ? <button type="button" className="primary" onClick={finish}>{say(locale, '我已保存', 'I saved it')}</button> : <><button type="button" onClick={close}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{say(locale, '生成临时密码', 'Generate temporary password')}</button></>}</footer></form></div>
}

function UserForm({ initialInbound,locale, node, inbounds, close, saved, fail }: { initialInbound?:string; locale: Locale; node: string; inbounds: Inbound[]; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const [name, setName] = useState('')
  const [username, setUsername] = useState('')
  const [bindings,setBindings]=useState<string[]>(()=>inbounds.filter(i=>i.enabled!==false && (!initialInbound || i.id===initialInbound)).slice(0,1).map(i=>i.id))
  const [expiry,setExpiry]=useState('')
  const [quota,setQuota]=useState('')
  const [stop,setStop]=useState(false)
  const [created,setCreated]=useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [temporaryPassword, setTemporaryPassword] = useState('')
  async function submit(event:FormEvent) {
    event.preventDefault()
    if (busy || created || !bindings.length) return
    const first=inbounds.find(i=>i.id===bindings[0])
    if (!first) return
    setBusy(true); setError('')
    let step=''
    try {
      const result=await api.createUser(node,{node_id:node,inbound_id:first.id,display_name:name.trim(),username:username.trim(),protocol:first.protocol})
      setCreated(result.user_id)
      setTemporaryPassword(result.temporary_password ?? '')
      if (quota || expiry) {
        step=say(locale,'账号已创建，请在策略中核实额度及期限，并检查入站分配。','Account created. Check limits and inbound assignments.')
        await api.updatePolicy(result.user_id,{
          ...(quota ? {traffic_limit_bytes:Math.round(Number(quota)*1073741824), quota_action:stop?'SUSPEND':'NONE'}:{}),
          ...(expiry ? {expires_at_ms:new Date(expiry).getTime(),expiry_action:stop?'SUSPEND':'NONE'}:{}),
        })
      }
      if (bindings.length>1) {
        step=say(locale,'账号已创建，请在编辑账号中核实其他入站是否已分配。','Account created. Verify additional assignments in Edit account.')
        await api.replaceUserInbounds(result.user_id,node,bindings)
      }
      if (!result.temporary_password) saved()
    } catch(cause) {setError(step+' '+errorText(locale,cause))} finally {setBusy(false)}
  }
  return <div className="modal-backdrop"><form className="modal" onSubmit={submit}>
    <header><h2>{say(locale,'添加用户','Add user')}</h2>{!created && <button type="button" disabled={busy} onClick={close}><X/></button>}</header>
    <div className="form-stack">
      {error && <div className="form-error" role="alert">{error}</div>}
      {created ? <>
        <strong>{username} · {say(locale,'账号已创建','Account created')}</strong>
        {temporaryPassword && <div className="secret-once"><strong>{say(locale,'临时密码仅显示一次','Temporary password is shown once')}</strong><div className="secret-row"><code>{temporaryPassword}</code><button type="button" onClick={()=>void copyText(temporaryPassword).catch(e=>fail(errorText(locale,e)))}><Copy size={15}/>{say(locale,'复制','Copy')}</button></div></div>}
        {busy && say(locale,'正在应用访问设置…','Applying access settings…')}
      </> : <fieldset disabled={busy} className="access-fields">
      <label>{say(locale, '显示名称', 'Display name')}<input required value={name} onChange={(event) => setName(event.target.value)} /></label>
      <label>{say(locale, '登录用户名', 'Login username')}<input required autoComplete="username" value={username} onChange={(event) => setUsername(event.target.value)} /></label>
      <fieldset className="inbound-picker"><legend>{say(locale,'分配入站','Assign inbounds')} · {bindings.length}</legend>
        {inbounds.map(i=><label key={i.id}><input type="checkbox" disabled={i.enabled===false} checked={bindings.includes(i.id)} onChange={()=>setBindings(ids=>ids.includes(i.id)?ids.filter(id=>id!==i.id):[...ids,i.id])}/>
          <span><strong>{i.tag}</strong><em>{i.protocol} · {i.listen_port} {i.enabled===false?say(locale,'已禁用','Disabled'):!i.advertised_port?say(locale,'无订阅端口','No public port'):''}</em></span>
        </label>)}
      </fieldset>
      <label>{say(locale,'到期时间（本地）','Expires (local)')}<input type="datetime-local" value={expiry} onChange={e=>setExpiry(e.target.value)}/></label>
      <label>{say(locale,'流量额度（GiB）','Traffic quota (GiB)')}<input type="number" min="0.1" max="8000000" step="0.1" placeholder={say(locale,'不限','Unlimited')} value={quota} onChange={e=>setQuota(e.target.value)}/></label>
      {(expiry || quota) && <label className="check"><input type="checkbox" checked={stop} onChange={e=>setStop(e.target.checked)}/>{say(locale,'到期或额度用尽时自动暂停，未勾选时仅记录','Suspend on expiry or quota exhaustion. Otherwise track only.')}</label>}
      </fieldset>}
    </div>
    <footer>{created ? <button type="button" disabled={busy} className="primary" onClick={saved}>{say(locale,'我已保存','I saved it')}</button> : <><button type="button" disabled={busy} onClick={close}>{say(locale,'取消','Cancel')}</button><button className="primary" disabled={busy||!bindings.length}>{busy?say(locale,'创建中…','Creating…'):say(locale,'创建用户','Create user')}</button></>}</footer>
  </form></div>
}

function CredentialRotateForm({ locale, node, user, close, saved, fail }: { locale: Locale; node: string; user: ManagedUser; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const [secret, setSecret] = useState(''); const [busy, setBusy] = useState(false); const [error, setError] = useState('')
  async function submit(event: FormEvent) { event.preventDefault(); setBusy(true); setError(''); try { await api.userAction(node, user.id, 'rotate', { secret }); saved() } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy(false) } }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={submit}><header><h2>{say(locale, '轮换代理凭据', 'Rotate proxy credential')}</h2><button type="button" onClick={close}><X/></button></header><div className="form-stack"><label>{say(locale, '新代理凭据', 'New proxy credential')}<input required autoFocus type="password" autoComplete="new-password" value={secret} onChange={event => setSecret(event.target.value)}/></label>{error && <div className="form-error" role="alert">{error}</div>}</div><footer><button type="button" onClick={close}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{say(locale, '确认轮换', 'Rotate')}</button></footer></form></div>
}

export function EventsPage({ locale, node: initialNode, nodes, openHealth, role, fail }: { locale: Locale; node: string; nodes: Node[]; openHealth: (id:string)=>void; role: Admin['role']; fail: (message: string) => void }) {
  const [node,setNode] = useState(initialNode)
  const [offset,move] = useState(0)
  const [events, setEvents] = useState<MonitorEvent[]>([])
  const [total, setTotal] = useState(0)
  const [summary, setSummary] = useState<MonitorSummary | null>(null)
  const [stateFilter, setStateFilter] = useState('')
  const requestID = useRef(0)
  const [severityFilter, setSeverityFilter] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState('')
  const [webhookOpen, setWebhookOpen] = useState(false)
  const canWrite = role !== 'USER'
  const load = useCallback(() => {
    const id = ++requestID.current
    setLoading(true); setError('')
    setEvents([]); setTotal(0); setSummary(null)
    Promise.all([
      api.monitorEvents({ state: stateFilter || undefined, severity: severityFilter || undefined, node: node || undefined, limit: batchSize, offset }),
      node ? null : api.monitorSummary().catch(() => null),
    ]).then(([list, sum]) => { if (id !== requestID.current) return; setEvents(list.events ?? []); setTotal(list.total); setSummary(sum) })
      .catch((cause) => { if (id !== requestID.current) return; const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => { if (id === requestID.current) setLoading(false) })
  }, [stateFilter, severityFilter, node, fail, locale, offset])
  useEffect(() => {load(); return () => {requestID.current++}}, [load])
  async function acknowledge(event: MonitorEvent) {
    if (!window.confirm(say(locale,'确认已收到这条事件？确认后仍会继续监控，故障恢复后才会标记为已解决。','Acknowledge this event? Monitoring continues until recovery.'))) return
    setBusy(event.id)
    const id = requestID.current
    try { await api.acknowledgeEvent(event.id); if (id === requestID.current) load() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  const eventText = (event: MonitorEvent) => {
    const titles: Record<string, string> = {
      'Traffic records incomplete in the last 24 hours': '近 24 小时流量统计不完整',
      'Agent certificate is revoked': '节点证书已撤销',
      'Agent heartbeat is stale or offline': '节点离线或心跳超时',
      'Runtime snapshot could not be collected': '无法采集运行状态',
      'Core process state is not observable': '无法获取代理服务状态',
      'Core process is not running': '代理服务已停止',
      'Core readiness is not satisfied': '代理服务尚未就绪',
      'Worker is unhealthy': '后台任务异常',
      'Worker is not running': '后台任务已停止',
      'Deployment requires attention': '配置发布异常',
      'Traffic accounting gap is open': '流量统计不完整',
    }
    const text = locale === 'zh-CN' ? titles[event.title] ?? event.title : event.title
    const count = event.details?.recent_gaps
    return typeof count === 'number' ? text + say(locale, `（${count} 段）`, ` (${count} intervals)`) : text
  }
  const nodeNames = new Map(nodes.map(n=>[n.id,n.name]))
  const source = (e:MonitorEvent) => String(nodeNames.get(e.node_id ?? '') || e.details?.node_name || displayLabel(locale,e.kind))
  const eventColumns: TableColumn<MonitorEvent>[] = [
    {id:'event',label:say(locale,'事件与来源','Event and source'),width:350,hideable:false,sortValue:eventText,render:e=><div>
      <strong>{eventText(e)}</strong>
      <span className="row-detail">{source(e)}</span>
    </div>},
    {id:'severity',label:say(locale,'级别','Severity'),width:110,sortValue:e=>['INFO','WARNING','CRITICAL'].indexOf(e.severity),render:e=><Badge locale={locale} value={e.severity}/>},
    {id:'state',label:say(locale,'状态','State'),width:135,sortValue:e=>e.state,render:e=><Badge locale={locale} value={e.state}/>},
    {id:'last',label:say(locale,'最近检测','Last seen'),width:190,sortValue:e=>e.last_seen_at_ms,render:e=><div>{new Date(e.last_seen_at_ms).toLocaleString(locale)}
      <span className="row-detail">{say(locale,`检测到 ${e.occurrence_count} 次`,`${e.occurrence_count} detections`)}</span></div>},
  ]
  return <>
    <Header title={say(locale, '监控事件', 'Monitor events')} sub={say(locale, '来自核心、worker、发布、流量缺口与 Agent 心跳的持久信号；按稳定 fingerprint 去重。', 'Persistent signals from the core, workers, deployments, traffic gaps and agent heartbeats, deduplicated by a stable fingerprint.')}
      action={<div className="head-actions">
        {role === 'OWNER' && <button className="table-button" onClick={() => setWebhookOpen(true)}><Bell size={15} />{say(locale, '通知设置', 'Webhook settings')}</button>}
        <button className="table-button" onClick={load} disabled={loading}><RefreshCw size={15} className={loading ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>
      </div>} />
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    <div className="monitor-tabs">
      {['','OPEN','ACKNOWLEDGED','RESOLVED'].map((state,i)=><button key={state} aria-pressed={stateFilter===state} onClick={()=>{setStateFilter(state);move(0)}}>
        {state ? displayLabel(locale,state) : say(locale,'全部事件','All events')}
        {!node && summary && <span>{[summary.open+summary.acknowledged+summary.resolved,summary.open,summary.acknowledged,summary.resolved][i]}</span>}
      </button>)}
      {!node && !!summary?.critical && <strong>{say(locale,`全站有 ${summary.critical} 条严重事件未解决`,`${summary.critical} unresolved critical events across all nodes`)}</strong>}
    </div>
    <section className="panel">
      <DataTable proportional inspect={e=><>
        <div className="record-title"><Activity size={16}/>{say(locale,'事件进展','Event timeline')}</div>
        <h2>{eventText(e)}</h2>
        <p>{source(e)} · {displayLabel(locale,e.state)}</p>
        <ol className="incident-steps">
          {[
            {time:e.first_seen_at_ms,title:say(locale,'首次发现','First detected')},
            {time:e.acknowledged_at_ms,title:say(locale,'管理员已确认','Acknowledged')},
            {time:e.last_seen_at_ms,title:say(locale,'最近检测','Last detected')},
            {time:e.resolved_at_ms,title:say(locale,'已恢复','Recovered')},
          ].filter(x=>x.time).sort((a,b)=>a.time!-b.time!).map(x=><li key={x.title}><strong>{x.title}</strong><span>{new Date(x.time!).toLocaleString(locale)}</span></li>)}
        </ol>
        {e.state!=='RESOLVED' && <p>{e.kind==='TRAFFIC_GAP' ? say(locale,'缺失时段可能影响用量统计，请检查节点上报情况。','Check node reporting. Usage may be incomplete.') : e.state==='ACKNOWLEDGED' ? say(locale,'仍在监测，恢复后自动关闭。','Monitoring continues until recovery.') : null}</p>}
        <div className="head-actions">
          {canWrite && e.state==='OPEN' && <button className="primary" disabled={!!busy} onClick={()=>void acknowledge(e)}>{say(locale,'确认收到','Acknowledge')}</button>}
          {e.node_id && nodeNames.has(e.node_id) && <button className="table-button" onClick={()=>openHealth(e.node_id!)}>{say(locale,'查看节点健康','View health')}</button>}
        </div>
      </>} toolbar={<>
        <select aria-label={say(locale,'事件来源','Event source')} value={node} onChange={e=>{setNode(e.target.value);move(0)}}>
          <option value="">{say(locale,'全部来源','All sources')}</option>
          {nodes.map(n=><option key={n.id} value={n.id}>{n.name}</option>)}
        </select>
        <select aria-label={say(locale, '事件级别', 'Severity')} value={severityFilter} onChange={(event) => {setSeverityFilter(event.target.value);move(0)}}><option value="">{say(locale, '全部级别', 'All severities')}</option><option value="CRITICAL">{displayLabel(locale, 'CRITICAL')}</option><option value="WARNING">{displayLabel(locale, 'WARNING')}</option><option value="INFO">{displayLabel(locale, 'INFO')}</option></select>
        <span className="result-count">{loading ? '—' : say(locale,`共 ${total} 条`,`${total} total`)}</span>
      </>} rows={events} rowKey={(event) => event.id} columns={eventColumns} loading={loading} searchValue={(event) => `${displayLabel(locale,event.severity)} ${displayLabel(locale,event.state)} ${event.severity} ${event.state} ${event.kind} ${event.title} ${eventText(event)} ${source(event)} ${event.resource_type} ${event.resource_id ?? ''}`} searchPlaceholder={say(locale, '在本页搜索事件或来源', 'Search this page')} empty={error ? say(locale, '事件加载失败', 'Could not load events') : !stateFilter && !severityFilter ? say(locale, '暂无事件。节点离线、证书撤销或近期流量记录缺失时，会在这里显示。', 'No events yet. Offline nodes, revoked certificates and recent traffic gaps appear here.') : say(locale, '没有符合条件的事件。', 'No event matches these filters.')} labels={tableLabels(locale)} />
      <HistoryPager locale={locale} offset={offset} total={total} busy={loading} move={move}/>
    </section>
    {webhookOpen && <WebhookModal locale={locale} close={() => setWebhookOpen(false)} fail={fail} />}
  </>
}

function WebhookModal({ locale, close, fail }: { locale: Locale; close: () => void; fail: (message: string) => void }) {
  const [view, setView] = useState<WebhookView | null>(null)
  const [url, setUrl] = useState('')
  const [secret, setSecret] = useState('')
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  useEffect(() => {
    api.webhook().then((result) => { setView(result); setUrl(result.url ?? '') })
      .catch((cause) => setError(errorText(locale, cause))).finally(() => setLoading(false))
  }, [locale])
  async function save(event: FormEvent) {
    event.preventDefault(); setBusy('save'); setError('')
    try { const next = await api.putWebhook(url.trim(), secret); setView(next); setSecret('') } catch (cause) { setError(errorText(locale, cause)) } finally { setBusy('') }
  }
  async function remove() {
    if (!window.confirm(say(locale, '删除 webhook 配置？', 'Delete the webhook configuration?'))) return
    setBusy('delete'); setError('')
    try { await api.deleteWebhook(); setView({ configured: false, enabled: false, secret_set: false }); setUrl(''); setSecret('') } catch (cause) { setError(errorText(locale, cause)) } finally { setBusy('') }
  }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={save}>
    <header><h2>{say(locale, '签名 Webhook（可选）', 'Signed webhook (optional)')}</h2><button type="button" onClick={close}><X /></button></header>
    <div className="form-stack">
      {loading ? <div className="inline-loading"><RefreshCw className="spin" size={15} />{say(locale, '加载中…', 'Loading…')}</div> : <>
        <label>URL<input required type="url" value={url} placeholder="https://hooks.example.com/netdock" onChange={(event) => setUrl(event.target.value)} /></label>
        <label>{say(locale, '签名密钥（保存后不再返回）', 'Signing secret (never returned after save)')}<input required minLength={16} maxLength={128} type="password" autoComplete="new-password" value={secret} onChange={(event) => setSecret(event.target.value)} /></label>
        {view?.configured && <p className="warn-text">{say(locale, `当前已配置（${view.enabled ? '启用' : '停用'}）；更新会替换签名密钥。`, `Currently configured (${view.enabled ? 'enabled' : 'disabled'}); updating replaces the signing secret.`)}</p>}
        {error && <div className="form-error" role="alert">{error}</div>}
      </>}
    </div>
    <footer><button type="button" onClick={close}>{say(locale, '关闭', 'Close')}</button>
      {view?.configured && <button type="button" className="danger" disabled={!!busy} onClick={() => { void remove() }}><Trash2 size={15} />{say(locale, '删除', 'Delete')}</button>}
      <button className="primary" disabled={!!busy || loading}>{busy === 'save' ? say(locale, '保存中…', 'Saving…') : say(locale, '保存 Webhook', 'Save webhook')}</button></footer>
  </form></div>
}



export function NodesPage({ openHealth,openInbounds,hostID, locale, role, selected, initialNodes = [], onSelect, onChanged, fail }: { locale: Locale; role: Admin['role']; openHealth?:(id:string)=>void;openInbounds?:(id:string)=>void;hostID?: string; selected: string; initialNodes?: Node[]; onSelect: (id: string) => void; onChanged: () => void; fail: (message: string) => void }) {
  const [nodes, setNodes] = useState<Node[]>(initialNodes)
  const [enrollments, setEnrollments] = useState<EnrollmentToken[]>([])
  const [busy, setBusy] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [form, setForm] = useState<Node | null | undefined>(undefined)
  const [usage,setUsage]=useState<Node>()
  const [enrollFor, setEnrollFor] = useState<Node | null>(null)
  const [notice, setNotice] = useState('')
  const canIdentity = role === 'OWNER'
  const canOperate = role !== 'USER'
  const load = useCallback(() => {
    setLoading(true); setError('')
    api.controlNodes().then((result) => {
      setNodes(result.nodes)
    }).catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setLoading(false))
  }, [selected, onSelect, canIdentity, fail, locale])
  useEffect(load, [load])
  useEffect(() => {
    if (!notice) return
    const timer = window.setTimeout(() => setNotice(''), 5000)
    return () => window.clearTimeout(timer)
  }, [notice])

  async function remove(node: Node) {
    if (!window.confirm(say(locale, `删除节点 ${node.name}？`, `Delete node ${node.name}?`))) return
    setBusy(node.id)
    try { await api.deleteControlNode(node.id); onChanged(); load() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  async function operate(node: Node, kind: 'reconcile' | 'restart') {
    if (kind === 'reconcile' && !window.confirm(say(locale, `将后台用户状态同步到 ${node.name} 的 Xray，确定继续？`, `Synchronize console users to Xray on ${node.name}?`))) return
    if (kind === 'restart' && !window.confirm(say(locale, `重启 ${node.name} 的 Xray 会中断当前连接，确定继续？`, `Restarting Xray on ${node.name} will interrupt active connections. Continue?`))) return
    setBusy(node.id + kind); setNotice('')
    try {
      kind === 'reconcile' ? await api.remoteReconcile(node.id) : await api.remoteRestart(node.id)
      setNotice(say(locale, `已向 ${node.name} 提交${kind === "restart" ? "重启" : "用户同步"}请求，请稍后查看服务健康。`, `Request sent to ${node.name}. Check service health shortly.`))
      load()
    } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  async function enroll(node: Node) {
    onSelect(node.id); setEnrollFor(node); setEnrollments([])
    try { const result = await api.enrollmentTokens(node.id); setEnrollments(result.enrollments) } catch (cause) { fail(errorText(locale, cause)) }
  }
  const [filter, setFilter] = useState('all')
  const visibleNodes = nodes.filter(n => filter === 'all' || (filter === 'pending'
    ? n.observed_generation !== n.desired_generation
    : filter === 'online' ? n.agent_status === 'ONLINE' : n.agent_status !== 'ONLINE'))
  const columns: TableColumn<Node>[] = [
    { id: 'node', label: say(locale, '节点', 'Node'), width: 300, minWidth: 220, hideable: false, sortValue: (node) => node.name, render: (node) => <div><button className="node-select-button" aria-label={say(locale, `选择节点 ${node.name}`, `Select node ${node.name}`)} aria-pressed={node.id === selected} onClick={() => onSelect(node.id)}><strong>{node.name}</strong></button>
      <span className="row-detail">{[node.id === hostID && say(locale,'控制台主机','Console host'),node.agent_version && 'Agent ' + node.agent_version].filter(Boolean).join(' · ')}</span></div> },
    { id: 'endpoint', label: say(locale, '连接地址', 'Public endpoint'), width: 250, sortValue: (node) => node.advertised_host ?? '', render: (node) => node.advertised_host || '—' },
    { id: 'agent', label: say(locale, '连接状态', 'Connection'), width: 170, sortValue: (node) => node.agent_status ?? '', render: (node) => <Badge locale={locale} value={node.agent_status || 'UNKNOWN'} /> },
    { id: 'generation', label: say(locale, '配置版本', 'Version'), width: 160, sortValue: (node) => node.desired_generation, render: (node) => node.desired_generation === node.observed_generation ? `v${node.observed_generation}` : say(locale, `v${node.observed_generation} → v${node.desired_generation} · 待同步`, `v${node.observed_generation} → v${node.desired_generation} · Pending`) },
    {id:'usage',label:say(locale,'快捷操作','Manage'),width:256,render:n=><div className="row-links">
      {openHealth && <button className="trace-link" onClick={()=>openHealth(n.id)}>{say(locale,'健康','Health')}</button>}
      {openInbounds && <button className="trace-link" onClick={()=>openInbounds(n.id)}>{say(locale,'查看入站','Inbounds')}</button>}
      <button className="trace-link" onClick={()=>setUsage(n)}>{say(locale,'流量排行','Top users')}</button>
    </div>},
    { id: 'heartbeat', label: say(locale, '最后在线', 'Last heartbeat'), width: 220, sortValue: (node) => node.last_seen_at_ms ?? 0, render: (node) => node.last_seen_at_ms ? new Date(node.last_seen_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') : '—' },
  ]
  const actions: TableAction<Node>[] = [
    ...(canOperate ? [
      { label: say(locale, '同步用户', 'Sync users'), disabled: () => !!busy, onClick: (node: Node) => { void operate(node, 'reconcile') } },
      { label: say(locale, '重启 Xray', 'Restart Xray'), disabled: () => !!busy, onClick: (node: Node) => { void operate(node, 'restart') } },
    ] : []),
    ...(canIdentity ? [
      { label: say(locale, '编辑', 'Edit'), disabled: () => !!busy, onClick: (node: Node) => setForm(node) },
      { label: say(locale, '注册 Agent', 'Enroll agent'), disabled: () => !!busy, onClick: (node: Node) => { void enroll(node) } },
      { label: say(locale, '删除', 'Delete'), danger: true, disabled: () => !!busy, onClick: (node: Node) => { void remove(node) } },
    ] : []),
  ]
  return <>
    <Header title={say(locale, '节点管理', 'Nodes & Agents')} sub={say(locale, '节点身份、连接状态、证书、命令与流量完整性。所有资源显示明确的节点范围。', 'Node identity, Agent heartbeat, certificates, commands and traffic integrity. Every resource is explicitly node-scoped.')}
      action={<div className="head-actions"><button className="table-button" onClick={load} disabled={loading}><RefreshCw size={15} className={loading ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>{canIdentity && <button className="primary" onClick={() => setForm(null)}><Plus size={16} />{say(locale, '添加节点', 'Add node')}</button>}</div>} />
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    {notice && <div className="operation-toast" role="status" aria-live="polite"><CheckCircle2 size={18} />{notice}</div>}
    <section className="panel"><DataTable proportional toolbar={<select aria-label={say(locale,'筛选节点','Filter nodes')} value={filter} onChange={e => setFilter(e.target.value)}>
      <option value="all">{say(locale,'全部节点','All nodes')}</option>
      <option value="online">{say(locale,'在线','Online')}</option>
      <option value="other">{say(locale,'离线或未知','Offline or unknown')}</option>
      <option value="pending">{say(locale,'配置待同步','Pending configuration')}</option>
    </select>} rows={visibleNodes} rowKey={(node) => node.id} columns={columns} actions={actions} loading={loading} searchValue={(node) => `${node.name} ${node.id} ${node.advertised_host ?? ''} ${node.agent_status ?? ''} ${displayLabel(locale,node.agent_status || 'UNKNOWN')}`} searchPlaceholder={say(locale, '搜索节点、地址或状态', 'Search nodes, address or status')} empty={say(locale, '暂无节点。', 'No nodes yet.')} labels={tableLabels(locale)} /></section>
    {form !== undefined && <NodeForm locale={locale} value={form} close={() => setForm(undefined)} saved={() => { setForm(undefined); onChanged(); load() }} fail={fail} />}
    {usage && <NodeUsage node={usage} close={()=>setUsage(undefined)} locale={locale} format={bytes}/>}
    {enrollFor && <EnrollmentModal locale={locale} node={enrollFor} tokens={enrollFor.id === selected ? enrollments : []} close={() => setEnrollFor(null)} changed={load} fail={fail} />}
  </>
}

function NodeForm({ locale, value, close, saved, fail }: { locale: Locale; value: Node | null; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const [name, setName] = useState(value?.name ?? '')
  const [host, setHost] = useState(value?.advertised_host ?? '')
  const [routes,setRoutes]=useState<Inbound[]>()
  useEffect(()=>{
    if (!value) return
    let active=true
    api.inbounds(value.id).then(r=>{if(active)setRoutes(r.inbounds)}).catch(()=>{if(active)setRoutes(undefined)})
    return ()=>{active=false}
  },[value])
  const [busy, setBusy] = useState(false)
  async function submit(event: FormEvent) {
    event.preventDefault()
    const address = host.trim()
    if (value?.advertised_host && !address) {
      fail(say(locale, '请填写连接地址', 'Enter a connection address'))
      return
    }
    const changed = address !== (value?.advertised_host ?? '')
    if (value && changed && !window.confirm(say(locale, `将 ${value.name} 的连接地址从 ${value.advertised_host || '未设置'} 改为 ${address || '未设置'}？用户更新订阅后可能无法连接。`, `Change the endpoint for ${value.name} to ${address || '(empty)'}? Clients may lose access after refreshing subscriptions.`))) return
    setBusy(true)
    try {
      if (value) await api.updateControlNode(value.id, { name: name.trim(), ...(changed ? { advertised_host: address } : {}) })
      else await api.createControlNode(name.trim(), address)
      saved()
    } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy(false) }
  }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={submit}>
    <header><h2>{value ? say(locale, '编辑节点', 'Edit node') : say(locale, '添加节点', 'Add node')}</h2><button type="button" onClick={close}><X /></button></header>
    <div className="form-stack">
      <label>{say(locale, '节点名称', 'Node name')}<input required value={name} onChange={(event) => setName(event.target.value)} /></label>
      <h3 className="field-section">{say(locale,'订阅与连接','Subscriptions and connectivity')}</h3>
      <label>{say(locale, '客户端连接地址', 'Client endpoint')}<input required={!!value?.advertised_host} pattern="[^/\s?#@]+" value={host} onChange={(event) => setHost(event.target.value)} placeholder="edge.example.com" /></label>
      {value?.advertised_host && value.advertised_host !== host.trim() && <div className="inline-warning">{value.advertised_host} → {host.trim() || '—'}</div>}
      {routes && <div className="connection-preview">
        <strong>{say(locale,'启用中的入站 · 修改后订阅地址','Enabled inbounds · proposed endpoints')}</strong>
        {!routes.some(i=>i.enabled) && say(locale,'暂无启用的入站','No enabled inbound')}
        {routes.filter(i=>i.enabled).map(i=><span key={i.id}>{i.tag}　{endpoint(host.trim(),i.advertised_port)||say(locale,'地址不完整，订阅中不显示','Incomplete endpoint, omitted')}</span>)}
      </div>}
      <p className="endpoint-note">{say(locale, '只填域名或 IP，供订阅和连接诊断使用。修改前请确认解析、端口和证书可用。这里不会更改控制台网址或自动申请证书。', 'Enter a domain or IP for subscriptions and diagnostics. Verify DNS, port and TLS first. This does not change the console URL or issue certificates.')}</p>
    </div>
    <footer><button type="button" onClick={close}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{busy ? say(locale, '保存中…', 'Saving…') : say(locale, '保存', 'Save')}</button></footer>
  </form></div>
}

function EnrollmentModal({ locale, node, tokens, close, changed, fail }: { locale: Locale; node: Node; tokens: EnrollmentToken[]; close: () => void; changed: () => void; fail: (message: string) => void }) {
  const [label, setLabel] = useState('')
  const [ttl, setTtl] = useState(3600)
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState('')
  const [items, setItems] = useState<EnrollmentToken[]>(tokens)
  const load = useCallback(() => { api.enrollmentTokens(node.id).then((result) => setItems(result.enrollments)).catch((cause) => fail(errorText(locale, cause))) }, [node.id, fail, locale])
  useEffect(() => { if (items.length === 0) load() }, [load, items.length])
  async function create() {
    setBusy('create'); setToken('')
    try { const result = await api.createEnrollmentToken(node.id, label.trim(), ttl); setToken(result.token); setLabel(''); load(); changed() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  async function revoke(token: EnrollmentToken) {
    if (!window.confirm(say(locale, '撤销该一次性注册 token？', 'Revoke this one-time enrollment token?'))) return
    setBusy(token.id)
    try { await api.revokeEnrollmentToken(node.id, token.id); load() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  async function copy(value: string) {
    try { await copyText(value) } catch { fail(say(locale, '无法写入剪贴板，请手动复制。', 'Clipboard access failed; copy manually.')) }
  }
  return <div className="modal-backdrop"><div className="modal wide">
    <header><h2>{say(locale, 'Agent 注册', 'Agent enrollment')} · {node.name}</h2><button type="button" onClick={close}><X /></button></header>
    <div className="modal-body">
      <div className="secret-row"><code>{node.id}</code>
        <button className="table-button" onClick={() => void copy(node.id)}><Copy size={15} />{say(locale, '复制节点 ID', 'Copy node ID')}</button>
      </div>
      <div className="subscription-create">
        <label>{say(locale, '标签', 'Label')}<input value={label} maxLength={128} onChange={(event) => setLabel(event.target.value)} /></label>
        <label>{say(locale, '有效时长（秒）', 'TTL (seconds)')}<input type="number" min="60" max="86400" value={ttl} onChange={(event) => setTtl(Number(event.target.value))} /></label>
        <button className="primary" disabled={!!busy} onClick={() => { void create() }}><KeyRound size={16} />{busy === 'create' ? say(locale, '生成中…', 'Issuing…') : say(locale, '生成 token', 'Issue token')}</button>
      </div>
      {token && <div className="secret-once"><strong>{say(locale, '一次性注册令牌（请立即保存）', 'One-time enrollment token (save it now)')}</strong>
        <div className="secret-row"><code>{token}</code><button onClick={() => { void copy(token) }}><Copy size={15} />{say(locale, '复制', 'Copy')}</button></div></div>}
      <div className="subscription-toolbar"><span>{say(locale, '注册记录', 'Enrollment token history')}</span><button className="table-button" onClick={load}>{say(locale, '刷新', 'Refresh')}</button></div>
      <DataTable rows={items} rowKey={(item) => item.id} searchValue={(item) => `${item.label ?? ''} ${item.id} ${item.revoked_at_ms ? 'REVOKED' : item.used_at_ms ? 'USED' : 'ACTIVE'}`} searchPlaceholder={say(locale, '搜索注册 token', 'Search enrollment tokens')} empty={say(locale, '暂无注册 token。', 'No enrollment token.')} labels={tableLabels(locale)} actions={[{ label: say(locale, '撤销', 'Revoke'), danger: true, disabled: (item) => !!item.used_at_ms || !!item.revoked_at_ms, onClick: (item) => { void revoke(item) } }]} columns={[
        { id: 'label', label: say(locale, '标签', 'Label'), width: 260, hideable: false, sortValue: (item) => item.label ?? '', render: (item) => <strong>{item.label || '—'}</strong> },
        { id: 'status', label: say(locale, '状态', 'Status'), width: 170, render: (item) => <Badge locale={locale} value={item.revoked_at_ms ? 'REVOKED' : item.used_at_ms ? 'USED' : item.expires_at_ms <= Date.now() ? 'EXPIRED' : 'ACTIVE'} /> },
        { id: 'expires', label: say(locale, '到期', 'Expires'), width: 230, sortValue: (item) => item.expires_at_ms, render: (item) => new Date(item.expires_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
      ]} />
    </div>
    <footer><button type="button" onClick={close}>{say(locale, '关闭', 'Close')}</button></footer>
  </div></div>
}

export function DiagnosticsPage({ locale, node, role, remote, fail }: { locale: Locale; node: string; role: Admin['role']; remote: boolean; fail: (message: string) => void }) {
  const canRun = role !== 'USER'
  const [targets, setTargets] = useState<DiagnosticTarget[]>([])
  const [history, setHistory] = useState<DiagnosticRun[]>([])
  const [selectedNode, setSelectedNode] = useState(node)
  const [selectedInbound, setSelectedInbound] = useState('')
  const [kind, setKind] = useState('DNS_RESOLVE')
  const [run, setRun] = useState<DiagnosticRun | null>(null)
  const [accepted, setAccepted] = useState('')
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const load = useCallback(() => {
    setLoading(true); setError('')
    Promise.all([api.diagnosticTargets(), api.diagnostics(node)])
      .then(([targetResult, historyResult]) => {
        setTargets(targetResult.targets)
        setHistory(historyResult.diagnostics)
        setSelectedNode((current) => current || targetResult.targets.find((item) => item.node_id)?.node_id || '')
      })
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setLoading(false))
  }, [node, fail, locale])
  useEffect(load, [load])
  const nodes = Array.from(new Map(targets.map((item) => [item.node_id, item])).values())
  const inbounds = targets.filter((item) => item.node_id === selectedNode && item.inbound_id)
  const needsInbound = ['TCP_CONNECT', 'TLS_HANDSHAKE', 'PROTOCOL_CANARY'].includes(kind)
  async function submit(event: FormEvent) {
    event.preventDefault()
    if (!selectedNode || (needsInbound && !selectedInbound)) return
    setBusy(true); setError(''); setAccepted('')
    try {
      if (remote) {
        const result = await api.remoteDiagnostic(selectedNode, kind, needsInbound ? selectedInbound : '')
        setRun(null)
        setAccepted(say(locale, `远程诊断已接受：${result.state} · command ${result.command_id}`, `Remote diagnostic accepted: ${result.state} · command ${result.command_id}`))
      } else {
        const result = await api.runDiagnostic(kind, selectedNode, needsInbound ? selectedInbound : undefined)
        setRun(result)
      }
      await load()
    } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy(false) }
  }
  return <>
    <Header title={say(locale, '网络诊断', 'Network diagnostics')} sub={say(locale, '仅执行固定动作；目标来自受控节点/入站配置。超时 10 秒，有并发上限，结果与审计不含凭据。', 'Fixed actions only. Targets come from controlled node/inbound configuration. Ten-second timeout, bounded concurrency, credential-free results and audits.')} action={<button className="table-button" onClick={load} disabled={loading}><RefreshCw size={15} className={loading ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>} />
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    {accepted && <div className="save-note">{accepted}</div>}
    <section className="panel diagnostic-form-panel">
      <form className="diagnostic-form" onSubmit={submit}>
        <label>{say(locale, '节点', 'Node')}<select value={selectedNode} onChange={(event) => { setSelectedNode(event.target.value); setSelectedInbound('') }}>{nodes.map((item) => <option key={item.node_id} value={item.node_id}>{item.node_name} · {item.advertised_host || say(locale, '未发布', 'unpublished')}</option>)}</select></label>
        <label>{say(locale, '动作', 'Action')}<select value={kind} onChange={(event) => setKind(event.target.value)}><option value="DNS_RESOLVE">{displayLabel(locale, 'DNS_RESOLVE')}</option><option value="TCP_CONNECT">{displayLabel(locale, 'TCP_CONNECT')}</option><option value="TLS_HANDSHAKE">{displayLabel(locale, 'TLS_HANDSHAKE')}</option><option value="XRAY_API_PROBE">{displayLabel(locale, 'XRAY_API_PROBE')}</option><option value="PROTOCOL_CANARY">{displayLabel(locale, 'PROTOCOL_CANARY')}</option></select></label>
        <label>{say(locale, '入站', 'Inbound')}<select value={selectedInbound} disabled={!needsInbound} onChange={(event) => setSelectedInbound(event.target.value)}><option value="">{needsInbound ? say(locale, '请选择', 'Select') : say(locale, '不需要', 'Not required')}</option>{inbounds.map((item) => <option key={item.inbound_id} value={item.inbound_id}>{item.inbound_tag} · {item.advertised_host}:{item.advertised_port}</option>)}</select></label>
        <button className="primary" disabled={!canRun || busy || !selectedNode || (needsInbound && !selectedInbound)}>{busy ? <RefreshCw className="spin" size={15} /> : <Activity size={15} />}{say(locale, '运行诊断', 'Run diagnostic')}</button>
      </form>
      {!canRun && <div className="read-only-note inline">{say(locale, '只读角色可以查看目标与历史，不能运行诊断。', 'A viewer can inspect targets and history but cannot run diagnostics.')}</div>}
    </section>
    {run && <section className="panel">
      <div className="section-title"><h2>{say(locale, '本次结果', 'Latest result')}</h2><Badge locale={locale} value={run.state} /></div>
      <div className="diagnostic-results">{run.results.map((result) => <div key={result.name} className={result.ok ? 'diag-ok' : 'diag-bad'}>
        <span className={`status-dot ${result.ok ? '' : 'bad'}`} />
        <strong>{result.name}</strong>
        <span>{result.ok ? say(locale, '通过', 'Passed') : result.code || say(locale, '失败', 'Failed')}</span>
        <span>{result.duration_ms} ms</span>
        <p>{result.detail}</p>
      </div>)}</div>
    </section>}
    <section className="panel">
      <div className="section-title"><h2>{say(locale, '诊断历史', 'Diagnostic history')}</h2></div>
      <DataTable rows={history} rowKey={(item) => item.id} loading={loading} searchValue={(item) => `${item.kind} ${item.state} ${item.error_code ?? ''}`} searchPlaceholder={say(locale, '搜索诊断类型或状态', 'Search diagnostic kind or state')} empty={say(locale, '暂无诊断记录。', 'No diagnostic run yet.')} labels={tableLabels(locale)} columns={[
        { id: 'time', label: say(locale, '时间', 'Time'), width: 210, sortValue: (item) => item.started_at_ms, render: (item) => new Date(item.started_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
        { id: 'kind', label: 'Kind', width: 190, sortValue: (item) => item.kind, render: (item) => item.kind },
        { id: 'state', label: say(locale, '状态', 'State'), width: 150, sortValue: (item) => item.state, render: (item) => <Badge locale={locale} value={item.state} /> },
        { id: 'duration', label: say(locale, '耗时', 'Duration'), width: 130, sortValue: (item) => item.finished_at_ms - item.started_at_ms, render: (item) => `${item.finished_at_ms - item.started_at_ms} ms` },
        { id: 'error', label: say(locale, '错误', 'Error'), width: 180, sortValue: (item) => item.error_code ?? '', render: (item) => item.error_code || '—' },
      ]} />
    </section>
  </>
}

export function RevisionPanel({ locale, node, role, agentManaged, fail }: { locale: Locale; node: string; role: Admin['role']; agentManaged: boolean; fail: (message: string) => void }) {
  const [items, setItems] = useState<Revision[]>([])
  const [deployments, setDeployments] = useState<Deployment[]>([])
  const [busy, setBusy] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [result, setResult] = useState('')
  const canWrite = role !== 'USER'
  const load = useCallback(() => {
    if (!node) { setLoading(false); return }
    setLoading(true); setError('')
    Promise.all([api.revisions(node), api.deployments(node)])
      .then(([r, d]) => { setItems(r.revisions); setDeployments(d.deployments) })
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setLoading(false))
  }, [node, fail, locale])
  useEffect(load, [load])
  const active = items.find((revision) => revision.state === 'ACTIVE')

  async function deploy() {
    if (!window.confirm(say(locale, '发布当前配置？系统将校验配置、重启 Xray 并检查服务，现有连接可能中断。', 'Publish the current desired state? This validates the configuration, restarts Xray in a controlled way and runs health checks.'))) return
    setBusy('deploy'); setResult('')
    try {
      if (agentManaged) {
        const accepted = await api.remoteDeploy(node, active?.content_sha256 ?? '')
        setResult(say(locale, `已接受远程发布：${accepted.state} · command ${accepted.command_id}`, `Remote deployment accepted: ${accepted.state} · command ${accepted.command_id}`))
      } else {
        const deployment = await api.deploy(node, active?.content_sha256 ?? '')
        setResult(say(locale, `发布结果：${deployment.state}`, `Deployment result: ${deployment.state}`))
      }
      load()
    } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }

  async function rollback(revision: Revision) {
    if (!window.confirm(say(locale, `恢复到版本 ${revision.generation}？重新发布时可能中断现有连接。`, `Roll back to generation ${revision.generation}? This creates a new controlled deployment.`))) return
    setBusy(revision.id); setResult('')
    try {
      if (agentManaged) {
        const accepted = await api.remoteRollback(node, revision.id, active?.content_sha256 ?? '')
        setResult(say(locale, `已接受远程回滚：${accepted.state} · command ${accepted.command_id}`, `Remote rollback accepted: ${accepted.state} · command ${accepted.command_id}`))
      } else {
        const deployment = await api.rollback(node, revision.id, active?.content_sha256 ?? '')
        setResult(say(locale, `回滚结果：${deployment.state}`, `Rollback result: ${deployment.state}`))
      }
      load()
    } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }

  return <>
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    <section className="panel">
      <div className="section-title">
        <h2>{say(locale, '配置版本', 'Configuration revisions')}</h2>
        {canWrite && <div className="head-actions"><button className="table-button" onClick={load} disabled={!!busy}><RefreshCw size={15} className={busy === 'load' ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>
          <button className="primary" disabled={!!busy || !node} onClick={() => { void deploy() }}>{busy === 'deploy' ? <RefreshCw className="spin" size={16} /> : <RotateCcw size={16} />}{say(locale, '发布', 'Publish')}</button></div>}
      </div>
      {result && <div className="save-note">{result}</div>}
      <DataTable rows={items} rowKey={(item) => item.id} loading={loading} searchValue={(item) => `${item.generation} ${item.kind} ${item.state} ${item.content_sha256}`} searchPlaceholder={say(locale, '搜索版本、类型或状态', 'Search generation, kind or state')} empty={say(locale, '暂无 Revision。', 'No revisions yet.')} labels={tableLabels(locale)} actions={canWrite ? [{ label: say(locale, '回滚', 'Rollback'), disabled: (item) => !!busy || item.kind !== 'RELEASE' || item.state === 'ACTIVE', onClick: (item) => { void rollback(item) } }] : []} columns={[
        { id: 'generation', label: say(locale, '配置版本', 'Version'), width: 190, hideable: false, sortValue: (item) => item.generation, render: (item) => <strong>#{item.generation}</strong> },
        { id: 'kind', label: say(locale, '类型', 'Kind'), width: 140, sortValue: (item) => item.kind, render: (item) => item.kind },
        { id: 'state', label: say(locale, '状态', 'State'), width: 150, sortValue: (item) => item.state, render: (item) => <Badge locale={locale} value={item.state} /> },
        { id: 'sha', label: 'SHA-256', width: 210, render: (item) => <span className="mono">{item.content_sha256.slice(0, 16)}…</span> },
        { id: 'created', label: say(locale, '创建时间', 'Created'), width: 210, sortValue: (item) => item.created_at_ms, render: (item) => new Date(item.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
      ]} />
    </section>
    <section className="panel">
      <div className="section-title"><h2>{say(locale, '发布记录', 'Deployments')}</h2></div>
      <DataTable rows={deployments} rowKey={(item) => item.id} loading={loading} searchValue={(item) => `${item.id} ${item.candidate_revision_id} ${item.state} ${item.error_code ?? ''}`} searchPlaceholder={say(locale, '搜索发布记录或状态', 'Search deployments or state')} empty={say(locale, '暂无发布记录。', 'No deployments yet.')} labels={tableLabels(locale)} columns={[
        { id: 'id', label: 'ID', width: 240, hideable: false, sortValue: (item) => item.id, render: (item) => <span className="mono">{item.id}</span> },
        { id: 'revision', label: 'Revision', width: 240, render: (item) => <span className="mono">{item.candidate_revision_id}</span> },
        { id: 'state', label: say(locale, '状态', 'State'), width: 150, sortValue: (item) => item.state, render: (item) => <Badge locale={locale} value={item.state} /> },
        { id: 'started', label: say(locale, '开始时间', 'Started'), width: 210, sortValue: (item) => item.started_at_ms, render: (item) => new Date(item.started_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
        { id: 'error', label: say(locale, '错误码', 'Error code'), width: 170, sortValue: (item) => item.error_code ?? '', render: (item) => item.error_code || '—' },
      ]} />
    </section>
  </>
}

export function AdminsPage({ locale, current, fail }: { locale: Locale; current: Admin; fail: (message: string) => void }) {
  const [items, setItems] = useState<ManagedAdmin[]>([])
  const [form, setForm] = useState(false)
  const [editing, setEditing] = useState<ManagedAdmin | null>(null)
  const [subscriptionUser, setSubscriptionUser] = useState<ManagedUser | null>(null)
  const [policyUser, setPolicyUser] = useState<ManagedUser | null>(null)
  const [policies, setPolicies] = useState<Record<string, PolicyStatus>>({})
  const [busy, setBusy] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const load = useCallback(() => {
    setLoading(true); setError('')
    api.admins().then((result) => setItems(result.admins))
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setLoading(false))
  }, [fail, locale])
  useEffect(() => { void load() }, [load])

  async function remove(admin: ManagedAdmin) {
    if (!window.confirm(say(locale, `删除管理员 ${admin.username}？`, `Delete administrator ${admin.username}?`))) return
    setBusy(admin.id)
    try { await api.deleteAdmin(admin.id); await load() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }

  return <>
    <Header title={say(locale, '管理员与角色', 'Administrators & roles')} sub={say(locale, 'OWNER 管理账户；角色变更立即作用于现有会话。', 'OWNER-managed accounts; role changes apply to active sessions immediately.')}
      action={<button className="primary" onClick={() => setForm(true)}><Plus size={17} />{say(locale, '添加管理员', 'Add administrator')}</button>} />
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    <section className="panel">
      <DataTable rows={items} rowKey={(admin) => admin.id} loading={loading} searchValue={(admin) => `${admin.username} ${admin.id} ${admin.role} ${admin.disabled ? 'DISABLED' : 'ACTIVE'}`} searchPlaceholder={say(locale, '搜索管理员、角色或状态', 'Search administrators, role or state')} empty={say(locale, '暂无管理员。', 'No administrators.')} labels={tableLabels(locale)} actions={[
        { label: say(locale, '编辑', 'Edit'), disabled: (admin) => !!busy || admin.id === current.id, onClick: (admin) => setEditing(admin) },
        { label: say(locale, '删除', 'Delete'), danger: true, disabled: (admin) => !!busy || admin.id === current.id, onClick: (admin) => { void remove(admin) } },
      ]} columns={[
        { id: 'admin', label: say(locale, '管理员', 'Administrator'), width: 280, hideable: false, sortValue: (admin) => admin.username, render: (admin) => <strong>{admin.username}</strong> },
        { id: 'role', label: say(locale, '角色', 'Role'), width: 180, sortValue: (admin) => admin.role, render: (admin) => <span className={`role-chip role-${admin.role.toLowerCase()}`}>{admin.role}</span> },
        { id: 'status', label: say(locale, '状态', 'Status'), width: 150, sortValue: (admin) => admin.disabled ? 'DISABLED' : 'ACTIVE', render: (admin) => <Badge locale={locale} value={admin.disabled ? 'DISABLED' : 'ACTIVE'} /> },
        { id: 'created', label: say(locale, '创建时间', 'Created'), width: 220, sortValue: (admin) => admin.created_at_ms, render: (admin) => new Date(admin.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
      ]} />
    </section>
    {form && <AdminForm locale={locale} close={() => setForm(false)} saved={() => { setForm(false); load() }} fail={fail} />}
    {editing && <AdminRoleForm locale={locale} admin={editing} close={() => setEditing(null)} saved={() => { setEditing(null); void load() }} fail={fail} />}
  </>
}

function AdminRoleForm({ locale, admin, close, saved, fail }: { locale: Locale; admin: ManagedAdmin; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const [role, setRole] = useState(admin.role)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function submit(event: FormEvent) {
    event.preventDefault()
    if (role === admin.role) { close(); return }
    setBusy(true); setError('')
    try { await api.updateAdminRole(admin.id, role); saved() } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy(false) }
  }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={submit}>
    <header><h2>{say(locale, '编辑管理员', 'Edit administrator')}</h2><button type="button" onClick={close}><X /></button></header>
    <div className="form-stack">
      <label>{say(locale, '管理员', 'Administrator')}<input value={admin.username} disabled /></label>
      <label>{say(locale, '角色', 'Role')}<select value={role} onChange={(event) => setRole(event.target.value as ManagedAdmin['role'])}><option>OWNER</option><option>ADMIN</option><option>VIEWER</option></select></label>
      {error && <div className="form-error" role="alert">{error}</div>}
    </div>
    <footer><button type="button" onClick={close}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{busy ? say(locale, '保存中…', 'Saving…') : say(locale, '保存', 'Save')}</button></footer>
  </form></div>
}

function AdminForm({ locale, close, saved, fail }: { locale: Locale; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [role, setRole] = useState('ADMIN')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function submit(event: FormEvent) {
    event.preventDefault()
    setBusy(true); setError('')
    try { await api.createAdmin({ username: username.trim(), password, role }); saved() } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy(false) }
  }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={submit}>
    <header><h2>{say(locale, '添加管理员', 'Add administrator')}</h2><button type="button" onClick={close}><X /></button></header>
    <div className="form-stack">
      <label>Username<input required autoComplete="off" value={username} onChange={(event) => setUsername(event.target.value)} /></label>
      <label>Password<input required minLength={12} type="password" autoComplete="new-password" value={password} onChange={(event) => setPassword(event.target.value)} /></label>
      <label>Role<select value={role} onChange={(event) => setRole(event.target.value)}><option>ADMIN</option><option>VIEWER</option><option>OWNER</option></select></label>
      {error && <div className="form-error" role="alert">{error}</div>}
    </div>
    <footer><button type="button" onClick={close}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{busy ? say(locale, '保存中…', 'Saving…') : say(locale, '保存', 'Save')}</button></footer>
  </form></div>
}



function PolicySummary({ policy, locale }: { policy: PolicyStatus | undefined; locale: Locale }) {
  if (policy?.traffic_limit_bytes) {
    const ratio = Math.max(0, policy.used_bytes / policy.traffic_limit_bytes)
    return <div className="quota-cell">
      <span>{bytes(policy.used_bytes)} / {bytes(policy.traffic_limit_bytes)}</span>
      <progress aria-label={say(locale,'流量使用','Usage')} max={1} value={Math.min(1, ratio)} style={{accentColor: ratio >= .9 ? '#c16b12' : '#238479'}}/>
      {policy.expiry_action !== 'NONE' && <Badge locale={locale} value={policy.expiry_state} />}
      {policy.quota_action !== 'NONE' && <Badge locale={locale} value={policy.quota_state} />}
    </div>
  }
  if (!policy || (policy.expiry_action === 'NONE' && policy.quota_action === 'NONE')) {
    return <span className="muted-text">{policy ? bytes(policy.used_bytes)+' · '+say(locale,'不限','Unlimited') : '—'}</span>
  }
  return <div className="policy-summary">
    {policy.expiry_action !== 'NONE' && <span>{say(locale, '到期', 'Expiry')} <Badge locale={locale} value={policy.expiry_state} /></span>}
    {policy.quota_action !== 'NONE' && <span>{say(locale, '配额', 'Quota')} <Badge locale={locale} value={policy.quota_state} /></span>}
    {policy.quota_state === 'INDETERMINATE' && <span className="warn-text">{say(locale, '存在流量缺口，不会自动停用', 'Traffic gap present; automatic suspension suppressed')}</span>}
  </div>
}

function PolicyModal({ locale, user, close, fail, saved }: { locale: Locale; user: ManagedUser; close: () => void; fail: (message: string) => void; saved: () => void }) {
  const [status, setStatus] = useState<PolicyStatus | null>(null)
  const [actions, setActions] = useState<PolicyAction[]>([])
  const [expiryAction, setExpiryAction] = useState('NONE')
  const [quotaAction, setQuotaAction] = useState('NONE')
  const [expiry, setExpiry] = useState('')
  const [limit, setLimit] = useState('')
  const [clearExpiry, setClearExpiry] = useState(false)
  const [clearLimit, setClearLimit] = useState(false)
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const apply = useCallback((next: PolicyStatus, history: PolicyAction[]) => {
    setStatus(next); setActions(history)
    setExpiryAction(next.expiry_action); setQuotaAction(next.quota_action)
    setExpiry(next.expires_at_ms ? toLocalInput(next.expires_at_ms) : '')
    setLimit(next.traffic_limit_bytes !== undefined ? String(next.traffic_limit_bytes) : '')
    setClearExpiry(false); setClearLimit(false)
  }, [])
  const load = useCallback(() => {
    setLoading(true); setError('')
    Promise.all([api.policies(user.id), api.policyActions(user.id)])
      .then(([policyResult, actionResult]) => {
        const policy = policyResult.policies[0]
        if (!policy) throw new Error('policy status is missing')
        apply(policy, actionResult.actions)
      })
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setLoading(false))
  }, [user.id, apply, fail, locale])
  useEffect(() => { void load() }, [load])

  async function submit(event: FormEvent) {
    event.preventDefault(); setBusy(true); setError('')
    const body: Record<string, unknown> = { expiry_action: expiryAction, quota_action: quotaAction }
    if (clearExpiry) body.clear_expiry = true
    else if (expiry) body.expires_at_ms = new Date(expiry).getTime()
    if (clearLimit) body.clear_limit = true
    else if (limit !== '') body.traffic_limit_bytes = Number(limit)
    try {
      const next = await api.updatePolicy(user.id, body)
      const history = await api.policyActions(user.id)
      apply(next, history.actions)
      saved()
    } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy(false) }
  }
  return <div className="modal-backdrop"><form className="modal wide" onSubmit={submit}>
    <header><h2>{say(locale, '到期与配额策略', 'Expiry and quota policy')} · {user.display_name}</h2><button type="button" onClick={close}><X /></button></header>
    <div className="modal-body">
      {error && <div className="form-error" role="alert">{error}</div>}
      {loading ? <div className="inline-loading"><RefreshCw className="spin" size={15} />{say(locale, '加载中…', 'Loading…')}</div> : <>
        {status && <div className={`policy-status ${status.quota_state === 'INDETERMINATE' ? 'warning' : ''}`}>
          <span>{say(locale, '用户状态', 'User status')}<Badge locale={locale} value={status.user_status} /></span>
          <span>{say(locale, '周期已用', 'Cycle usage')}<strong>{bytes(status.used_bytes)}</strong></span>
          <span>{say(locale, '配额', 'Limit')}<strong>{status.traffic_limit_bytes !== undefined ? bytes(status.traffic_limit_bytes) : '—'}</strong></span>
          <span>{say(locale, '完整性', 'Integrity')}<Badge locale={locale} value={status.integrity} /></span>
          <span>{say(locale, '缺口', 'Gaps')}<strong>{status.gap_count}</strong></span>
          <span>{say(locale, '配额状态', 'Quota state')}<Badge locale={locale} value={status.quota_state} /></span>
        </div>}
        {status?.quota_state === 'INDETERMINATE' && <div className="inline-warning">{say(locale, '账本范围内存在流量缺口或未完整 epoch。未知流量不会被估算或补零，因此不会自动停用；缺口消除后才可能按配额执行。', 'The accounting window contains a traffic gap or incomplete epoch. Unknown traffic is never estimated or zero-filled, so automatic suspension is suppressed until the gap is resolved.')}</div>}
        <div className="policy-form">
          <label>{say(locale, '到期动作', 'Expiry action')}<select value={expiryAction} onChange={(event) => setExpiryAction(event.target.value)}><option value="NONE">{displayLabel(locale, 'NONE')}</option><option value="SUSPEND">{displayLabel(locale, 'SUSPEND')}</option></select></label>
          <label>{say(locale, '到期时间（UTC 保存）', 'Expiry time (stored UTC)')}<input type="datetime-local" value={expiry} disabled={clearExpiry} onChange={(event) => setExpiry(event.target.value)} /></label>
          <label className="check-line"><input type="checkbox" checked={clearExpiry} onChange={(event) => setClearExpiry(event.target.checked)} />{say(locale, '清除到期时间', 'Clear expiry')}</label>
          <label>{say(locale, '配额动作', 'Quota action')}<select value={quotaAction} onChange={(event) => setQuotaAction(event.target.value)}><option value="NONE">{displayLabel(locale, 'NONE')}</option><option value="SUSPEND">{displayLabel(locale, 'SUSPEND')}</option></select></label>
          <label>{say(locale, '流量上限（字节）', 'Traffic limit (bytes)')}<input type="number" min="0" value={limit} disabled={clearLimit} onChange={(event) => setLimit(event.target.value)} placeholder="10737418240" /></label>
          <label className="check-line"><input type="checkbox" checked={clearLimit} onChange={(event) => setClearLimit(event.target.checked)} />{say(locale, '清除流量上限', 'Clear limit')}</label>
        </div>
        <div className="subscription-toolbar"><span>{say(locale, '策略动作历史', 'Policy action history')}</span></div>
        <DataTable rows={actions} rowKey={(action) => action.id} searchValue={(action) => `${action.kind} ${action.state} ${action.trigger_key}`} searchPlaceholder={say(locale, '搜索策略动作', 'Search policy actions')} empty={say(locale, '暂无策略动作。', 'No policy action yet.')} labels={tableLabels(locale)} columns={[
          { id: 'kind', label: say(locale, '类型', 'Kind'), width: 180, hideable: false, sortValue: (action) => action.kind, render: (action) => action.kind },
          { id: 'state', label: say(locale, '状态', 'State'), width: 150, sortValue: (action) => action.state, render: (action) => <Badge locale={locale} value={action.state} /> },
          { id: 'trigger', label: say(locale, '触发键', 'Trigger'), width: 280, render: (action) => <span className="mono">{action.trigger_key}</span> },
          { id: 'attempts', label: say(locale, '尝试', 'Attempts'), width: 120, sortValue: (action) => action.attempts, render: (action) => action.attempts },
          { id: 'time', label: say(locale, '时间', 'Time'), width: 220, sortValue: (action) => action.updated_at_ms, render: (action) => new Date(action.updated_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
        ]} />
      </>}
    </div>
    <footer><button type="button" onClick={close}>{say(locale, '关闭', 'Close')}</button><button className="primary" disabled={!!busy || loading}>{busy ? say(locale, '保存中…', 'Saving…') : say(locale, '保存策略', 'Save policy')}</button></footer>
  </form></div>
}

function toLocalInput(ms: number): string {
  const date = new Date(ms)
  const pad = (value: number) => String(value).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`
}

function SubscriptionModal({ locale, user, close, fail }: { locale: Locale; user: ManagedUser; close: () => void; fail: (message: string) => void }) {
  const [tokens, setTokens] = useState<SubscriptionToken[]>([])
  const [label, setLabel] = useState('')
  const [expires, setExpires] = useState('')
  const [created, setCreated] = useState<CreatedSubscription | null>(null)
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  const load = useCallback(() => {
    setLoading(true); setError('')
    api.subscriptions(user.id).then((result) => setTokens(result.subscriptions))
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setLoading(false))
  }, [user.id, fail, locale])
  useEffect(() => { void load() }, [load])

  async function create() {
    setBusy('create'); setError('')
    try {
      const expiresAt = expires ? new Date(expires).getTime() : undefined
      setCreated(await api.createSubscription(user.id, label.trim(), expiresAt))
      setLabel(''); setExpires(''); await load()
    } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy('') }
  }
  async function remove(token: SubscriptionToken) {
    if (!window.confirm(say(locale, '删除后该订阅地址立即失效，确定继续？', 'Deleting immediately invalidates this subscription URL. Continue?'))) return
    setBusy(token.id); setError('')
    try { await api.revokeSubscription(token.id); await load() } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy('') }
  }
  async function copyToken(token: SubscriptionToken) {
    setBusy(token.id); setError('')
    try { const result = await api.subscriptionURL(token.id); await copy(result.url) }
    catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) }
    finally { setBusy('') }
  }
  async function copy(value: string) {
    try { await copyText(value) } catch { fail(say(locale, '无法写入剪贴板，请手动复制。', 'Clipboard access failed; copy manually.')) }
  }
  const status = (token: SubscriptionToken) => token.revoked_at_ms ? 'REVOKED' : token.expires_at_ms && token.expires_at_ms <= Date.now() ? 'EXPIRED' : 'ACTIVE'
  return <div className="modal-backdrop"><div className="modal wide">
    <header><h2>{say(locale, '订阅管理', 'Subscription management')} · {user.display_name}</h2><button type="button" onClick={close}><X /></button></header>
    <div className="modal-body">
      {error && <div className="form-error" role="alert">{error}</div>}
      <div className="subscription-create">
        <label>{say(locale, '标签', 'Label')}<input value={label} maxLength={128} placeholder={say(locale, '例如 laptop', 'e.g. laptop')} onChange={(event) => setLabel(event.target.value)} /></label>
        <label>{say(locale, '到期时间（可选）', 'Expiry (optional)')}<input type="datetime-local" value={expires} onChange={(event) => setExpires(event.target.value)} /></label>
        <button className="primary" disabled={!!busy} onClick={() => { void create() }}><Plus size={16} />{busy === 'create' ? say(locale, '创建中…', 'Creating…') : say(locale, '创建订阅', 'Create subscription')}</button>
      </div>
      {created && <div className="secret-once">
        <strong>{say(locale, '订阅地址仅显示一次', 'The subscription URL is shown once')}</strong>
        <div className="secret-row"><code>{created.url}</code><button onClick={() => { void copy(created.url) }}><Copy size={15} />{say(locale, '复制', 'Copy')}</button></div>
        {!created.url_complete && <div className="secret-warning">{say(locale, '未配置 public_base_url，返回的是相对路径。', 'public_base_url is not configured, so this URL is relative.')}</div>}
      </div>}
      <div className="subscription-toolbar">
        <span>{say(locale, '已有订阅', 'Existing subscriptions')}</span>
        <button className="table-button" onClick={load} disabled={loading}><RefreshCw size={15} className={loading ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>
      </div>
      <DataTable rows={tokens} rowKey={(token) => token.id} loading={loading} searchValue={(token) => `${token.label ?? ''} ${token.id} ${status(token)}`} searchPlaceholder={say(locale, '搜索订阅 token', 'Search subscription tokens')} empty={say(locale, '暂无订阅 token。', 'No subscription token yet.')} labels={tableLabels(locale)} actions={[
        { label: say(locale, '复制', 'Copy'), disabled: (token) => !!busy || status(token) !== 'ACTIVE', onClick: (token) => { void copyToken(token) } },
        { label: say(locale, '删除', 'Delete'), danger: true, disabled: (token) => !!busy || status(token) !== 'ACTIVE', onClick: (token) => { void remove(token) } },
      ]} columns={[
        { id: 'label', label: say(locale, '标签', 'Label'), width: 240, hideable: false, sortValue: (token) => token.label ?? '', render: (token) => <strong>{token.label || '—'}</strong> },
        { id: 'status', label: say(locale, '状态', 'Status'), width: 140, sortValue: (token) => status(token), render: (token) => <Badge locale={locale} value={status(token)} /> },
        { id: 'created', label: say(locale, '创建', 'Created'), width: 200, sortValue: (token) => token.created_at_ms, render: (token) => new Date(token.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
        { id: 'expires', label: say(locale, '到期', 'Expires'), width: 200, sortValue: (token) => token.expires_at_ms ?? 0, render: (token) => token.expires_at_ms ? new Date(token.expires_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') : '—' },
        { id: 'used', label: say(locale, '最近使用', 'Last used'), width: 200, sortValue: (token) => token.last_used_at_ms ?? 0, render: (token) => token.last_used_at_ms ? new Date(token.last_used_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') : '—' },
      ]} />
    </div>
    <footer><button type="button" onClick={close}>{say(locale, '关闭', 'Close')}</button></footer>
  </div></div>
}

function Header({ title, sub, action }: { title: string; sub: string; action?: React.ReactNode }) {
  return <div className="page-head"><div><h1>{title}</h1></div>{action}</div>
}
function Badge({ value, locale }: { value: string; locale: Locale }) {
  const level = ['ACTIVE', 'ONLINE', 'IN_SYNC', 'HEALTHY', 'COMPLETE', 'COMPLETED', 'RESOLVED', 'SUCCEEDED', 'VERIFIED', 'VALID'].includes(value) ? 'good'
    : ['OFFLINE', 'CRITICAL', 'FAILED', 'DEGRADED', 'REVOKED', 'DISABLED', 'REJECTED', 'ERROR'].includes(value) ? 'bad'
    : ['UNKNOWN', 'WARNING', 'UNVERIFIABLE', 'INDETERMINATE', 'INCOMPLETE', 'OPEN'].includes(value) ? 'warn' : 'neutral'
  return <span className={`badge ${level}`}>{displayLabel(locale, value)}</span>
}
function LoadingRow({ colSpan, locale }: { colSpan: number; locale: Locale }) {
  return <tr><td colSpan={colSpan}><span className="inline-loading"><RefreshCw className="spin" size={15} />{say(locale, '加载中…', 'Loading…')}</span></td></tr>
}
function ErrorBlock({ message, retry, locale }: { message: string; retry: () => void; locale: Locale }) {
  return <div className="error-block" role="alert"><span>{message}</span><button onClick={retry}>{say(locale, '重试', 'Retry')}</button></div>
}
