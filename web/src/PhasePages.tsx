import { FormEvent, useCallback, useEffect, useRef, useState } from 'react'
import { Activity, AlertTriangle, ArrowDown, ArrowUp, Bell, CheckCircle2, Clock3, Copy, Cpu, HardDrive, KeyRound, MemoryStick, Network, Pencil, Plus, RefreshCw, RotateCcw, Server, ShieldCheck, Trash2, UserRound, X } from 'lucide-react'
import { api, invalidateReadCache } from './api'
import { DataTable, type TableAction, type TableColumn } from './DataTable'
import { errorText, say } from './i18n'
import type { Admin, AgentCertificate, AgentCommand, CreatedSubscription, Deployment, DiagnosticRun, DiagnosticTarget, EnrollmentToken, Inbound, Locale, ManagedAdmin, ManagedUser, MonitorEvent, MonitorSummary, Node, Overview, OverviewNode, OverviewUser, PolicyAction, PolicyStatus, Revision, SubscriptionToken, SystemStatus, WebhookView } from './types'

const bytes = (n: number) => n < 1024 ? `${n} B` : n < 1048576 ? `${(n / 1024).toFixed(1)} KiB` : n < 1073741824 ? `${(n / 1048576).toFixed(1)} MiB` : `${(n / 1073741824).toFixed(2)} GiB`
const rate = (bytesPerSecond: number) => { const bits = bytesPerSecond * 8; return bits < 1000 ? `${bits.toFixed(0)} bps` : bits < 1000000 ? `${(bits / 1000).toFixed(1)} Kbps` : bits < 1000000000 ? `${(bits / 1000000).toFixed(1)} Mbps` : `${(bits / 1000000000).toFixed(2)} Gbps` }
const tableLabels = (locale: Locale) => ({ sort: (label: string) => say(locale, `按${label}排序`, `Sort by ${label}`), columns: say(locale, '设置显示列', 'Choose columns'), actions: say(locale, '操作', 'Actions'), loading: say(locale, '加载中…', 'Loading…') })

export function OverviewPage({ locale, fail }: { locale: Locale; fail: (message: string) => void }) {
  const [overview, setOverview] = useState<Overview | null>(null)
  const [range, setRange] = useState(24)
  const requestRef = useRef(0)
  const [busy, setBusy] = useState(true)
  const [error, setError] = useState('')
  const load = useCallback(() => {
    const request = ++requestRef.current
    setBusy(true); setError('')
    const until = Math.floor(Date.now() / 60000) * 60000; const since = until - range * 3600000
    api.overview(since, until).then((result) => { if (request === requestRef.current) setOverview(result) })
      .catch((cause) => { if (request === requestRef.current) { const text = errorText(locale, cause); setError(text); fail(text) } })
      .finally(() => { if (request === requestRef.current) setBusy(false) })
  }, [range, fail, locale])
  useEffect(load, [load])
  const host = overview?.management
  const memoryPercent = host?.memory_total_bytes ? host.memory_used_bytes / host.memory_total_bytes * 100 : 0
  const storagePercent = host?.storage_total_bytes ? host.storage_used_bytes / host.storage_total_bytes * 100 : 0
  const summary = overview?.summary
  const nodeColumns: TableColumn<OverviewNode>[] = [
    { id: 'node', label: say(locale, '节点', 'Node'), width: 180, hideable: false, sortValue: (item) => item.name, render: (item) => <div className="primary-cell"><i className={`status-dot ${item.online ? '' : 'bad'}`} /><strong>{item.name}</strong></div> },
    { id: 'address', label: 'IP', width: 170, render: (item) => item.advertised_host || '—' },
    { id: 'inbounds', label: say(locale, '入站', 'Inbounds'), width: 150, sortValue: (item) => item.inbound_count, render: (item) => `${item.inbound_count} · ${item.protocols.join(' / ') || '—'}` },
    { id: 'cpu', label: 'CPU', width: 100, render: (item) => item.host?.available ? `${item.host.cpu_usage_percent.toFixed(1)}%` : '—' },
    { id: 'memory', label: say(locale, '内存', 'Memory'), width: 180, render: (item) => item.host?.available ? `${formatBytes(item.host.memory_used_bytes)} / ${formatBytes(item.host.memory_total_bytes)}` : '—' },
    { id: 'disk', label: say(locale, '磁盘', 'Disk'), width: 180, render: (item) => item.host?.available ? `${formatBytes(item.host.storage_used_bytes)} / ${formatBytes(item.host.storage_total_bytes)}` : '—' },
    { id: 'bandwidth', label: say(locale, '当前带宽', 'Bandwidth'), width: 190, render: (item) => `↑ ${rate(item.bandwidth_up_bps)}  ↓ ${rate(item.bandwidth_down_bps)}` },
    { id: 'status', label: say(locale, '状态', 'Status'), width: 110, render: (item) => <Badge value={item.online ? 'ONLINE' : item.agent_status || 'OFFLINE'} /> },
  ]
  const userColumns: TableColumn<OverviewUser>[] = [
    { id: 'user', label: say(locale, '用户', 'User'), width: 180, hideable: false, sortValue: (item) => item.display_name, render: (item) => <strong>{item.display_name}</strong> },
    { id: 'bandwidth', label: say(locale, '当前带宽', 'Bandwidth'), width: 190, render: (item) => `↑ ${rate(item.bandwidth_up_bps)}  ↓ ${rate(item.bandwidth_down_bps)}` },
    { id: 'usage', label: say(locale, '流量使用', 'Traffic usage'), width: 180, render: (item) => `${bytes(item.used_bytes)} / ${item.traffic_limit_bytes == null ? '∞' : bytes(item.traffic_limit_bytes)}` },
    { id: 'protocol', label: say(locale, '入站类型', 'Inbound type'), width: 140, render: (item) => item.protocols.join(' / ') || '—' },
    { id: 'nodes', label: say(locale, '分配节点', 'Assigned nodes'), width: 120, render: (item) => item.node_count },
    { id: 'expiry', label: say(locale, '到期时间', 'Expires'), width: 180, render: (item) => item.expires_at_ms ? new Date(item.expires_at_ms).toLocaleString(locale) : '—' },
    { id: 'status', label: say(locale, '状态', 'Status'), width: 110, render: (item) => <Badge value={item.status} /> },
  ]
  return <>
    <Header title={say(locale, '概述', 'Overview')} sub=""
      action={<div className="head-actions"><select aria-label={say(locale, '时间范围', 'Time range')} value={range} onChange={(event) => setRange(Number(event.target.value))}><option value={24}>{say(locale, '24 小时', '24 hours')}</option><option value={168}>{say(locale, '7 天', '7 days')}</option><option value={720}>{say(locale, '30 天', '30 days')}</option></select><button className="table-button" onClick={() => { invalidateReadCache('/api/v2/overview'); load() }} disabled={busy}><RefreshCw size={15} className={busy ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button></div>} />
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    <section className="panel overview-section overview-metrics"><div className="resource-grid overview-summary">
      <CountMetric icon={<Network />} label={say(locale, '节点', 'Nodes')} value={busy || !summary ? '—' : `${summary.nodes_online} / ${summary.nodes_total}`} />
      <CountMetric icon={<UserRound />} label={say(locale, '活跃用户', 'Active users')} value={busy || !summary ? '—' : `${summary.active_users}`} />
      <CountMetric icon={<Server />} label={say(locale, '入站', 'Inbounds')} value={busy || !summary ? '—' : `${summary.inbounds}`} />
      <CountMetric icon={<Activity />} label={range === 24 ? say(locale, '24 小时流量', '24h traffic') : range === 168 ? say(locale, '7 天流量', '7d traffic') : say(locale, '30 天流量', '30d traffic')} value={busy || !summary ? '—' : bytes(summary.traffic_bytes)} />
    </div><div className="resource-grid overview-resources">
      <ResourceMetric icon={<Cpu />} label="CPU" value={host?.available ? `${host.cpu_usage_percent.toFixed(1)}%` : '—'} progress={host?.cpu_usage_percent ?? 0} />
      <ResourceMetric icon={<MemoryStick />} label={say(locale, '内存', 'Memory')} value={host?.available ? `${formatBytes(host.memory_used_bytes)} / ${formatBytes(host.memory_total_bytes)}` : '—'} progress={memoryPercent} />
      <ResourceMetric icon={<HardDrive />} label={say(locale, '磁盘', 'Disk')} value={host?.available ? `${formatBytes(host.storage_used_bytes)} / ${formatBytes(host.storage_total_bytes)}` : '—'} progress={storagePercent} />
      <ResourceMetric icon={<Network />} label={say(locale, '当前带宽', 'Current bandwidth')} value={host?.available ? `↑ ${rate(host.network_up_bps)}  ↓ ${rate(host.network_down_bps)}` : '—'} progress={0} />
    </div></section>
    <section className="panel overview-section overview-table"><div className="section-title"><h2>{say(locale, '节点状态', 'Node status')}</h2></div><DataTable rows={overview?.nodes ?? []} rowKey={(item) => item.id} columns={nodeColumns} loading={busy} searchValue={(item) => `${item.name} ${item.advertised_host ?? ''} ${item.protocols.join(' ')} ${item.agent_status}`} searchPlaceholder={say(locale, '搜索节点、IP、协议或状态', 'Search node, IP, protocol or status')} empty={say(locale, '暂无节点', 'No nodes')} labels={tableLabels(locale)} /></section>
    <section className="panel overview-section overview-table"><div className="section-title"><h2>{say(locale, '用户状态', 'User status')}</h2></div><DataTable rows={overview?.users ?? []} rowKey={(item) => item.id} columns={userColumns} loading={busy} searchValue={(item) => `${item.display_name} ${item.status} ${item.protocols.join(' ')}`} searchPlaceholder={say(locale, '搜索用户、协议或状态', 'Search user, protocol or status')} empty={say(locale, '暂无用户', 'No users')} labels={tableLabels(locale)} /></section>
  </>
}

const formatBytes = (value: number) => value >= 1099511627776 ? `${(value / 1099511627776).toFixed(1)} TiB` : value >= 1073741824 ? `${(value / 1073741824).toFixed(1)} GiB` : value >= 1048576 ? `${(value / 1048576).toFixed(1)} MiB` : `${Math.round(value / 1024)} KiB`
const formatUptime = (seconds: number, locale: Locale) => { const days = Math.floor(seconds / 86400); const hours = Math.floor(seconds % 86400 / 3600); return locale === 'zh-CN' ? `${days} 天 ${hours} 小时` : `${days}d ${hours}h` }
function ResourceMetric({ icon, label, value, progress }: { icon: React.ReactNode; label: string; value: string; progress: number }) { return <section className="resource-card"><div className="resource-card-head"><span>{icon}</span><span className="resource-label">{label}</span></div><strong>{value}</strong><div className="resource-progress"><i style={{ width: `${Math.min(100, Math.max(0, progress))}%` }} /></div></section> }
function CountMetric({ icon, label, value }: { icon: React.ReactNode; label: string; value: string }) { return <section className="resource-card count-card"><div className="resource-card-head"><span>{icon}</span><span className="resource-label">{label}</span></div><strong>{value}</strong></section> }

export function UsersPage({ locale, node, role, fail }: { locale: Locale; node: string; role: Admin['role']; fail: (message: string) => void }) {
  const [items, setItems] = useState<ManagedUser[]>([])
  const [inbounds, setInbounds] = useState<Inbound[]>([])
  const [runtime, setRuntime] = useState(true)
  const [reason, setReason] = useState('')
  const [form, setForm] = useState(false)
  const [editingUser, setEditingUser] = useState<ManagedUser | null>(null)
  const [resetUser, setResetUser] = useState<ManagedUser | null>(null)
  const [rotatingUser, setRotatingUser] = useState<ManagedUser | null>(null)
  const [subscriptionUser, setSubscriptionUser] = useState<ManagedUser | null>(null)
  const [policyUser, setPolicyUser] = useState<ManagedUser | null>(null)
  const [policies, setPolicies] = useState<Record<string, PolicyStatus>>({})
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
  const columns: TableColumn<ManagedUser>[] = [
    { id: 'user', label: say(locale, '用户', 'User'), width: 220, minWidth: 180, hideable: false, sortValue: (user) => user.display_name, render: (user) => <div><strong>{user.display_name}</strong>{user.username && <div>{user.username}</div>}</div> },
    { id: 'role', label: say(locale, '角色', 'Role'), width: 110, sortValue: (user) => user.role, render: (user) => <Badge value={user.role} /> },
    { id: 'login', label: say(locale, '登录', 'Login'), width: 130, sortValue: (user) => user.login_enabled ? 'ENABLED' : 'PENDING', render: (user) => <Badge value={user.login_enabled ? 'ENABLED' : 'PENDING'} /> },
    { id: 'status', label: say(locale, '状态', 'Status'), width: 130, sortValue: (user) => user.status, render: (user) => <Badge value={user.status} /> },
    { id: 'credentials', label: say(locale, '入站', 'Inbound'), width: 280, render: (user) => assignedCredentials(user).length === 0 ? '—' : <ul className="cred-list">{assignedCredentials(user).map((credential) => <li key={credential.id}><strong>{inbounds.find((inbound) => inbound.id === credential.inbound_id)?.tag || credential.inbound_id}</strong></li>)}</ul> },
    { id: 'sync', label: say(locale, '同步', 'Sync'), width: 150, sortValue: (user) => assignedCredentials(user)[0]?.sync_state ?? '', render: (user) => assignedCredentials(user).length === 0 ? '—' : assignedCredentials(user).map((credential) => <div key={credential.id}><Badge value={credential.sync_state} /></div>) },
    { id: 'verification', label: say(locale, '验证', 'Verification'), width: 150, render: (user) => assignedCredentials(user).length === 0 ? '—' : assignedCredentials(user).map((credential) => <div key={credential.id}><Badge value={credential.credential_verified} /></div>) },
    { id: 'policy', label: say(locale, '策略', 'Policy'), width: 190, render: (user) => <PolicySummary locale={locale} policy={policies[user.id]} /> },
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
    {!runtime && <div className="inline-warning">{say(locale, '权威运行状态不可用：', 'Authoritative runtime unavailable: ')}{reason || say(locale, '未提供原因', 'no reason provided')}</div>}
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    <section className="panel"><DataTable rows={items} rowKey={(user) => user.id} columns={columns} actions={actions} loading={loading} searchValue={(user) => `${user.display_name} ${user.id} ${user.status} ${assignedCredentials(user).map((credential) => `${credential.protocol} ${credential.inbound_id}`).join(' ')}`} searchPlaceholder={say(locale, '搜索用户、状态或入站', 'Search users, status or inbound')} empty={say(locale, '暂无用户。', 'No users yet.')} labels={tableLabels(locale)} /></section>
    {form && <UserForm locale={locale} node={node} inbounds={inbounds} close={() => setForm(false)} saved={() => { setForm(false); load() }} fail={fail} />}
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
  const [expires, setExpires] = useState(user.expires_at_ms ? new Date(user.expires_at_ms).toISOString().slice(0, 16) : '')
  const [limitGB, setLimitGB] = useState(user.traffic_limit_bytes ? String(user.traffic_limit_bytes / 1073741824) : '')
  const originalInboundIDs = user.credentials.filter((item) => item.assigned).map((item) => item.inbound_id)
  const unresolvedRemovalIDs = user.credentials.filter((item) => !item.assigned && item.sync_state !== 'IN_SYNC').map((item) => item.inbound_id)
  const [selectedInbounds, setSelectedInbounds] = useState(() => new Set(originalInboundIDs))
  const [busy, setBusy] = useState(false); const [error, setError] = useState('')
  async function submit(event: FormEvent) { event.preventDefault(); setBusy(true); setError(''); try {
    await api.updateUserAccount(user.id, { username: username.trim(), display_name: displayName.trim(), role: accountRole })
    const expiry = expires ? new Date(expires).getTime() : undefined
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
    <label>{say(locale, '角色', 'Role')}<select value={accountRole} disabled={actorRole !== 'OWNER' || user.role === 'OWNER'} onChange={event => setAccountRole(event.target.value as ManagedUser['role'])}>{user.role === 'OWNER' && <option value="OWNER">OWNER</option>}<option value="USER">USER</option><option value="ADMIN">ADMIN</option></select></label>
    <label>{say(locale, '到期时间', 'Expiration')}<input type="datetime-local" value={expires} onChange={event => setExpires(event.target.value)} /></label>
    <label>{say(locale, '流量额度（GiB）', 'Traffic quota (GiB)')}<input type="number" min="0" step="0.1" value={limitGB} onChange={event => setLimitGB(event.target.value)} /></label>
    <fieldset className="inbound-picker"><legend>{say(locale, '入站（可多选）', 'Inbounds (multiple)')}</legend>{inbounds.map((inbound) => <label key={inbound.id}><input type="checkbox" checked={selectedInbounds.has(inbound.id)} onChange={() => setSelectedInbounds((current) => { const next = new Set(current); next.has(inbound.id) ? next.delete(inbound.id) : next.add(inbound.id); return next })} /><span><strong>{inbound.tag}</strong><em>{inbound.protocol}</em></span></label>)}</fieldset>
    {error && <div className="form-error" role="alert">{error}</div>}
  </div><footer><button type="button" onClick={close} disabled={busy}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{busy ? say(locale, '正在保存并应用…', 'Saving & applying…') : say(locale, '保存并应用', 'Save & apply')}</button></footer></form></div>
}

function PasswordResetForm({ locale, user, close, saved, fail }: { locale: Locale; user: ManagedUser; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const [username, setUsername] = useState(user.username || user.display_name); const [password, setPassword] = useState(''); const [busy, setBusy] = useState(false); const [error, setError] = useState('')
  const finish = () => { if (password) saved(); close() }
  async function submit(event: FormEvent) { event.preventDefault(); setBusy(true); setError(''); try { const result = await api.resetUserPassword(user.id, username.trim()); setPassword(result.temporary_password) } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy(false) } }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={submit}><header><h2>{say(locale, '重置密码', 'Reset password')}</h2><button type="button" onClick={finish}><X /></button></header><div className="form-stack">{password ? <div className="secret-once"><strong>{say(locale, '临时密码仅显示一次', 'Temporary password is shown once')}</strong><div className="secret-row"><code>{password}</code><button type="button" onClick={() => void navigator.clipboard.writeText(password)}><Copy size={15}/>{say(locale, '复制', 'Copy')}</button></div></div> : <label>{say(locale, '登录用户名', 'Login username')}<input required readOnly={!!user.username} autoFocus={!user.username} value={username} onChange={event => setUsername(event.target.value)} /></label>}{error && <div className="form-error" role="alert">{error}</div>}</div><footer>{password ? <button type="button" className="primary" onClick={finish}>{say(locale, '我已保存', 'I saved it')}</button> : <><button type="button" onClick={close}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{say(locale, '生成临时密码', 'Generate temporary password')}</button></>}</footer></form></div>
}

function UserForm({ locale, node, inbounds, close, saved, fail }: { locale: Locale; node: string; inbounds: Inbound[]; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const [name, setName] = useState('')
  const [username, setUsername] = useState('')
  const [inbound, setInbound] = useState(inbounds[0]?.id ?? '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [temporaryPassword, setTemporaryPassword] = useState('')
  const selected = inbounds.find((item) => item.id === inbound)
  async function submit(event: FormEvent) {
    event.preventDefault()
    setBusy(true); setError('')
    try {
      const result = await api.createUser(node, { node_id: node, inbound_id: inbound, display_name: name.trim(), username: username.trim(), protocol: selected?.protocol ?? 'TROJAN' })
      if (result.temporary_password) setTemporaryPassword(result.temporary_password)
      else saved()
    } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy(false) }
  }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={submit}>
    <header><h2>{say(locale, '添加用户', 'Add user')}</h2><button type="button" onClick={close}><X /></button></header>
    <div className="form-stack">{temporaryPassword ? <div className="secret-once"><strong>{say(locale, '临时密码仅显示一次', 'Temporary password is shown once')}</strong><div className="secret-row"><code>{temporaryPassword}</code><button type="button" onClick={() => void navigator.clipboard.writeText(temporaryPassword)}><Copy size={15}/>{say(locale, '复制', 'Copy')}</button></div></div> : <>
      <label>{say(locale, '显示名称', 'Display name')}<input required value={name} onChange={(event) => setName(event.target.value)} /></label>
      <label>{say(locale, '登录用户名', 'Login username')}<input required autoComplete="username" value={username} onChange={(event) => setUsername(event.target.value)} /></label>
      <label>{say(locale, '入站', 'Inbound')}<select required value={inbound} onChange={(event) => setInbound(event.target.value)}>{inbounds.map((item) => <option value={item.id} key={item.id}>{item.tag} · {item.protocol}</option>)}</select></label>
      {error && <div className="form-error" role="alert">{error}</div>}
    </>}</div>
    <footer>{temporaryPassword ? <button type="button" className="primary" onClick={saved}>{say(locale, '我已保存', 'I saved it')}</button> : <><button type="button" onClick={close}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{busy ? say(locale, '保存中…', 'Saving…') : say(locale, '保存', 'Save')}</button></>}</footer>
  </form></div>
}

function CredentialRotateForm({ locale, node, user, close, saved, fail }: { locale: Locale; node: string; user: ManagedUser; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const [secret, setSecret] = useState(''); const [busy, setBusy] = useState(false); const [error, setError] = useState('')
  async function submit(event: FormEvent) { event.preventDefault(); setBusy(true); setError(''); try { await api.userAction(node, user.id, 'rotate', { secret }); saved() } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy(false) } }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={submit}><header><h2>{say(locale, '轮换代理凭据', 'Rotate proxy credential')}</h2><button type="button" onClick={close}><X/></button></header><div className="form-stack"><label>{say(locale, '新代理凭据', 'New proxy credential')}<input required autoFocus type="password" autoComplete="new-password" value={secret} onChange={event => setSecret(event.target.value)}/></label>{error && <div className="form-error" role="alert">{error}</div>}</div><footer><button type="button" onClick={close}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{say(locale, '确认轮换', 'Rotate')}</button></footer></form></div>
}

export function EventsPage({ locale, node, role, fail }: { locale: Locale; node: string; role: Admin['role']; fail: (message: string) => void }) {
  const [events, setEvents] = useState<MonitorEvent[]>([])
  const [total, setTotal] = useState(0)
  const [summary, setSummary] = useState<MonitorSummary | null>(null)
  const [stateFilter, setStateFilter] = useState('OPEN')
  const [severityFilter, setSeverityFilter] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState('')
  const [webhookOpen, setWebhookOpen] = useState(false)
  const canWrite = role !== 'USER'
  const load = useCallback(() => {
    setLoading(true); setError('')
    Promise.all([
      api.monitorEvents({ state: stateFilter || undefined, severity: severityFilter || undefined, node: node || undefined, limit: 100 }),
      api.monitorSummary(),
    ]).then(([list, sum]) => { setEvents(list.events); setTotal(list.total); setSummary(sum) })
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setLoading(false))
  }, [stateFilter, severityFilter, node, fail, locale])
  useEffect(load, [load])
  async function acknowledge(event: MonitorEvent) {
    setBusy(event.id)
    try { await api.acknowledgeEvent(event.id); load() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  const eventColumns: TableColumn<MonitorEvent>[] = [
    { id: 'severity', label: say(locale, '严重度', 'Severity'), width: 130, sortValue: (event) => event.severity, render: (event) => <Badge value={event.severity} /> },
    { id: 'state', label: say(locale, '状态', 'State'), width: 150, sortValue: (event) => event.state, render: (event) => <Badge value={event.state} /> },
    { id: 'source', label: say(locale, '来源', 'Source'), width: 230, sortValue: (event) => event.kind, render: (event) => <strong>{event.kind}</strong> },
    { id: 'event', label: say(locale, '事件', 'Event'), width: 300, sortValue: (event) => event.title, render: (event) => <strong>{event.title}</strong> },
    { id: 'count', label: say(locale, '次数', 'Count'), width: 100, sortValue: (event) => event.occurrence_count, render: (event) => event.occurrence_count },
    { id: 'last', label: say(locale, '最近', 'Last seen'), width: 190, sortValue: (event) => event.last_seen_at_ms, render: (event) => new Date(event.last_seen_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
  ]
  const eventActions: TableAction<MonitorEvent>[] = canWrite ? [{ label: say(locale, '确认', 'Acknowledge'), disabled: (event) => !!busy || event.state !== 'OPEN', onClick: (event) => { void acknowledge(event) } }] : []
  return <>
    <Header title={say(locale, '监控事件', 'Monitor events')} sub={say(locale, '来自核心、worker、发布、流量缺口与 Agent 心跳的持久信号；按稳定 fingerprint 去重。', 'Persistent signals from the core, workers, deployments, traffic gaps and agent heartbeats, deduplicated by a stable fingerprint.')}
      action={<div className="head-actions">
        {role === 'OWNER' && <button className="table-button" onClick={() => setWebhookOpen(true)}><Bell size={15} />Webhook</button>}
        <button className="table-button" onClick={load} disabled={loading}><RefreshCw size={15} className={loading ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>
      </div>} />
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    <div className="metric-grid event-metric-grid">
      <Metric icon={<AlertTriangle />} label={say(locale, '未解决', 'Unresolved')} value={summary ? String(summary.unresolved) : '—'} detail={say(locale, `打开 ${summary?.open ?? '—'} · 已确认 ${summary?.acknowledged ?? '—'}`, `Open ${summary?.open ?? '—'} · acknowledged ${summary?.acknowledged ?? '—'}`)} />
      <Metric icon={<Bell />} label="CRITICAL" value={summary ? String(summary.critical) : '—'} detail={say(locale, `WARNING ${summary?.warning ?? '—'}`, `WARNING ${summary?.warning ?? '—'}`)} />
      <Metric icon={<Server />} label={say(locale, '节点', 'Node')} value={node || '—'} detail={say(locale, '事件保留节点范围', 'Events keep their node scope')} />
      <Metric icon={<ShieldCheck />} label={say(locale, '确认权限', 'Ack permission')} value={canWrite ? say(locale, '可确认', 'Allowed') : say(locale, '只读', 'Read-only')} detail={say(locale, '确认不抑制恢复，状态恢复后系统自动 RESOLVED', 'Acknowledgement does not suppress recovery; the system resolves when the signal clears')} />
    </div>
    <section className="panel">
      <div className="toolbar audit-toolbar">
        <select value={stateFilter} onChange={(event) => setStateFilter(event.target.value)}><option value="">{say(locale, '全部状态', 'All states')}</option><option value="OPEN">OPEN</option><option value="ACKNOWLEDGED">ACKNOWLEDGED</option><option value="RESOLVED">RESOLVED</option></select>
        <select value={severityFilter} onChange={(event) => setSeverityFilter(event.target.value)}><option value="">{say(locale, '全部严重度', 'All severities')}</option><option value="CRITICAL">CRITICAL</option><option value="WARNING">WARNING</option><option value="INFO">INFO</option></select>
        <span className="result-count">{say(locale, `共 ${total} 条`, `${total} total`)}</span>
      </div>
      <DataTable rows={events} rowKey={(event) => event.id} columns={eventColumns} actions={eventActions} loading={loading} searchValue={(event) => `${event.severity} ${event.state} ${event.kind} ${event.title} ${event.resource_type} ${event.resource_id ?? ''}`} searchPlaceholder={say(locale, '搜索事件、来源或状态', 'Search events, source or state')} empty={say(locale, '没有符合条件的事件。', 'No event matches these filters.')} labels={tableLabels(locale)} />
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



export function NodesPage({ locale, role, selected, initialNodes = [], onSelect, onChanged, fail }: { locale: Locale; role: Admin['role']; selected: string; initialNodes?: Node[]; onSelect: (id: string) => void; onChanged: () => void; fail: (message: string) => void }) {
  const [nodes, setNodes] = useState<Node[]>(initialNodes)
  const [enrollments, setEnrollments] = useState<EnrollmentToken[]>([])
  const [busy, setBusy] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [form, setForm] = useState<Node | null | undefined>(undefined)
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
      const accepted = kind === 'reconcile' ? await api.remoteReconcile(node.id) : await api.remoteRestart(node.id)
      setNotice(say(locale, `已接受命令 ${accepted.command_id}（202），状态将在命令历史中收敛。`, `Command ${accepted.command_id} accepted (202); state converges in the command history.`))
      load()
    } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  async function enroll(node: Node) {
    onSelect(node.id); setEnrollFor(node); setEnrollments([])
    try { const result = await api.enrollmentTokens(node.id); setEnrollments(result.enrollments) } catch (cause) { fail(errorText(locale, cause)) }
  }
  const columns: TableColumn<Node>[] = [
    { id: 'node', label: say(locale, '节点', 'Node'), width: 300, minWidth: 220, hideable: false, sortValue: (node) => node.name, render: (node) => <button className="node-select-button" aria-label={say(locale, `选择节点 ${node.name}`, `Select node ${node.name}`)} aria-pressed={node.id === selected} onClick={() => onSelect(node.id)}><strong>{node.name}</strong></button> },
    { id: 'endpoint', label: say(locale, '公网地址', 'Public endpoint'), width: 250, sortValue: (node) => node.advertised_host ?? '', render: (node) => node.advertised_host || '—' },
    { id: 'agent', label: 'Agent', width: 170, sortValue: (node) => node.agent_status ?? '', render: (node) => <Badge value={node.agent_status || 'UNKNOWN'} /> },
    { id: 'generation', label: 'Generation', width: 160, sortValue: (node) => node.desired_generation, render: (node) => `${node.desired_generation} / ${node.observed_generation}` },
    { id: 'heartbeat', label: say(locale, '最近心跳', 'Last heartbeat'), width: 220, sortValue: (node) => node.last_seen_at_ms ?? 0, render: (node) => node.last_seen_at_ms ? new Date(node.last_seen_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') : '—' },
  ]
  const actions: TableAction<Node>[] = [
    ...(canOperate ? [
      { label: say(locale, '同步用户', 'Sync users'), disabled: () => !!busy, onClick: (node: Node) => { void operate(node, 'reconcile') } },
      { label: say(locale, '重启核心', 'Restart core'), disabled: () => !!busy, onClick: (node: Node) => { void operate(node, 'restart') } },
    ] : []),
    ...(canIdentity ? [
      { label: say(locale, '编辑', 'Edit'), disabled: () => !!busy, onClick: (node: Node) => setForm(node) },
      { label: say(locale, '注册 Agent', 'Enroll agent'), disabled: () => !!busy, onClick: (node: Node) => { void enroll(node) } },
      { label: say(locale, '删除', 'Delete'), danger: true, disabled: () => !!busy, onClick: (node: Node) => { void remove(node) } },
    ] : []),
  ]
  return <>
    <Header title={say(locale, '节点与 Agent', 'Nodes & Agents')} sub={say(locale, '节点身份、Agent 心跳、证书、命令与流量完整性。所有资源显示明确的节点范围。', 'Node identity, Agent heartbeat, certificates, commands and traffic integrity. Every resource is explicitly node-scoped.')}
      action={<div className="head-actions"><button className="table-button" onClick={load} disabled={loading}><RefreshCw size={15} className={loading ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>{canIdentity && <button className="primary" onClick={() => setForm(null)}><Plus size={16} />{say(locale, '添加节点', 'Add node')}</button>}</div>} />
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    {notice && <div className="operation-toast" role="status" aria-live="polite"><CheckCircle2 size={18} />{notice}</div>}
    <section className="panel"><DataTable rows={nodes} rowKey={(node) => node.id} columns={columns} actions={actions} loading={loading} searchValue={(node) => `${node.name} ${node.id} ${node.advertised_host ?? ''} ${node.agent_status ?? ''}`} searchPlaceholder={say(locale, '搜索节点、地址或状态', 'Search nodes, address or status')} empty={say(locale, '暂无节点。', 'No nodes yet.')} labels={tableLabels(locale)} /></section>
    {form !== undefined && <NodeForm locale={locale} value={form} close={() => setForm(undefined)} saved={() => { setForm(undefined); onChanged(); load() }} fail={fail} />}
    {enrollFor && <EnrollmentModal locale={locale} node={enrollFor} tokens={enrollFor.id === selected ? enrollments : []} close={() => setEnrollFor(null)} changed={load} fail={fail} />}
  </>
}

function NodeForm({ locale, value, close, saved, fail }: { locale: Locale; value: Node | null; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const [name, setName] = useState(value?.name ?? '')
  const [host, setHost] = useState(value?.advertised_host ?? '')
  const [busy, setBusy] = useState(false)
  async function submit(event: FormEvent) {
    event.preventDefault(); setBusy(true)
    try {
      if (value) await api.updateControlNode(value.id, { name, advertised_host: host })
      else await api.createControlNode(name, host)
      saved()
    } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy(false) }
  }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={submit}>
    <header><h2>{value ? say(locale, '编辑节点', 'Edit node') : say(locale, '添加节点', 'Add node')}</h2><button type="button" onClick={close}><X /></button></header>
    <div className="form-stack">
      <label>{say(locale, '节点名称', 'Node name')}<input required value={name} onChange={(event) => setName(event.target.value)} /></label>
      <label>{say(locale, '公网主机名（订阅/诊断）', 'Public host (subscriptions/diagnostics)')}<input value={host} onChange={(event) => setHost(event.target.value)} placeholder="edge.example.com" /></label>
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
    try { await navigator.clipboard.writeText(value) } catch { fail(say(locale, '无法写入剪贴板，请手动复制。', 'Clipboard access failed; copy manually.')) }
  }
  return <div className="modal-backdrop"><div className="modal wide">
    <header><h2>{say(locale, 'Agent 注册', 'Agent enrollment')} · {node.name}</h2><button type="button" onClick={close}><X /></button></header>
    <div className="modal-body">
      <div className="subscription-create">
        <label>{say(locale, '标签', 'Label')}<input value={label} maxLength={128} onChange={(event) => setLabel(event.target.value)} /></label>
        <label>{say(locale, '有效期（秒）', 'TTL (seconds)')}<input type="number" min="60" max="86400" value={ttl} onChange={(event) => setTtl(Number(event.target.value))} /></label>
        <button className="primary" disabled={!!busy} onClick={() => { void create() }}><KeyRound size={16} />{busy === 'create' ? say(locale, '生成中…', 'Issuing…') : say(locale, '生成 token', 'Issue token')}</button>
      </div>
      {token && <div className="secret-once"><strong>{say(locale, '一次性注册 token（请立即保存）', 'One-time enrollment token (save it now)')}</strong>
        <div className="secret-row"><code>{token}</code><button onClick={() => { void copy(token) }}><Copy size={15} />{say(locale, '复制', 'Copy')}</button></div></div>}
      <div className="subscription-toolbar"><span>{say(locale, '注册 token 历史', 'Enrollment token history')}</span><button className="table-button" onClick={load}>{say(locale, '刷新', 'Refresh')}</button></div>
      <DataTable rows={items} rowKey={(item) => item.id} searchValue={(item) => `${item.label ?? ''} ${item.id} ${item.revoked_at_ms ? 'REVOKED' : item.used_at_ms ? 'USED' : 'ACTIVE'}`} searchPlaceholder={say(locale, '搜索注册 token', 'Search enrollment tokens')} empty={say(locale, '暂无注册 token。', 'No enrollment token.')} labels={tableLabels(locale)} actions={[{ label: say(locale, '撤销', 'Revoke'), danger: true, disabled: (item) => !!item.used_at_ms || !!item.revoked_at_ms, onClick: (item) => { void revoke(item) } }]} columns={[
        { id: 'label', label: say(locale, '标签', 'Label'), width: 260, hideable: false, sortValue: (item) => item.label ?? '', render: (item) => <strong>{item.label || '—'}</strong> },
        { id: 'status', label: say(locale, '状态', 'Status'), width: 170, render: (item) => <Badge value={item.revoked_at_ms ? 'REVOKED' : item.used_at_ms ? 'USED' : item.expires_at_ms <= Date.now() ? 'EXPIRED' : 'ACTIVE'} /> },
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
        <label>{say(locale, '动作', 'Action')}<select value={kind} onChange={(event) => setKind(event.target.value)}><option value="DNS_RESOLVE">DNS_RESOLVE</option><option value="TCP_CONNECT">TCP_CONNECT</option><option value="TLS_HANDSHAKE">TLS_HANDSHAKE</option><option value="XRAY_API_PROBE">XRAY_API_PROBE</option><option value="PROTOCOL_CANARY">PROTOCOL_CANARY</option></select></label>
        <label>{say(locale, '入站', 'Inbound')}<select value={selectedInbound} disabled={!needsInbound} onChange={(event) => setSelectedInbound(event.target.value)}><option value="">{needsInbound ? say(locale, '请选择', 'Select') : say(locale, '不需要', 'Not required')}</option>{inbounds.map((item) => <option key={item.inbound_id} value={item.inbound_id}>{item.inbound_tag} · {item.advertised_host}:{item.advertised_port}</option>)}</select></label>
        <button className="primary" disabled={!canRun || busy || !selectedNode || (needsInbound && !selectedInbound)}>{busy ? <RefreshCw className="spin" size={15} /> : <Activity size={15} />}{say(locale, '运行诊断', 'Run diagnostic')}</button>
      </form>
      {!canRun && <div className="read-only-note inline">{say(locale, '只读角色可以查看目标与历史，不能运行诊断。', 'A viewer can inspect targets and history but cannot run diagnostics.')}</div>}
    </section>
    {run && <section className="panel">
      <div className="section-title"><h2>{say(locale, '本次结果', 'Latest result')}</h2><Badge value={run.state} /></div>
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
        { id: 'state', label: say(locale, '状态', 'State'), width: 150, sortValue: (item) => item.state, render: (item) => <Badge value={item.state} /> },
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
    if (!window.confirm(say(locale, '发布当前期望状态？该操作会校验配置、受控重启 Xray 并执行健康检查。', 'Publish the current desired state? This validates the configuration, restarts Xray in a controlled way and runs health checks.'))) return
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
    if (!window.confirm(say(locale, `回滚到 Generation ${revision.generation}？这会创建一个新的受控发布。`, `Roll back to generation ${revision.generation}? This creates a new controlled deployment.`))) return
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
        { id: 'generation', label: 'Generation', width: 190, hideable: false, sortValue: (item) => item.generation, render: (item) => <strong>#{item.generation}</strong> },
        { id: 'kind', label: say(locale, '类型', 'Kind'), width: 140, sortValue: (item) => item.kind, render: (item) => item.kind },
        { id: 'state', label: say(locale, '状态', 'State'), width: 150, sortValue: (item) => item.state, render: (item) => <Badge value={item.state} /> },
        { id: 'sha', label: 'SHA-256', width: 210, render: (item) => <span className="mono">{item.content_sha256.slice(0, 16)}…</span> },
        { id: 'created', label: say(locale, '创建时间', 'Created'), width: 210, sortValue: (item) => item.created_at_ms, render: (item) => new Date(item.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
      ]} />
    </section>
    <section className="panel">
      <div className="section-title"><h2>{say(locale, '发布记录', 'Deployments')}</h2></div>
      <DataTable rows={deployments} rowKey={(item) => item.id} loading={loading} searchValue={(item) => `${item.id} ${item.candidate_revision_id} ${item.state} ${item.error_code ?? ''}`} searchPlaceholder={say(locale, '搜索发布记录或状态', 'Search deployments or state')} empty={say(locale, '暂无发布记录。', 'No deployments yet.')} labels={tableLabels(locale)} columns={[
        { id: 'id', label: 'ID', width: 240, hideable: false, sortValue: (item) => item.id, render: (item) => <span className="mono">{item.id}</span> },
        { id: 'revision', label: 'Revision', width: 240, render: (item) => <span className="mono">{item.candidate_revision_id}</span> },
        { id: 'state', label: say(locale, '状态', 'State'), width: 150, sortValue: (item) => item.state, render: (item) => <Badge value={item.state} /> },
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
        { id: 'status', label: say(locale, '状态', 'Status'), width: 150, sortValue: (admin) => admin.disabled ? 'DISABLED' : 'ACTIVE', render: (admin) => <Badge value={admin.disabled ? 'DISABLED' : 'ACTIVE'} /> },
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
  if (!policy || (policy.expiry_action === 'NONE' && policy.quota_action === 'NONE')) {
    return <span className="muted-text">{say(locale, '未启用', 'Off')}</span>
  }
  return <div className="policy-summary">
    {policy.expiry_action !== 'NONE' && <span>{say(locale, '到期', 'Expiry')} <Badge value={policy.expiry_state} /></span>}
    {policy.quota_action !== 'NONE' && <span>{say(locale, '配额', 'Quota')} <Badge value={policy.quota_state} /></span>}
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
          <span>{say(locale, '用户状态', 'User status')}<Badge value={status.user_status} /></span>
          <span>{say(locale, '周期已用', 'Cycle usage')}<strong>{bytes(status.used_bytes)}</strong></span>
          <span>{say(locale, '配额', 'Limit')}<strong>{status.traffic_limit_bytes !== undefined ? bytes(status.traffic_limit_bytes) : '—'}</strong></span>
          <span>{say(locale, '完整性', 'Integrity')}<Badge value={status.integrity} /></span>
          <span>{say(locale, '缺口', 'Gaps')}<strong>{status.gap_count}</strong></span>
          <span>{say(locale, '配额状态', 'Quota state')}<Badge value={status.quota_state} /></span>
        </div>}
        {status?.quota_state === 'INDETERMINATE' && <div className="inline-warning">{say(locale, '账本范围内存在流量缺口或未完整 epoch。未知流量不会被估算或补零，因此不会自动停用；缺口消除后才可能按配额执行。', 'The accounting window contains a traffic gap or incomplete epoch. Unknown traffic is never estimated or zero-filled, so automatic suspension is suppressed until the gap is resolved.')}</div>}
        <div className="policy-form">
          <label>{say(locale, '到期动作', 'Expiry action')}<select value={expiryAction} onChange={(event) => setExpiryAction(event.target.value)}><option value="NONE">NONE</option><option value="SUSPEND">SUSPEND</option></select></label>
          <label>{say(locale, '到期时间（UTC 保存）', 'Expiry time (stored UTC)')}<input type="datetime-local" value={expiry} disabled={clearExpiry} onChange={(event) => setExpiry(event.target.value)} /></label>
          <label className="check-line"><input type="checkbox" checked={clearExpiry} onChange={(event) => setClearExpiry(event.target.checked)} />{say(locale, '清除到期时间', 'Clear expiry')}</label>
          <label>{say(locale, '配额动作', 'Quota action')}<select value={quotaAction} onChange={(event) => setQuotaAction(event.target.value)}><option value="NONE">NONE</option><option value="SUSPEND">SUSPEND</option></select></label>
          <label>{say(locale, '流量上限（字节）', 'Traffic limit (bytes)')}<input type="number" min="0" value={limit} disabled={clearLimit} onChange={(event) => setLimit(event.target.value)} placeholder="10737418240" /></label>
          <label className="check-line"><input type="checkbox" checked={clearLimit} onChange={(event) => setClearLimit(event.target.checked)} />{say(locale, '清除流量上限', 'Clear limit')}</label>
        </div>
        <div className="subscription-toolbar"><span>{say(locale, '策略动作历史', 'Policy action history')}</span></div>
        <DataTable rows={actions} rowKey={(action) => action.id} searchValue={(action) => `${action.kind} ${action.state} ${action.trigger_key}`} searchPlaceholder={say(locale, '搜索策略动作', 'Search policy actions')} empty={say(locale, '暂无策略动作。', 'No policy action yet.')} labels={tableLabels(locale)} columns={[
          { id: 'kind', label: say(locale, '类型', 'Kind'), width: 180, hideable: false, sortValue: (action) => action.kind, render: (action) => action.kind },
          { id: 'state', label: say(locale, '状态', 'State'), width: 150, sortValue: (action) => action.state, render: (action) => <Badge value={action.state} /> },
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
  const [preview, setPreview] = useState<{ id: string; format: string; text: string; warnings: number } | null>(null)
  const [previewFormat, setPreviewFormat] = useState('links')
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
  async function rotate(token: SubscriptionToken) {
    if (!window.confirm(say(locale, '轮换后旧订阅地址立即失效，确定继续？', 'Rotating invalidates the old subscription URL immediately. Continue?'))) return
    setBusy(token.id); setError('')
    try { setCreated(await api.rotateSubscription(token.id)); await load() } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy('') }
  }
  async function revoke(token: SubscriptionToken) {
    if (!window.confirm(say(locale, '撤销后该订阅地址立即失效，确定继续？', 'Revoking invalidates this subscription URL immediately. Continue?'))) return
    setBusy(token.id); setError('')
    try { await api.revokeSubscription(token.id); await load() } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy('') }
  }
  async function showPreview(token: SubscriptionToken) {
    setBusy('preview-' + token.id); setError('')
    try {
      const result = await api.previewSubscription(token.id, previewFormat)
      setPreview({ id: token.id, format: previewFormat, text: result.text, warnings: result.warnings })
    } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy('') }
  }
  async function copy(value: string) {
    try { await navigator.clipboard.writeText(value) } catch { fail(say(locale, '无法写入剪贴板，请手动复制。', 'Clipboard access failed; copy manually.')) }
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
        { label: say(locale, '轮换', 'Rotate'), disabled: (token) => !!busy || status(token) !== 'ACTIVE', onClick: (token) => { void rotate(token) } },
        { label: say(locale, '预览', 'Preview'), disabled: (token) => !!busy || status(token) !== 'ACTIVE', onClick: (token) => { void showPreview(token) } },
        { label: say(locale, '撤销', 'Revoke'), danger: true, disabled: (token) => !!busy || status(token) !== 'ACTIVE', onClick: (token) => { void revoke(token) } },
      ]} columns={[
        { id: 'label', label: say(locale, '标签', 'Label'), width: 240, hideable: false, sortValue: (token) => token.label ?? '', render: (token) => <strong>{token.label || '—'}</strong> },
        { id: 'status', label: say(locale, '状态', 'Status'), width: 140, sortValue: (token) => status(token), render: (token) => <Badge value={status(token)} /> },
        { id: 'created', label: say(locale, '创建', 'Created'), width: 200, sortValue: (token) => token.created_at_ms, render: (token) => new Date(token.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
        { id: 'expires', label: say(locale, '到期', 'Expires'), width: 200, sortValue: (token) => token.expires_at_ms ?? 0, render: (token) => token.expires_at_ms ? new Date(token.expires_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') : '—' },
        { id: 'used', label: say(locale, '最近使用', 'Last used'), width: 200, sortValue: (token) => token.last_used_at_ms ?? 0, render: (token) => token.last_used_at_ms ? new Date(token.last_used_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') : '—' },
      ]} />
      <div className="preview-controls">
        <label>{say(locale, '预览格式', 'Preview format')}<select value={previewFormat} onChange={(event) => setPreviewFormat(event.target.value)}><option value="links">links</option><option value="netdock">netdock</option><option value="singbox">singbox</option><option value="clash">clash</option></select></label>
        {preview && <span>{say(locale, `预览：${preview.format} · 警告 ${preview.warnings}`, `Preview: ${preview.format} · ${preview.warnings} warnings`)}</span>}
      </div>
      {preview && <pre className="subscription-preview">{preview.text || say(locale, '（空订阅：缺少已发布的公网端点或用户不可用）', '(empty: no published endpoint or inactive user)')}</pre>}
    </div>
    <footer><button type="button" onClick={close}>{say(locale, '关闭', 'Close')}</button></footer>
  </div></div>
}

function Header({ title, sub, action }: { title: string; sub: string; action?: React.ReactNode }) {
  return <div className="page-head"><div><h1>{title}</h1></div>{action}</div>
}
function Metric({ icon, label, value }: { icon: React.ReactNode; label: string; value: string; detail: string }) {
  return <section className="metric"><span>{icon}</span><div><span className="metric-label">{label}</span><strong>{value}</strong></div></section>
}
function Badge({ value }: { value: string }) {
  const level = ['ACTIVE', 'ONLINE', 'IN_SYNC', 'HEALTHY', 'COMPLETE', 'COMPLETED', 'SUCCEEDED', 'VERIFIED', 'VALID'].includes(value) ? 'good'
    : ['FAILED', 'DEGRADED', 'REVOKED', 'DISABLED', 'REJECTED', 'ERROR'].includes(value) ? 'bad'
    : ['UNKNOWN', 'UNVERIFIABLE', 'INDETERMINATE', 'INCOMPLETE', 'OPEN'].includes(value) ? 'warn' : 'neutral'
  return <span className={`badge ${level}`}>{value}</span>
}
function LoadingRow({ colSpan, locale }: { colSpan: number; locale: Locale }) {
  return <tr><td colSpan={colSpan}><span className="inline-loading"><RefreshCw className="spin" size={15} />{say(locale, '加载中…', 'Loading…')}</span></td></tr>
}
function ErrorBlock({ message, retry, locale }: { message: string; retry: () => void; locale: Locale }) {
  return <div className="error-block" role="alert"><span>{message}</span><button onClick={retry}>{say(locale, '重试', 'Retry')}</button></div>
}
