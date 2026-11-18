import { FormEvent, useEffect, useState } from 'react'
import { api } from './api'
import { DataTable } from './DataTable'
import { errorText, say } from './i18n'
import type { Announcement, ClientDownload, CreatedSubscription, CurrentSubscription, Locale, PortalOverview } from './types'

const bytes = (value?: number) => {
  if (!value) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']; let size = value; let index = 0
  while (size >= 1024 && index < units.length - 1) { size /= 1024; index++ }
  return `${size >= 10 || index === 0 ? size.toFixed(0) : size.toFixed(1)} ${units[index]}`
}

const tableLabels = (locale: Locale) => ({
  sort: (label: string) => say(locale, `按${label}排序`, `Sort by ${label}`),
  columns: say(locale, '设置显示列', 'Choose columns'), actions: say(locale, '操作', 'Actions'), loading: say(locale, '加载中…', 'Loading…'),
})

export function ForcedPassword({ locale, onChanged }: { locale: Locale; onChanged: () => void }) {
  const [current, setCurrent] = useState(''); const [next, setNext] = useState(''); const [confirm, setConfirm] = useState(''); const [error, setError] = useState(''); const [busy, setBusy] = useState(false)
  async function submit(event: FormEvent) { event.preventDefault(); if (next !== confirm) { setError(say(locale, '两次密码不一致', 'Passwords do not match')); return } setBusy(true); setError(''); try { await api.changePassword(current, next); onChanged() } catch (cause) { setError(errorText(locale, cause)) } finally { setBusy(false) } }
  return <section className="portal-center"><form className="login-card" onSubmit={submit}><h1>{say(locale, '设置新密码', 'Set a new password')}</h1>{error && <div className="form-error">{error}</div>}<label>{say(locale, '当前密码', 'Current password')}<input type="password" required value={current} onChange={e => setCurrent(e.target.value)} /></label><label>{say(locale, '新密码', 'New password')}<input type="password" minLength={12} required value={next} onChange={e => setNext(e.target.value)} /></label><label>{say(locale, '确认新密码', 'Confirm password')}<input type="password" minLength={12} required value={confirm} onChange={e => setConfirm(e.target.value)} /></label><button className="primary" disabled={busy}>{say(locale, '保存', 'Save')}</button></form></section>
}

export function PortalPage({ locale, fail }: { locale: Locale; fail: (message: string) => void }) {
  const [data, setData] = useState<PortalOverview>(); const [current, setCurrent] = useState<CurrentSubscription | null>(null); const [busy, setBusy] = useState(true); const [creating, setCreating] = useState(false)
  const load = async () => { setBusy(true); try { const [overview, subscriptions] = await Promise.all([api.portal(), api.portalSubscriptions()]); setData(overview); setCurrent(subscriptions.current) } catch (e) { fail(errorText(locale, e)) } finally { setBusy(false) } }
  useEffect(() => { void load() }, [])
  const fromCreated = (created: CreatedSubscription): CurrentSubscription => ({
    id: created.subscription.id, label: created.subscription.label, created_at_ms: created.subscription.created_at_ms,
    urls: { clash: `/api/v1/subscriptions/public/${encodeURIComponent(created.token)}?format=clash`, surge: `/api/v1/subscriptions/public/${encodeURIComponent(created.token)}?format=surge` },
  })
  async function create() { if (creating) return; setCreating(true); try { const created = current ? await api.rotatePortalSubscription(current.id) : await api.createPortalSubscription('default'); setCurrent(fromCreated(created)) } catch (e) { fail(errorText(locale, e)) } finally { setCreating(false) } }
  async function copy(value: string) { try { await navigator.clipboard.writeText(new URL(value, location.origin).toString()) } catch (e) { fail(errorText(locale, e)) } }
  if (busy && !data) return <div className="center-screen">{say(locale, '加载中…', 'Loading…')}</div>
  if (!data) return null
  return <div className="page portal-page"><div className="page-header"><h1>{say(locale, '我的订阅', 'My subscription')}</h1></div>
    <section className="portal-stats"><div><span>{say(locale, '已用流量', 'Traffic used')}</span><strong>{bytes(data.traffic.used_bytes)}{data.traffic_limit_bytes ? ` / ${bytes(data.traffic_limit_bytes)}` : ''}</strong></div><div><span>{say(locale, '上行', 'Upload')}</span><strong>{bytes(data.traffic.uplink_bytes)}</strong></div><div><span>{say(locale, '下行', 'Download')}</span><strong>{bytes(data.traffic.downlink_bytes)}</strong></div><div><span>{say(locale, '到期时间', 'Expires')}</span><strong>{data.expires_at_ms ? new Date(data.expires_at_ms).toLocaleDateString() : '∞'}</strong></div></section>
    <section className="portal-section"><div className="section-title"><h2>{say(locale, '订阅地址', 'Subscription URLs')}</h2><button className="primary" disabled={creating} onClick={() => void create()}>{creating ? say(locale, '生成中…', 'Generating…') : current ? say(locale, '重新生成', 'Regenerate') : say(locale, '生成订阅', 'Generate')}</button></div>{current ? <div className="data-table-shell portal-subscription-table"><div className="table-wrap"><table className="data-table"><thead><tr><th>{say(locale, '格式', 'Format')}</th><th>{say(locale, '订阅地址', 'URL')}</th><th>{say(locale, '创建时间', 'Created')}</th><th>{say(locale, '操作', 'Action')}</th></tr></thead><tbody>{(['clash', 'surge'] as const).map(format => <tr key={format}><td><strong>{format === 'clash' ? 'Clash' : 'Surge'}</strong></td><td><code>{say(locale, '已隐藏', 'Hidden')}</code></td><td><time>{new Date(current.created_at_ms).toLocaleDateString(locale === 'zh-CN' ? 'zh-CN' : 'en')}</time></td><td><button className="table-button" disabled={creating} onClick={() => void copy(current.urls[format])}>{say(locale, '复制', 'Copy')}</button></td></tr>)}</tbody></table></div></div> : <p>{say(locale, '暂无订阅。', 'No subscription yet.')}</p>}</section>
    <section className="portal-section"><h2>{say(locale, '公告', 'Announcements')}</h2><div className="announcement-list">{data.announcements.map(item => <article key={item.id}><strong>{item.title}</strong><p>{item.body}</p></article>)}{!data.announcements.length && <p>{say(locale, '暂无公告', 'No announcements')}</p>}</div></section>
    <section className="portal-section"><h2>{say(locale, '客户端下载', 'Client downloads')}</h2><div className="client-grid">{data.clients.map(item => <div className="client-card" key={item.id}><div><strong>{item.name}</strong><span>{item.platform}</span></div><a className="table-button" aria-label={`${say(locale, '下载', 'Download')} ${item.name}`} href={item.url}>{say(locale, '下载', 'Download')}</a></div>)}</div></section>
  </div>
}

export function AnnouncementAdminPage({ locale, fail }: { locale: Locale; fail: (message: string) => void }) {
  const [items, setItems] = useState<Announcement[]>([]); const [open, setOpen] = useState(false); const [busy, setBusy] = useState(false); const [title, setTitle] = useState(''); const [body, setBody] = useState('')
  const load = async () => { try { setItems((await api.announcements()).announcements) } catch (e) { fail(errorText(locale, e)) } }; useEffect(() => { void load() }, [])
  async function submit(e: FormEvent) { e.preventDefault(); setBusy(true); try { await api.createAnnouncement({ title, body, enabled: true }); setOpen(false); setTitle(''); setBody(''); await load() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy(false) } }
  return <div className="page"><div className="page-header admin-page-header"><h1>{say(locale, '公告管理', 'Announcements')}</h1><button className="primary" onClick={() => setOpen(true)}>{say(locale, '发布', 'Publish')}</button></div><DataTable rows={items} rowKey={(item) => item.id} labels={tableLabels(locale)} searchValue={(item) => `${item.title} ${item.body}`} searchPlaceholder={say(locale, '搜索公告', 'Search announcements')} empty={say(locale, '暂无公告', 'No announcements')} actions={[{ label: say(locale, '删除', 'Delete'), danger: true, onClick: (item) => void api.deleteAnnouncement(item.id).then(load).catch(e => fail(errorText(locale, e))) }]} columns={[
    { id: 'title', label: say(locale, '标题', 'Title'), width: 220, hideable: false, sortValue: (item) => item.title, render: (item) => <strong>{item.title}</strong> },
    { id: 'body', label: say(locale, '内容', 'Content'), width: 520, render: (item) => item.body },
    { id: 'created', label: say(locale, '发布时间', 'Published'), width: 200, sortValue: (item) => item.created_at_ms, render: (item) => new Date(item.created_at_ms).toLocaleString(locale === 'zh-CN' ? 'zh-CN' : 'en') },
  ]} />{open && <div className="modal-backdrop"><form role="dialog" aria-modal="true" className="modal narrow" onSubmit={submit}><header><h2>{say(locale, '发布公告', 'Publish announcement')}</h2><button type="button" aria-label={say(locale, '关闭', 'Close')} onClick={() => setOpen(false)}>×</button></header><div className="form-stack"><label>{say(locale, '标题', 'Title')}<input required autoFocus placeholder={say(locale, '标题', 'Title')} value={title} onChange={e => setTitle(e.target.value)} /></label><label>{say(locale, '内容', 'Content')}<textarea required placeholder={say(locale, '内容', 'Content')} value={body} onChange={e => setBody(e.target.value)} /></label></div><footer><button type="button" disabled={busy} onClick={() => setOpen(false)}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{busy ? say(locale, '发布中…', 'Publishing…') : say(locale, '确认发布', 'Publish')}</button></footer></form></div>}</div>
}

export function ClientDownloadAdminPage({ locale, fail }: { locale: Locale; fail: (message: string) => void }) {
  const [items, setItems] = useState<ClientDownload[]>([]); const [open, setOpen] = useState(false); const [busy, setBusy] = useState(false); const [name, setName] = useState(''); const [platform, setPlatform] = useState(''); const [url, setURL] = useState(''); const [format, setFormat] = useState('clash')
  const load = async () => { try { setItems((await api.clientDownloads()).clients) } catch (e) { fail(errorText(locale, e)) } }; useEffect(() => { void load() }, [])
  async function submit(e: FormEvent) { e.preventDefault(); setBusy(true); try { await api.createClientDownload({ name, platform, url, subscription_format: format, enabled: true, sort_order: items.length }); setOpen(false); setName(''); setPlatform(''); setURL(''); setFormat('clash'); await load() } catch (cause) { fail(errorText(locale, cause)) } finally { setBusy(false) } }
  return <div className="page"><div className="page-header admin-page-header"><h1>{say(locale, '客户端下载', 'Client downloads')}</h1><button className="primary" onClick={() => setOpen(true)}>{say(locale, '添加', 'Add')}</button></div><DataTable rows={items} rowKey={(item) => item.id} labels={tableLabels(locale)} searchValue={(item) => `${item.name} ${item.platform} ${item.url} ${item.subscription_format}`} searchPlaceholder={say(locale, '搜索客户端', 'Search clients')} empty={say(locale, '暂无客户端', 'No clients')} actions={[{ label: say(locale, '删除', 'Delete'), danger: true, onClick: (item) => void api.deleteClientDownload(item.id).then(load).catch(e => fail(errorText(locale, e))) }]} columns={[
    { id: 'name', label: say(locale, '名称', 'Name'), width: 180, hideable: false, sortValue: (item) => item.name, render: (item) => <strong>{item.name}</strong> },
    { id: 'platform', label: say(locale, '平台', 'Platform'), width: 180, sortValue: (item) => item.platform, render: (item) => item.platform },
    { id: 'url', label: say(locale, '下载地址', 'Download URL'), width: 480, render: (item) => <span className="mono">{item.url}</span> },
    { id: 'format', label: say(locale, '订阅格式', 'Subscription format'), width: 160, sortValue: (item) => item.subscription_format, render: (item) => item.subscription_format.toUpperCase() },
  ]} />{open && <div className="modal-backdrop"><form role="dialog" aria-modal="true" className="modal narrow" onSubmit={submit}><header><h2>{say(locale, '添加客户端', 'Add client')}</h2><button type="button" aria-label={say(locale, '关闭', 'Close')} onClick={() => setOpen(false)}>×</button></header><div className="form-stack"><label>{say(locale, '名称', 'Name')}<input required autoFocus value={name} onChange={e => setName(e.target.value)} placeholder={say(locale, '名称', 'Name')} /></label><label>{say(locale, '平台', 'Platform')}<input required value={platform} onChange={e => setPlatform(e.target.value)} placeholder={say(locale, '平台', 'Platform')} /></label><label>{say(locale, '下载地址', 'Download URL')}<input required type="url" pattern="https://.*" value={url} onChange={e => setURL(e.target.value)} placeholder="https://" /></label><label>{say(locale, '订阅格式', 'Subscription format')}<select value={format} onChange={e => setFormat(e.target.value)}><option value="clash">Clash</option><option value="surge">Surge</option></select></label></div><footer><button type="button" disabled={busy} onClick={() => setOpen(false)}>{say(locale, '取消', 'Cancel')}</button><button className="primary" disabled={busy}>{busy ? say(locale, '添加中…', 'Adding…') : say(locale, '确认添加', 'Add')}</button></footer></form></div>}</div>
}
