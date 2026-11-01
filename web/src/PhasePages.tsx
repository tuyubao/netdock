import { FormEvent, useCallback, useEffect, useMemo, useState } from 'react'
import { Activity, AlertTriangle, ArrowDown, ArrowUp, Bell, Copy, Download, KeyRound, Network, Pencil, Plus, RefreshCw, RotateCcw, Server, ShieldCheck, Trash2, UserRound, X } from 'lucide-react'
import { api } from './api'
import { errorText, say } from './i18n'
import type { Admin, AgentCertificate, AgentCommand, CreatedSubscription, Deployment, DiagnosticRun, DiagnosticTarget, EnrollmentToken, Inbound, Locale, ManagedAdmin, ManagedUser, MonitorEvent, MonitorSummary, Node, PolicyAction, PolicyStatus, Revision, SubscriptionToken, SystemStatus, TrafficEntry, TrafficPoint, WebhookView } from './types'

const bytes = (n: number) => n < 1024 ? `${n} B` : n < 1048576 ? `${(n / 1024).toFixed(1)} KiB` : n < 1073741824 ? `${(n / 1048576).toFixed(1)} MiB` : `${(n / 1073741824).toFixed(2)} GiB`

export function OverviewPage({ locale, status, node, fail, onOpenEvents }: { locale: Locale; status: SystemStatus | null; node: string; fail: (message: string) => void; onOpenEvents: () => void }) {
  const [inbounds, setInbounds] = useState<Inbound[]>([])
  const [users, setUsers] = useState<ManagedUser[]>([])
  const [revisions, setRevisions] = useState<Revision[]>([])
  const [summary, setSummary] = useState<MonitorSummary | null>(null)
  const [busy, setBusy] = useState(true)
  const [error, setError] = useState('')
  const load = useCallback(() => {
    if (!node) { setBusy(false); return }
    setBusy(true); setError('')
    Promise.all([api.inbounds(node), api.users(node), api.revisions(node), api.monitorSummary()])
      .then(([a, b, c, s]) => { setInbounds(a.inbounds); setUsers(b.users); setRevisions(c.revisions); setSummary(s) })
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setBusy(false))
  }, [node, fail, locale])
  useEffect(load, [load])
  const active = revisions.find((revision) => revision.state === 'ACTIVE')
  const healthy = !!status?.readiness.ready && !!status.core.running
  return <>
    <Header title={say(locale, '概述', 'Overview')} sub={say(locale, 'Xray 与 NetDock 的实时管理概览。', 'Live management overview for Xray and NetDock.')}
      action={<button className="table-button" onClick={load} disabled={busy}><RefreshCw size={15} className={busy ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>} />
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    <div className="metric-grid">
      <Metric icon={<Server />} label={say(locale, '入站', 'Inbounds')} value={busy ? '—' : String(inbounds.length)} detail={say(locale, `${inbounds.filter((item) => item.enabled).length} 个已启用`, `${inbounds.filter((item) => item.enabled).length} enabled`)} />
      <Metric icon={<UserRound />} label={say(locale, '用户', 'Users')} value={busy ? '—' : String(users.length)} detail={say(locale, `${users.filter((item) => item.status === 'ACTIVE').length} 个 ACTIVE`, `${users.filter((item) => item.status === 'ACTIVE').length} active`)} />
      <Metric icon={<ShieldCheck />} label={say(locale, '就绪状态', 'Readiness')} value={status ? (healthy ? say(locale, '健康', 'Healthy') : say(locale, '异常', 'Degraded')) : '—'} detail={status?.readiness.reason || say(locale, `Observed generation ${status?.observed_generation ?? '—'}`, `Observed generation ${status?.observed_generation ?? '—'}`)} />
      <Metric icon={<RotateCcw />} label={say(locale, '活动版本', 'Active revision')} value={active ? `#${active.generation}` : '—'} detail={active?.content_sha256.slice(0, 12) || say(locale, '暂无发布', 'No release')} />
    </div>
    <div className="overview-grid">
      <section className="panel summary-panel">
        <h2>{say(locale, '同步状态', 'Synchronization')}</h2>
        <div className="generation"><span>Desired<strong>{status?.desired_generation ?? '—'}</strong></span><i /><span>Observed<strong>{status?.observed_generation ?? '—'}</strong></span></div>
        <p>{status && status.desired_generation === status.observed_generation ? say(locale, '期望状态与已观察状态一致。', 'Desired and observed generation match.') : say(locale, '运行状态尚未追上期望状态。', 'Runtime has not reached the desired state.')}</p>
        <div className="summary-facts">
          <span>{say(locale, '核心版本', 'Core version')}<strong>{status?.core.version || '—'}</strong></span>
          <span>{say(locale, '流量缺口', 'Traffic gaps')}<strong>{status?.traffic.open_gaps ?? '—'}</strong></span>
          <span>{say(locale, 'Worker', 'Workers')}<strong>{status ? `${status.workers.filter((worker) => worker.healthy).length}/${status.workers.length}` : '—'}</strong></span>
        </div>
      </section>
      <section className="panel summary-panel">
        <h2>{say(locale, '最近版本', 'Recent revisions')}</h2>
        {busy && <div className="inline-loading"><RefreshCw className="spin" size={15} />{say(locale, '加载中…', 'Loading…')}</div>}
        {!busy && revisions.length === 0 && <div className="empty compact">{say(locale, '暂无 Revision。', 'No revisions yet.')}</div>}
        {revisions.slice(0, 4).map((revision) => <div className="summary-row" key={revision.id}>
          <span className={`status-dot ${revision.state === 'ACTIVE' ? '' : 'muted'}`} />
          <strong>Generation {revision.generation}</strong><span>{revision.kind}</span><small>{new Date(revision.created_at_ms).toLocaleString()}</small>
        </div>)}
      </section>
    </div>
    <section className="panel events-panel">
      <div className="section-title"><div><h2>{say(locale, '监控事件', 'Monitor events')}</h2><p>{say(locale, '未解决事件不会被 HTTP 存活掩盖。', 'Unresolved events cannot be masked by HTTP liveness.')}</p></div><button className="table-button" onClick={onOpenEvents}><Bell size={15} />{say(locale, '查看事件', 'View events')}</button></div>
      <div className="event-counters">
        <span><strong>{summary?.unresolved ?? '—'}</strong>{say(locale, '未解决', 'Unresolved')}</span>
        <span className={summary?.critical ? 'critical' : ''}><strong>{summary?.critical ?? '—'}</strong>CRITICAL</span>
        <span><strong>{summary?.warning ?? '—'}</strong>WARNING</span>
        <span><strong>{summary?.acknowledged ?? '—'}</strong>{say(locale, '已确认', 'Acknowledged')}</span>
        <span><strong>{status?.traffic.open_gaps ?? '—'}</strong>{say(locale, '流量缺口', 'Traffic gaps')}</span>
      </div>
    </section>
  </>
}

export function UsersPage({ locale, node, role, fail }: { locale: Locale; node: string; role: Admin['role']; fail: (message: string) => void }) {
  const [items, setItems] = useState<ManagedUser[]>([])
  const [inbounds, setInbounds] = useState<Inbound[]>([])
  const [runtime, setRuntime] = useState(true)
  const [reason, setReason] = useState('')
  const [form, setForm] = useState(false)
  const [subscriptionUser, setSubscriptionUser] = useState<ManagedUser | null>(null)
  const [policyUser, setPolicyUser] = useState<ManagedUser | null>(null)
  const [policies, setPolicies] = useState<Record<string, PolicyStatus>>({})
  const [busy, setBusy] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const canWrite = role !== 'VIEWER'
  const load = useCallback(() => {
    setLoading(true); setError('')
    Promise.all([api.users(node), api.inbounds(), api.policies()])
      .then(([u, i, p]) => {
        setItems(u.users); setRuntime(u.runtime_available); setReason(u.readiness_reason); setInbounds(i.inbounds)
        const byUser: Record<string, PolicyStatus> = {}
        for (const policy of p.policies) byUser[policy.user_id] = policy
        setPolicies(byUser)
      })
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setLoading(false))
  }, [node, fail, locale])
  useEffect(load, [load])

  async function action(user: ManagedUser, name: 'suspend' | 'resume' | 'revoke' | 'rotate') {
    let body: unknown
    if (name === 'rotate') {
      const secret = window.prompt(say(locale, '输入新的用户凭据（不会回显）。', 'Enter the new user credential (not echoed).'))
      if (!secret) return
      body = { secret }
    }
    if (name === 'revoke' && !window.confirm(say(locale, `撤销 ${user.display_name} 的新连接权限？`, `Revoke new connections for ${user.display_name}?`))) return
    setBusy(user.id + name)
    try { await api.userAction(user.id, name, body); await load() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }

  return <>
    <Header title={say(locale, '用户管理', 'User management')} sub={say(locale, '管理期望凭据状态，并查看权威运行态同步结果。操作是异步的，完成前不会标记为成功。', 'Manage desired credentials and inspect authoritative runtime synchronization. Mutations are asynchronous and never reported complete early.')}
      action={canWrite ? <button className="primary" disabled={inbounds.length === 0} title={inbounds.length === 0 ? say(locale, '请先创建入站', 'Create an inbound first') : undefined} onClick={() => setForm(true)}><Plus size={17} />{say(locale, '添加用户', 'Add user')}</button> : undefined} />
    {!canWrite && <div className="read-only-note">{say(locale, '只读角色不能创建、暂停、恢复、轮换或撤销用户。', 'A viewer cannot create, suspend, resume, rotate or revoke users.')}</div>}
    {!runtime && <div className="inline-warning">{say(locale, '权威运行状态不可用：', 'Authoritative runtime unavailable: ')}{reason || say(locale, '未提供原因', 'no reason provided')}</div>}
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    <section className="panel">
      <div className="table-wrap"><table>
        <thead><tr><th>{say(locale, '用户', 'User')}</th><th>{say(locale, '状态', 'Status')}</th><th>{say(locale, '入站 / 凭据', 'Inbound / credentials')}</th><th>{say(locale, '同步', 'Sync')}</th><th>{say(locale, '验证', 'Verification')}</th><th>{say(locale, '策略', 'Policy')}</th><th /></tr></thead>
        <tbody>
          {loading ? <LoadingRow colSpan={6} locale={locale} /> : items.map((user) => <tr key={user.id}>
            <td><strong>{user.display_name}</strong><small className="mono">{user.id}</small></td>
            <td><Badge value={user.status} /></td>
            <td>{user.credentials.length === 0 ? '—' : <ul className="cred-list">{user.credentials.map((credential) => <li key={credential.id}>
              <strong>{inbounds.find((inbound) => inbound.id === credential.inbound_id)?.tag || credential.inbound_id}</strong>
              <small>{credential.protocol} · {credential.desired_present ? say(locale, '期望存在', 'desired present') : say(locale, '期望移除', 'desired absent')}</small>
            </li>)}</ul>}</td>
            <td>{user.credentials.length === 0 ? '—' : user.credentials.map((credential) => <div key={credential.id}><Badge value={credential.sync_state} /></div>)}</td>
            <td>{user.credentials.length === 0 ? '—' : user.credentials.map((credential) => <div key={credential.id}><Badge value={credential.credential_verified} /></div>)}</td>
            <td><PolicySummary locale={locale} policy={policies[user.id]} /></td>
            <td className="row-actions">{canWrite && user.credentials.length > 0 && <>{user.status === 'ACTIVE'
              ? <button disabled={!!busy} onClick={() => { void action(user, 'suspend') }}>{say(locale, '暂停', 'Suspend')}</button>
              : <button disabled={!!busy} onClick={() => { void action(user, 'resume') }}>{say(locale, '恢复', 'Resume')}</button>}
              <button disabled={!!busy} onClick={() => { void action(user, 'rotate') }}>{say(locale, '轮换', 'Rotate')}</button>
              <button className="danger" disabled={!!busy || user.status === 'REVOKED'} onClick={() => { void action(user, 'revoke') }}>{say(locale, '撤销', 'Revoke')}</button>
              <button disabled={!!busy} onClick={() => setSubscriptionUser(user)}><KeyRound size={14} />{say(locale, '订阅', 'Subscription')}</button>
              <button disabled={!!busy} onClick={() => setPolicyUser(user)}><ShieldCheck size={14} />{say(locale, '策略', 'Policy')}</button>
            </>}</td>
          </tr>)}
        </tbody>
      </table>{!loading && !items.length && <div className="empty">{say(locale, '暂无用户。', 'No users yet.')}</div>}</div>
    </section>
    {form && <UserForm locale={locale} node={node} inbounds={inbounds} close={() => setForm(false)} saved={() => { setForm(false); load() }} fail={fail} />}
    {subscriptionUser && <SubscriptionModal locale={locale} user={subscriptionUser} close={() => setSubscriptionUser(null)} fail={fail} />}
    {policyUser && <PolicyModal locale={locale} user={policyUser} close={() => setPolicyUser(null)} fail={fail} saved={load} />}
  </>
}

function UserForm({ locale, node, inbounds, close, saved, fail }: { locale: Locale; node: string; inbounds: Inbound[]; close: () => void; saved: () => void; fail: (message: string) => void }) {
  const [name, setName] = useState('')
  const [inbound, setInbound] = useState(inbounds[0]?.id ?? '')
  const [secret, setSecret] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const selected = inbounds.find((item) => item.id === inbound)
  async function submit(event: FormEvent) {
    event.preventDefault()
    setBusy(true); setError('')
    try {
      await api.createUser({ ...(node ? { node_id: node } : {}), inbound_id: inbound, display_name: name.trim(), protocol: selected?.protocol ?? 'TROJAN', secret })
      saved()
    } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy(false) }
  }
  return <div className="modal-backdrop"><form className="modal narrow" onSubmit={submit}>
    <header><h2>{say(locale, '添加用户', 'Add user')}</h2><button type="button" onClick={close}><X /></button></header>
    <div className="form-stack">
      <label>{say(locale, '显示名称', 'Display name')}<input required value={name} onChange={(event) => setName(event.target.value)} /></label>
      <label>{say(locale, '入站', 'Inbound')}<select required value={inbound} onChange={(event) => setInbound(event.target.value)}>{inbounds.map((item) => <option value={item.id} key={item.id}>{item.tag} · {item.protocol}</option>)}</select></label>
      <label>{say(locale, '凭据', 'Credential')}<input required type="password" autoComplete="new-password" value={secret} onChange={(event) => setSecret(event.target.value)} /></label>
      {error && <div className="form-error" role="alert">{error}</div>}
    </div>
    <footer><button type="button" onClick={close}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{busy ? say(locale, '保存中…', 'Saving…') : say(locale, '保存', 'Save')}</button></footer>
  </form></div>
}

export function TrafficPage({ locale, node, fail }: { locale: Locale; node: string; fail: (message: string) => void }) {
  const [points, setPoints] = useState<TrafficPoint[]>([])
  const [ranking, setRanking] = useState<TrafficEntry[]>([])
  const [integrity, setIntegrity] = useState('UNKNOWN')
  const [gaps, setGaps] = useState<number>(0)
  const [range, setRange] = useState(24)
  const [refresh, setRefresh] = useState(0)
  const [busy, setBusy] = useState(true)
  const [error, setError] = useState('')
  const window = useMemo(() => { const until = Date.now(); return { until, since: until - range * 3600000 } }, [range, refresh])
  const load = useCallback(() => {
    if (!node) { setBusy(false); return }
    setBusy(true); setError('')
    Promise.all([api.trafficSeries(node, window.since, window.until), api.trafficRanking(node, window.since, window.until)])
      .then(([series, rank]) => { setPoints(series.points ?? []); setRanking(rank.entries ?? []); setIntegrity(series.integrity ?? 'UNKNOWN'); setGaps(series.gaps?.length ?? 0) })
      .catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setBusy(false))
  }, [node, window, fail, locale])
  useEffect(load, [load])
  const max = Math.max(1, ...points.map((point) => point.uplink_bytes + point.downlink_bytes))
  return <>
    <Header title={say(locale, '流量分析', 'Traffic analytics')} sub={say(locale, '只展示 append-only 账本数据；缺口不会被估算或补零。', 'Ledgered traffic only; gaps are never estimated or filled with zero.')}
      action={<div className="head-actions">
        <select value={range} onChange={(event) => setRange(Number(event.target.value))}><option value={24}>{say(locale, '24 小时', '24 hours')}</option><option value={168}>{say(locale, '7 天', '7 days')}</option><option value={720}>{say(locale, '30 天', '30 days')}</option></select>
        <button className="table-button" onClick={() => { setRefresh((value) => value + 1) }} disabled={busy}><RefreshCw size={15} className={busy ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>
        <a className={`button-link ${node ? '' : 'disabled'}`} href={node ? api.trafficExportURL(node, window.since, window.until) : undefined}><Download size={16} />{say(locale, '导出 CSV', 'Export CSV')}</a>
      </div>} />
    {!node && <div className="inline-warning">{say(locale, '正在等待节点标识…', 'Waiting for the node identifier…')}</div>}
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    <div className="integrity-strip"><span>{say(locale, '账本完整性', 'Ledger integrity')}<Badge value={integrity} /></span><small>{say(locale, `重叠 epoch 的缺口：${gaps}`, `Gaps overlapping the window: ${gaps}`)}</small></div>
    <section className="panel chart-panel">
      <h2>{say(locale, '上下行流量', 'Uplink and downlink')}</h2>
      <div className="chart-legend"><span><i className="up" />Uplink</span><span><i className="down" />Downlink</span></div>
      <svg className="traffic-chart" viewBox="0 0 900 260" preserveAspectRatio="none">
        {points.map((point, index) => {
          const width = 860 / Math.max(points.length, 1)
          const up = point.uplink_bytes / max * 210
          const down = point.downlink_bytes / max * 210
          return <g key={point.bucket_start_ms}><title>{new Date(point.bucket_start_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en')} · ↑ {bytes(point.uplink_bytes)} ↓ {bytes(point.downlink_bytes)}</title>
            <rect x={20 + index * width} y={235 - up} width={Math.max(2, width * 0.32)} height={up} className="bar-up" />
            <rect x={20 + index * width + width * 0.34} y={235 - down} width={Math.max(2, width * 0.32)} height={down} className="bar-down" />
          </g>
        })}
        <line x1="15" y1="235" x2="885" y2="235" />
      </svg>
      {busy && <div className="inline-loading"><RefreshCw className="spin" size={15} />{say(locale, '加载中…', 'Loading…')}</div>}
      {!busy && !points.length && <div className="empty">{say(locale, '该时间范围内没有账本数据。', 'No ledger data in this window.')}</div>}
    </section>
    <section className="panel">
      <div className="section-title"><h2>{say(locale, '用户排行', 'User ranking')}</h2><p>{say(locale, '按用户聚合；未观察到的流量不参与估算。', 'Aggregated per user; unobserved traffic is never estimated.')}</p></div>
      <table>
        <thead><tr><th>#</th><th>{say(locale, '用户', 'User')}</th><th><ArrowUp size={14} /> Uplink</th><th><ArrowDown size={14} /> Downlink</th><th>Total</th></tr></thead>
        <tbody>{busy ? <LoadingRow colSpan={5} locale={locale} /> : ranking.map((entry, index) => <tr key={entry.user_id}>
          <td>{index + 1}</td><td><strong>{entry.display_name}</strong><small className="mono">{entry.user_id}</small></td>
          <td>{bytes(entry.uplink_bytes)}</td><td>{bytes(entry.downlink_bytes)}</td><td><strong>{bytes(entry.total_bytes)}</strong></td>
        </tr>)}</tbody>
      </table>
      {!busy && !ranking.length && <div className="empty">{say(locale, '该时间范围内没有用户流量。', 'No user traffic in this window.')}</div>}
    </section>
  </>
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
  const canWrite = role !== 'VIEWER'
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
      <div className="table-wrap"><table>
        <thead><tr><th>{say(locale, '严重度', 'Severity')}</th><th>{say(locale, '状态', 'State')}</th><th>{say(locale, '来源', 'Source')}</th><th>{say(locale, '事件', 'Event')}</th><th>{say(locale, '次数', 'Count')}</th><th>{say(locale, '最近', 'Last seen')}</th><th /></tr></thead>
        <tbody>{loading ? <LoadingRow colSpan={7} locale={locale} /> : events.map((event) => <tr key={event.id}>
          <td><Badge value={event.severity} /></td>
          <td><Badge value={event.state} /></td>
          <td><strong>{event.kind}</strong><small className="mono">{event.resource_type}{event.resource_id ? ` · ${event.resource_id}` : ''}</small></td>
          <td><strong>{event.title}</strong><small className="mono">{event.fingerprint}</small></td>
          <td>{event.occurrence_count}</td>
          <td>{new Date(event.last_seen_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en')}</td>
          <td className="row-actions">{canWrite && event.state === 'OPEN' && <button disabled={!!busy} onClick={() => { void acknowledge(event) }}>{say(locale, '确认', 'Acknowledge')}</button>}</td>
        </tr>)}</tbody>
      </table>{!loading && !events.length && <div className="empty">{say(locale, '没有符合条件的事件。', 'No event matches these filters.')}</div>}</div>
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
        <p className="form-help">{say(locale, '仅允许 HTTPS 公网目标；拒绝 loopback、私网、链路本地、CGNAT 与元数据地址，DNS 在投递时重新校验，禁止重定向。签名使用 HMAC-SHA-256(timestamp.body)。', 'Only public HTTPS targets are allowed. Loopback, private, link-local, CGNAT and metadata addresses are rejected; DNS is re-checked at delivery and redirects are disabled. Signing uses HMAC-SHA-256(timestamp.body).')}</p>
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



export function NodesPage({ locale, role, selected, onSelect, onChanged, fail }: { locale: Locale; role: Admin['role']; selected: string; onSelect: (id: string) => void; onChanged: () => void; fail: (message: string) => void }) {
  const [nodes, setNodes] = useState<Node[]>([])
  const [status, setStatus] = useState<{ node: Node; traffic: { open_gaps: number }; deployment?: Deployment } | null>(null)
  const [certificates, setCertificates] = useState<AgentCertificate[]>([])
  const [enrollments, setEnrollments] = useState<EnrollmentToken[]>([])
  const [commands, setCommands] = useState<AgentCommand[]>([])
  const [busy, setBusy] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [form, setForm] = useState<Node | null | undefined>(undefined)
  const [enrollFor, setEnrollFor] = useState<Node | null>(null)
  const [notice, setNotice] = useState('')
  const canIdentity = role === 'OWNER'
  const canOperate = role !== 'VIEWER'
  const load = useCallback(() => {
    setLoading(true); setError('')
    api.controlNodes().then((result) => {
      setNodes(result.nodes)
      const target = selected || result.nodes[0]?.id || ''
      if (!selected && target) onSelect(target)
      if (target) {
        Promise.all([
          api.nodeStatus(target), api.certificates(target),
          canIdentity ? api.enrollmentTokens(target) : Promise.resolve({ enrollments: [] }),
          api.commands(target),
        ]).then(([nodeStatus, certs, enroll, cmds]) => {
          setStatus(nodeStatus); setCertificates(certs.certificates)
          setEnrollments(enroll.enrollments); setCommands(cmds.commands)
        }).catch((cause) => setError(errorText(locale, cause)))
      }
    }).catch((cause) => { const text = errorText(locale, cause); setError(text); fail(text) })
      .finally(() => setLoading(false))
  }, [selected, onSelect, canIdentity, fail, locale])
  useEffect(load, [load])

  async function remove(node: Node) {
    if (!window.confirm(say(locale, `删除节点 ${node.name}？`, `Delete node ${node.name}?`))) return
    setBusy(node.id)
    try { await api.deleteControlNode(node.id); onChanged(); load() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  async function revoke(cert: AgentCertificate) {
    if (!window.confirm(say(locale, `吊销证书 ${cert.serial}？`, `Revoke certificate ${cert.serial}?`))) return
    setBusy(cert.serial)
    try { await api.revokeCertificate(cert.node_id, cert.serial); load() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  async function operate(kind: 'observe' | 'reconcile' | 'restart') {
    if (!selected) return
    setBusy(kind); setNotice('')
    try {
      const accepted = kind === 'observe' ? await api.remoteObserve(selected)
        : kind === 'reconcile' ? await api.remoteReconcile(selected) : await api.remoteRestart(selected)
      setNotice(say(locale, `已接受命令 ${accepted.command_id}（202），状态将在命令历史中收敛。`, `Command ${accepted.command_id} accepted (202); state converges in the command history.`))
      load()
    } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy('') }
  }
  return <>
    <Header title={say(locale, '节点与 Agent', 'Nodes & Agents')} sub={say(locale, '节点身份、Agent 心跳、证书、命令与流量完整性。所有资源显示明确的节点范围。', 'Node identity, Agent heartbeat, certificates, commands and traffic integrity. Every resource is explicitly node-scoped.')}
      action={<div className="head-actions"><button className="table-button" onClick={load} disabled={loading}><RefreshCw size={15} className={loading ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>{canIdentity && <button className="primary" onClick={() => setForm(null)}><Plus size={16} />{say(locale, '添加节点', 'Add node')}</button>}</div>} />
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    {notice && <div className="save-note">{notice}</div>}
    <section className="panel">
      <div className="table-wrap"><table>
        <thead><tr><th>{say(locale, '节点', 'Node')}</th><th>{say(locale, '公网地址', 'Public endpoint')}</th><th>{say(locale, 'Agent', 'Agent')}</th><th>Generation</th><th>{say(locale, '最近心跳', 'Last heartbeat')}</th><th /></tr></thead>
        <tbody>{loading ? <LoadingRow colSpan={6} locale={locale} /> : nodes.map((node) => <tr key={node.id} className={node.id === selected ? 'selected-row' : ''} onClick={() => onSelect(node.id)}>
          <td><strong>{node.name}</strong><small className="mono">{node.id}</small></td>
          <td><span>{node.advertised_host || '—'}</span></td>
          <td><Badge value={node.agent_status || 'UNKNOWN'} /><small>{node.agent_version || ''}</small></td>
          <td>{node.desired_generation} / {node.observed_generation}</td>
          <td>{node.last_seen_at_ms ? new Date(node.last_seen_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') : '—'}</td>
          <td className="row-actions">{canIdentity && <><button disabled={!!busy} onClick={(event) => { event.stopPropagation(); setForm(node) }}><Pencil size={14} /></button><button className="danger" disabled={!!busy} onClick={(event) => { event.stopPropagation(); void remove(node) }}><Trash2 size={15} /></button><button disabled={!!busy} onClick={(event) => { event.stopPropagation(); setEnrollFor(node) }}><KeyRound size={14} />{say(locale, '注册', 'Enroll')}</button></>}</td>
        </tr>)}</tbody>
      </table>{!loading && !nodes.length && <div className="empty">{say(locale, '暂无节点。', 'No nodes yet.')}</div>}</div>
    </section>
    {selected && status && <div className="overview-grid">
      <section className="panel summary-panel">
        <h2>{status.node.name} · {say(locale, 'Agent 状态', 'Agent status')}</h2>
        <div className="policy-status">
          <span>Agent<Badge value={status.node.agent_status || 'UNKNOWN'} /></span>
          <span>{say(locale, '版本', 'Version')}<strong>{status.node.agent_version || '—'}</strong></span>
          <span>{say(locale, '流量缺口', 'Traffic gaps')}<strong>{status.traffic.open_gaps}</strong></span>
          <span>{say(locale, '最近发布', 'Latest delivery')}<strong>{status.deployment?.state || '—'}</strong></span>
        </div>
        {canOperate ? <div className="head-actions">
          <button className="table-button" disabled={!!busy} onClick={() => { void operate('observe') }}>{busy === 'observe' ? <RefreshCw className="spin" size={15} /> : <Activity size={15} />}Observe</button>
          <button className="table-button" disabled={!!busy} onClick={() => { void operate('reconcile') }}><RefreshCw size={15} />{say(locale, '对账', 'Reconcile')}</button>
          <button className="danger-button" disabled={!!busy} onClick={() => { void operate('restart') }}><RotateCcw size={15} />{say(locale, '重启核心', 'Restart core')}</button>
        </div> : <div className="read-only-note inline">{say(locale, '只读角色不能执行 Agent 操作。', 'A viewer cannot run Agent operations.')}</div>}
      </section>
      <section className="panel summary-panel">
        <h2>{say(locale, '证书', 'Certificates')}</h2>
        {certificates.length === 0 ? <div className="empty compact">{say(locale, '尚无 Agent 证书。', 'No Agent certificate yet.')}</div> : <div className="cred-list">{certificates.map((cert) => <div key={cert.id} className="summary-row node-cert-row">
          <span className={`status-dot ${cert.revoked_at_ms ? 'bad' : ''}`} />
          <strong className="mono">{cert.serial}</strong>
          <span>{cert.revoked_at_ms ? 'REVOKED' : cert.not_after_ms < Date.now() ? 'EXPIRED' : 'ACTIVE'}</span>
          <small>{new Date(cert.not_after_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en')}</small>
          {canIdentity && !cert.revoked_at_ms && <button className="table-button" onClick={() => { void revoke(cert) }}>{say(locale, '吊销', 'Revoke')}</button>}
        </div>)}</div>}
      </section>
    </div>}
    {selected && <section className="panel">
      <div className="section-title"><h2>{say(locale, '命令历史', 'Command history')}</h2><p>{say(locale, '载荷与结果不在列表中返回；202 只表示命令已入队。', 'Payloads and results are not returned in the list; 202 only means the command was enqueued.')}</p></div>
      <div className="table-wrap"><table>
        <thead><tr><th>Type</th><th>{say(locale, '状态', 'State')}</th><th>Generation</th><th>Fencing</th><th>{say(locale, '尝试', 'Attempts')}</th><th>{say(locale, '创建', 'Created')}</th><th>{say(locale, '错误', 'Error')}</th></tr></thead>
        <tbody>{commands.length === 0 ? <tr><td colSpan={7}><div className="empty compact">{say(locale, '暂无命令。', 'No command yet.')}</div></td></tr> : commands.map((command) => <tr key={command.id}>
          <td><strong>{command.type}</strong><small className="mono">{command.id}</small></td>
          <td><Badge value={command.state} /></td><td>{command.generation}</td><td>{command.fencing_token}</td><td>{command.attempts}</td>
          <td>{new Date(command.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en')}</td><td>{command.error_code || '—'}</td>
        </tr>)}</tbody>
      </table></div>
    </section>}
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
      <p className="form-help">{say(locale, '节点 ID 在创建后保持稳定；原地升级与重新 enrollment 不会改变它。', 'Node identity is stable after creation; in-place upgrades and re-enrollment do not change it.')}</p>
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
      {token && <div className="secret-once"><strong>{say(locale, '一次性注册 token', 'One-time enrollment token')}</strong><p>{say(locale, '只显示一次。Agent 使用它生成 CSR 并换取短期客户端证书；私钥永不离开 Agent。', 'Shown once. The Agent exchanges it for a short-lived client certificate after generating a local key and CSR.')}</p>
        <div className="secret-row"><code>{token}</code><button onClick={() => { void copy(token) }}><Copy size={15} />{say(locale, '复制', 'Copy')}</button></div></div>}
      <div className="subscription-toolbar"><span>{say(locale, '注册 token 历史', 'Enrollment token history')}</span><button className="table-button" onClick={load}>{say(locale, '刷新', 'Refresh')}</button></div>
      {items.length === 0 ? <div className="empty compact">{say(locale, '暂无注册 token。', 'No enrollment token.')}</div> : <div className="table-wrap"><table>
        <thead><tr><th>{say(locale, '标签', 'Label')}</th><th>{say(locale, '状态', 'Status')}</th><th>{say(locale, '到期', 'Expires')}</th><th /></tr></thead>
        <tbody>{items.map((item) => <tr key={item.id}>
          <td><strong>{item.label || '—'}</strong><small className="mono">{item.id}</small></td>
          <td><Badge value={item.revoked_at_ms ? 'REVOKED' : item.used_at_ms ? 'USED' : item.expires_at_ms <= Date.now() ? 'EXPIRED' : 'ACTIVE'} /></td>
          <td>{new Date(item.expires_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en')}</td>
          <td>{!item.used_at_ms && !item.revoked_at_ms && <button className="table-button" onClick={() => { void revoke(item) }}>{say(locale, '撤销', 'Revoke')}</button>}</td>
        </tr>)}</tbody>
      </table></div>}
    </div>
    <footer><button type="button" onClick={close}>{say(locale, '关闭', 'Close')}</button></footer>
  </div></div>
}

export function DiagnosticsPage({ locale, node, role, fail }: { locale: Locale; node: string; role: Admin['role']; fail: (message: string) => void }) {
  const canRun = role !== 'VIEWER'
  const [targets, setTargets] = useState<DiagnosticTarget[]>([])
  const [history, setHistory] = useState<DiagnosticRun[]>([])
  const [selectedNode, setSelectedNode] = useState(node)
  const [selectedInbound, setSelectedInbound] = useState('')
  const [kind, setKind] = useState('DNS_RESOLVE')
  const [run, setRun] = useState<DiagnosticRun | null>(null)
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
    setBusy(true); setError('')
    try {
      const result = await api.runDiagnostic(kind, selectedNode, needsInbound ? selectedInbound : undefined)
      setRun(result); await load()
    } catch (cause) { const text = errorText(locale, cause); setError(text); fail(text) } finally { setBusy(false) }
  }
  return <>
    <Header title={say(locale, '网络诊断', 'Network diagnostics')} sub={say(locale, '仅执行固定动作；目标来自受控节点/入站配置。超时 10 秒，有并发上限，结果与审计不含凭据。', 'Fixed actions only. Targets come from controlled node/inbound configuration. Ten-second timeout, bounded concurrency, credential-free results and audits.')} action={<button className="table-button" onClick={load} disabled={loading}><RefreshCw size={15} className={loading ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>} />
    {error && <ErrorBlock message={error} retry={load} locale={locale} />}
    <section className="panel diagnostic-form-panel">
      <form className="diagnostic-form" onSubmit={submit}>
        <label>{say(locale, '节点', 'Node')}<select value={selectedNode} onChange={(event) => { setSelectedNode(event.target.value); setSelectedInbound('') }}>{nodes.map((item) => <option key={item.node_id} value={item.node_id}>{item.node_name} · {item.advertised_host || say(locale, '未发布', 'unpublished')}</option>)}</select></label>
        <label>{say(locale, '动作', 'Action')}<select value={kind} onChange={(event) => setKind(event.target.value)}><option value="DNS_RESOLVE">DNS_RESOLVE</option><option value="TCP_CONNECT">TCP_CONNECT</option><option value="TLS_HANDSHAKE">TLS_HANDSHAKE</option><option value="XRAY_API_PROBE">XRAY_API_PROBE</option><option value="PROTOCOL_CANARY">PROTOCOL_CANARY</option></select></label>
        <label>{say(locale, '入站', 'Inbound')}<select value={selectedInbound} disabled={!needsInbound} onChange={(event) => setSelectedInbound(event.target.value)}><option value="">{needsInbound ? say(locale, '请选择', 'Select') : say(locale, '不需要', 'Not required')}</option>{inbounds.map((item) => <option key={item.inbound_id} value={item.inbound_id}>{item.inbound_tag} · {item.advertised_host}:{item.advertised_port}</option>)}</select></label>
        <button className="primary" disabled={!canRun || busy || !selectedNode || (needsInbound && !selectedInbound)}>{busy ? <RefreshCw className="spin" size={15} /> : <Activity size={15} />}{say(locale, '运行诊断', 'Run diagnostic')}</button>
      </form>
      <p className="form-help">{say(locale, 'TCP/TLS 使用显式 advertised_host + advertised_port；PROTOCOL_CANARY 只对本地监听做 TLS/ALPN 握手，不验证用户凭据；XRAY_API_PROBE 只访问固定 127.0.0.1:10085。', 'TCP/TLS use the explicit advertised_host + advertised_port. PROTOCOL_CANARY performs a local TLS/ALPN handshake only and does not authenticate credentials. XRAY_API_PROBE only reaches the fixed 127.0.0.1:10085.')}</p>
      {!canRun && <div className="read-only-note inline">{say(locale, '只读角色可以查看目标与历史，不能运行诊断。', 'A viewer can inspect targets and history but cannot run diagnostics.')}</div>}
    </section>
    {run && <section className="panel">
      <div className="section-title"><div><h2>{say(locale, '本次结果', 'Latest result')}</h2><p>{run.kind} · {run.id}</p></div><Badge value={run.state} /></div>
      <div className="diagnostic-results">{run.results.map((result) => <div key={result.name} className={result.ok ? 'diag-ok' : 'diag-bad'}>
        <span className={`status-dot ${result.ok ? '' : 'bad'}`} />
        <strong>{result.name}</strong>
        <span>{result.ok ? say(locale, '通过', 'Passed') : result.code || say(locale, '失败', 'Failed')}</span>
        <small>{result.duration_ms} ms</small>
        <p>{result.detail}</p>
      </div>)}</div>
    </section>}
    <section className="panel">
      <div className="section-title"><h2>{say(locale, '诊断历史', 'Diagnostic history')}</h2><p>{say(locale, '最多 50 条；结果已归一化并脱敏。', 'Up to 50 runs; normalized and credential-free.')}</p></div>
      <div className="table-wrap"><table>
        <thead><tr><th>{say(locale, '时间', 'Time')}</th><th>Kind</th><th>{say(locale, '状态', 'State')}</th><th>{say(locale, '耗时', 'Duration')}</th><th>{say(locale, '错误', 'Error')}</th></tr></thead>
        <tbody>{loading ? <LoadingRow colSpan={5} locale={locale} /> : history.map((item) => <tr key={item.id}>
          <td>{new Date(item.started_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en')}</td>
          <td>{item.kind}</td><td><Badge value={item.state} /></td>
          <td>{item.finished_at_ms - item.started_at_ms} ms</td><td>{item.error_code || '—'}</td>
        </tr>)}</tbody>
      </table>{!loading && !history.length && <div className="empty">{say(locale, '暂无诊断记录。', 'No diagnostic run yet.')}</div>}</div>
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
  const canWrite = role !== 'VIEWER'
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
        <div><h2>{say(locale, '配置版本', 'Configuration revisions')}</h2><p>{agentManaged ? say(locale, 'Agent 节点远程发布返回 202，只有在 Control 收到权威观察后才变为 ACTIVE。', 'Agent deployments return 202 and become ACTIVE only after Control receives an authoritative observation.') : say(locale, '不可变 Revision、受控发布与回滚。发布从当前 desired state 渲染，不使用原始草稿。', 'Immutable revisions, controlled deployments and rollback. Publishing renders the current desired state, not the raw draft.')}</p></div>
        {canWrite && <div className="head-actions"><button className="table-button" onClick={load} disabled={!!busy}><RefreshCw size={15} className={busy === 'load' ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>
          <button className="primary" disabled={!!busy || !node} onClick={() => { void deploy() }}>{busy === 'deploy' ? <RefreshCw className="spin" size={16} /> : <RotateCcw size={16} />}{say(locale, '发布', 'Publish')}</button></div>}
      </div>
      {result && <div className="save-note">{result}</div>}
      <table>
        <thead><tr><th>Generation</th><th>{say(locale, '类型', 'Kind')}</th><th>{say(locale, '状态', 'State')}</th><th>SHA-256</th><th>{say(locale, '创建时间', 'Created')}</th><th /></tr></thead>
        <tbody>{loading ? <LoadingRow colSpan={6} locale={locale} /> : items.map((revision) => <tr key={revision.id}>
          <td><strong>#{revision.generation}</strong><small className="mono">{revision.id}</small></td>
          <td>{revision.kind}</td><td><Badge value={revision.state} /></td>
          <td className="mono">{revision.content_sha256.slice(0, 16)}…</td>
          <td>{new Date(revision.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en')}</td>
          <td>{canWrite && revision.kind === 'RELEASE' && revision.state !== 'ACTIVE' && <button className="table-button" disabled={!!busy} onClick={() => { void rollback(revision) }}><RotateCcw size={15} />{say(locale, '回滚', 'Rollback')}</button>}</td>
        </tr>)}</tbody>
      </table>
      {!loading && !items.length && <div className="empty">{say(locale, '暂无 Revision。', 'No revisions yet.')}</div>}
    </section>
    <section className="panel">
      <div className="section-title"><h2>{say(locale, '发布记录', 'Deployments')}</h2><p>{say(locale, '只有 ACTIVE 表示健康检查已通过；其他状态如实展示。', 'Only ACTIVE means health checks passed; every other state is shown truthfully.')}</p></div>
      <table>
        <thead><tr><th>ID</th><th>Revision</th><th>{say(locale, '状态', 'State')}</th><th>{say(locale, '开始时间', 'Started')}</th><th>{say(locale, '错误码', 'Error code')}</th></tr></thead>
        <tbody>{loading ? <LoadingRow colSpan={5} locale={locale} /> : deployments.map((deployment) => <tr key={deployment.id}>
          <td className="mono">{deployment.id}</td><td className="mono">{deployment.candidate_revision_id}</td>
          <td><Badge value={deployment.state} /></td><td>{new Date(deployment.started_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en')}</td><td>{deployment.error_code || '—'}</td>
        </tr>)}</tbody>
      </table>
      {!loading && !deployments.length && <div className="empty">{say(locale, '暂无发布记录。', 'No deployments yet.')}</div>}
    </section>
  </>
}

export function AdminsPage({ locale, current, fail }: { locale: Locale; current: Admin; fail: (message: string) => void }) {
  const [items, setItems] = useState<ManagedAdmin[]>([])
  const [form, setForm] = useState(false)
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

  async function updateRole(admin: ManagedAdmin, role: string) {
    if (role === admin.role) return
    if (!window.confirm(say(locale, `将 ${admin.username} 的角色改为 ${role}？`, `Change ${admin.username}'s role to ${role}?`))) { void load(); return }
    setBusy(admin.id)
    try { await api.updateAdminRole(admin.id, role); await load() } catch (cause) { fail(errorText(locale, cause)); void load() } finally { setBusy('') }
  }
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
      <table>
        <thead><tr><th>{say(locale, '管理员', 'Administrator')}</th><th>{say(locale, '角色', 'Role')}</th><th>{say(locale, '状态', 'Status')}</th><th>{say(locale, '创建时间', 'Created')}</th><th /></tr></thead>
        <tbody>{loading ? <LoadingRow colSpan={5} locale={locale} /> : items.map((admin) => <tr key={admin.id}>
          <td><strong>{admin.username}</strong><small className="mono">{admin.id}{admin.id === current.id ? say(locale, ' · 当前账户', ' · you') : ''}</small></td>
          <td><select className="role-select" disabled={admin.id === current.id || !!busy} value={admin.role} onChange={(event) => { void updateRole(admin, event.target.value) }}><option>OWNER</option><option>ADMIN</option><option>VIEWER</option></select></td>
          <td><Badge value={admin.disabled ? 'DISABLED' : 'ACTIVE'} /></td>
          <td>{new Date(admin.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en')}</td>
          <td>{admin.id !== current.id && <button className="icon-danger" disabled={!!busy} onClick={() => { void remove(admin) }} title={say(locale, '删除', 'Delete')}><Trash2 size={16} /></button>}</td>
        </tr>)}</tbody>
      </table>
      {!loading && !items.length && <div className="empty">{say(locale, '暂无管理员。', 'No administrators.')}</div>}
    </section>
    {form && <AdminForm locale={locale} close={() => setForm(false)} saved={() => { setForm(false); load() }} fail={fail} />}
  </>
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
    {policy.quota_state === 'INDETERMINATE' && <small className="warn-text">{say(locale, '存在流量缺口，不会自动停用', 'Traffic gap present; automatic suspension suppressed')}</small>}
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
        <p className="form-help">{say(locale, 'SUSPEND 复用现有用户服务创建 REJECT_NEW 操作；worker 以持久幂等键触发。配额按全局 usage cycle 聚合，不读取内核当前 counter。', 'SUSPEND delegates to the existing user service (REJECT_NEW). The worker is idempotent. Quotas aggregate the global usage cycle, never the live counter.')}</p>
        <div className="subscription-toolbar"><span>{say(locale, '策略动作历史', 'Policy action history')}</span></div>
        {actions.length === 0 ? <div className="empty compact">{say(locale, '暂无策略动作。', 'No policy action yet.')}</div> : <div className="table-wrap"><table>
          <thead><tr><th>{say(locale, '类型', 'Kind')}</th><th>{say(locale, '状态', 'State')}</th><th>{say(locale, '触发键', 'Trigger')}</th><th>{say(locale, '尝试', 'Attempts')}</th><th>{say(locale, '时间', 'Time')}</th></tr></thead>
          <tbody>{actions.map((action) => <tr key={action.id}>
            <td>{action.kind}</td><td><Badge value={action.state} /></td>
            <td className="mono">{action.trigger_key}</td><td>{action.attempts}</td>
            <td>{new Date(action.updated_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en')}</td>
          </tr>)}</tbody>
        </table></div>}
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
        <p>{say(locale, '请立即复制并安全保存。明文 token 不存储、不再返回。', 'Copy it now. The plaintext token is not stored and will not be shown again.')}</p>
        <div className="secret-row"><code>{created.url}</code><button onClick={() => { void copy(created.url) }}><Copy size={15} />{say(locale, '复制', 'Copy')}</button></div>
        {!created.url_complete && <p className="warn-text">{say(locale, '未配置 public_base_url，返回的是相对路径。', 'public_base_url is not configured, so this URL is relative.')}</p>}
      </div>}
      <div className="subscription-toolbar">
        <span>{say(locale, '已有订阅', 'Existing subscriptions')}</span>
        <button className="table-button" onClick={load} disabled={loading}><RefreshCw size={15} className={loading ? 'spin' : ''} />{say(locale, '刷新', 'Refresh')}</button>
      </div>
      {loading ? <div className="inline-loading"><RefreshCw className="spin" size={15} />{say(locale, '加载中…', 'Loading…')}</div> : tokens.length === 0 ? <div className="empty compact">{say(locale, '暂无订阅 token。', 'No subscription token yet.')}</div> : <div className="table-wrap"><table>
        <thead><tr><th>{say(locale, '标签', 'Label')}</th><th>{say(locale, '状态', 'Status')}</th><th>{say(locale, '创建', 'Created')}</th><th>{say(locale, '到期', 'Expires')}</th><th>{say(locale, '最近使用', 'Last used')}</th><th /></tr></thead>
        <tbody>{tokens.map((token) => <tr key={token.id}>
          <td><strong>{token.label || '—'}</strong><small className="mono">{token.id}</small></td>
          <td><Badge value={status(token)} /></td>
          <td>{new Date(token.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en')}</td>
          <td>{token.expires_at_ms ? new Date(token.expires_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') : '—'}</td>
          <td>{token.last_used_at_ms ? new Date(token.last_used_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') : '—'}</td>
          <td className="row-actions">{status(token) === 'ACTIVE' && <>
            <button disabled={!!busy} onClick={() => { void rotate(token) }}><RotateCcw size={14} />{say(locale, '轮换', 'Rotate')}</button>
            <button disabled={!!busy} onClick={() => { void showPreview(token) }}>{say(locale, '预览', 'Preview')}</button>
            <button className="danger" disabled={!!busy} onClick={() => { void revoke(token) }}>{say(locale, '撤销', 'Revoke')}</button>
          </>}</td>
        </tr>)}</tbody>
      </table></div>}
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
  return <div className="page-head"><div><div className="eyebrow">NetDock / {title}</div><h1>{title}</h1><p>{sub}</p></div>{action}</div>
}
function Metric({ icon, label, value, detail }: { icon: React.ReactNode; label: string; value: string; detail: string }) {
  return <section className="metric"><span>{icon}</span><div><small>{label}</small><strong>{value}</strong><p>{detail}</p></div></section>
}
function Badge({ value }: { value: string }) {
  const level = ['ACTIVE', 'IN_SYNC', 'HEALTHY', 'COMPLETE', 'COMPLETED', 'SUCCEEDED', 'VERIFIED', 'VALID'].includes(value) ? 'good'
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
