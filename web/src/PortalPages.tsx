import {Editor,Content,excerpt,template,type AppClient} from './RichContent'
import { FormEvent, useEffect, useState } from 'react'
import { QRCodeSVG } from 'qrcode.react'
import { Download, QrCode, Copy, Monitor, Smartphone, Megaphone, Plus, X } from 'lucide-react'
import { api, APIError } from './api'
import { DataTable } from './DataTable'
import { errorText, displayLabel, say } from './i18n'
import { copyText } from './clipboard'
import type { Announcement, ClientDownload, CreatedSubscription, CurrentSubscription, Locale, PortalOverview } from './types'

const bytes = (value?: number) => {
  if (!value) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']; let size = value; let index = 0
  while (size >= 1024 && index < units.length - 1) { size /= 1024; index++ }
  return `${size >= 10 || index === 0 ? size.toFixed(0) : size.toFixed(1)} ${units[index]}`
}

const tableLabels = (locale: Locale) => ({
  sort: (label: string) => say(locale, `按${label}排序`, `Sort by ${label}`),
  columns: say(locale, '设置显示列', 'Choose columns'), actions: say(locale, '操作', 'Actions'), previous: say(locale, '上一页', 'Previous'), next: say(locale, '下一页', 'Next'), loading: say(locale, '加载中…', 'Loading…'),
})

export function ForcedPassword({locale,onChanged,onCancel}:{locale:Locale;onChanged:()=>void;onCancel?:()=>void}){
  const tr=(zh:string,en:string)=>say(locale,zh,en)
  const [current,setCurrent]=useState('')
  const [next,setNext]=useState('')
  const [confirm,setConfirm]=useState('')
  const [error,setError]=useState('')
  const [busy,setBusy]=useState(false)
  async function submit(event:FormEvent){
    event.preventDefault()
    if(busy)return
    if(next!==confirm)return setError(tr('两次输入的新密码不一致','New passwords do not match'))
    if(current===next)return setError(tr('新密码不能与当前密码相同','Choose a different password'))
    if(new TextEncoder().encode(next).length>1024)return setError(tr('新密码过长','New password is too long'))
    setBusy(true)
    setError('')
    try{await api.changePassword(current,next);onChanged()}
    catch(e){setError(e instanceof APIError&&e.code==='INVALID_CREDENTIALS'?tr('当前密码不正确，请重新输入','Incorrect current password'):errorText(locale,e))}
    finally{setBusy(false)}
  }
  const title=onCancel?tr('修改密码','Change password'):tr('设置新密码','Set a new password')
  const form=<form className="login-card" onSubmit={submit}>
    <h1>{title}</h1>
    <label>{tr('当前密码','Current password')}<input autoFocus autoComplete="current-password" type="password" required value={current} onChange={e=>setCurrent(e.target.value)}/></label>
    <label>{tr('新密码','New password')}<input autoComplete="new-password" placeholder={tr('至少 12 个字符','At least 12 characters')} type="password" minLength={12} required value={next} onChange={e=>setNext(e.target.value)}/></label>
    <label>{tr('确认新密码','Confirm password')}<input autoComplete="new-password" type="password" minLength={12} required value={confirm} onChange={e=>setConfirm(e.target.value)}/></label>
    {error&&<div className="form-error" role="alert">{error}</div>}
    <footer>{onCancel&&<button className="table-button" type="button" disabled={busy} onClick={onCancel}>{tr('取消','Cancel')}</button>}
      <button className="primary" disabled={busy}>{busy?tr('保存中…','Saving…'):tr('保存','Save')}</button></footer>
  </form>
  return onCancel?<dialog className="password-dialog" aria-label={title} ref={el=>{if(el&&!el.open)el.showModal?.()}} onCancel={e=>{e.preventDefault();if(!busy)onCancel()}}>{form}</dialog>:<section className="portal-center">{form}</section>
}

export function PortalPage({ locale, fail }: { locale: Locale; fail: (message: string) => void }) {
  const [qr,setQR]=useState<Format>()
  const [selected,select]=useState<Format>('clash')
  const [platform,setPlatform]=useState('')
  const [copied,setCopied]=useState(false)
  const [guide,setGuide]=useState<AppClient>()
  const [subscriptionError,setSubscriptionError]=useState(false)
  const [data, setData] = useState<PortalOverview>(); const [current, setCurrent] = useState<CurrentSubscription | null>(null); const [busy, setBusy] = useState(true); const [creating, setCreating] = useState(false)
  const load = async () => {
    setBusy(true)
    try {
      await Promise.all([
        api.portal().then(setData).catch(e=>fail(errorText(locale,e))),
        api.portalSubscriptions().then(result=>{setCurrent(result.current);setSubscriptionError(false)}).catch(()=>setSubscriptionError(true))
      ])
    } finally {setBusy(false)}
  }
  useEffect(() => { void load() }, [])
  useEffect(()=>{
    if(!data?.announcement_refresh_ms)return
    const timer=setTimeout(()=>void api.portal().then(setData).catch(e=>fail(errorText(locale,e))),
      Math.min(2147483647,data.announcement_refresh_ms+250))
    return ()=>clearTimeout(timer)
  },[data])
  const fromCreated = (created: CreatedSubscription): CurrentSubscription => ({
    id: created.subscription.id, label: created.subscription.label, created_at_ms: created.subscription.created_at_ms,
    urls: { clash: `/api/v1/subscriptions/public/${encodeURIComponent(created.token)}?format=clash`, surge: `/api/v1/subscriptions/public/${encodeURIComponent(created.token)}?format=surge`, v2ray: `/api/v1/subscriptions/public/${encodeURIComponent(created.token)}?format=v2ray` },
  })
  async function create() {
    if (creating || busy || subscriptionError) return
    if (current && !window.confirm(say(locale,'重新生成后，旧地址和二维码将立即失效。所有设备都需要重新导入，确定继续？','Old links and QR codes will stop working. All devices must import the new link. Continue?'))) return
    setQR(undefined)
    setCreating(true); try { const created = current ? await api.rotatePortalSubscription(current.id) : await api.createPortalSubscription('default'); setCurrent(fromCreated(created)) } catch (e) { fail(errorText(locale, e)) } finally { setCreating(false) } }
  async function copy(value: string) { try { await copyText(new URL(value, location.origin).toString()) } catch (e) { fail(errorText(locale, e)) } }
  if (busy && !data) return <div className="center-screen">{say(locale, '加载中…', 'Loading…')}</div>
  if (!data) return <button className="table-button" onClick={() => void load()}>{say(locale,'重新加载订阅','Retry loading subscription')}</button>
  const formats=Object.keys(formatNames) as Format[]
  const address=(format:Format)=>{
    const url=new URL(current!.urls[format==='links'||format==='singbox'?'clash':format],location.origin)
    url.searchParams.set('format',format)
    return url.toString()
  }
  const platforms=Array.from(new Set(data.clients.map(c=>c.platform)))
  const limit=data.traffic_limit_bytes
  const expired=!!data.expires_at_ms && data.expires_at_ms<=Date.now()
  return <div className="page portal-page">
    <div className="page-header"><h1>{say(locale,'我的订阅','My subscription')}</h1></div>
    <section className="account-overview">
      <div className="quota-balance">
        <div>{limit?say(locale,'剩余流量','Remaining data'):say(locale,'已用流量','Data used')} <span className="quota-status">{limit?say(locale,`共 ${bytes(limit)}`,`${bytes(limit)} total`):say(locale,'不限流量','Unlimited')}</span></div>
        <strong>{bytes(limit?Math.max(0,limit-data.traffic.used_bytes):data.traffic.used_bytes)}</strong>
        {!!limit && <><progress max={limit} value={data.traffic.used_bytes} aria-label={say(locale,'流量使用','Usage')}/><span>{say(locale,'已用','Used')} {bytes(data.traffic.used_bytes)} · {Math.floor(100*data.traffic.used_bytes/limit)}%</span></>}
      </div>
      <div className="usage-pair"><span>↑ {say(locale,'上传','Upload')}</span><b>{bytes(data.traffic.uplink_bytes)}</b><span>↓ {say(locale,'下载','Download')}</span><b>{bytes(data.traffic.downlink_bytes)}</b></div>
      <div className="validity"><span>{say(locale,'账号状态','Account')}</span><b>{displayLabel(locale,data.user.status)}</b><span>{say(locale,'到期时间','Expires')}</span><b>{data.expires_at_ms?new Date(data.expires_at_ms).toLocaleDateString(locale):say(locale,'长期有效','No expiry')}{expired && say(locale,' · 已到期',' · Expired')}</b></div>
    </section>
    <div className="member-columns">
    <div>
    <section className="member-panel" id="import-subscription">
      <div className="member-heading"><h2>{say(locale,'订阅导入','Import subscription')}</h2>
        {current && <button className="text-action" disabled={busy||creating} onClick={()=>void create()}>{creating?say(locale,'生成中…','Generating…'):say(locale,'重新生成','Regenerate')}</button>}
      </div>
      {subscriptionError ? <button className="table-button" onClick={()=>void load()} disabled={busy}>{say(locale,'订阅读取失败，重试','Could not load subscription. Retry')}</button>
        : busy ? say(locale,'读取订阅中…','Loading subscription…') : <>
        <div className="format-picker">{formats.map(f=><button key={f} aria-pressed={selected===f} onClick={()=>select(f)}>{formatNames[f]}</button>)}</div>
        {current ? <div className="import-row">
          <div><strong>{formatNames[selected]}</strong><span>{say(locale,'创建于','Created')} <time>{new Date(current.created_at_ms).toLocaleDateString(locale)}</time></span></div>
          <button className="table-button" disabled={creating} aria-label={selected+say(locale,' 二维码',' QR code')} onClick={()=>setQR(selected)}><QrCode size={16}/>{say(locale,'二维码','QR code')}</button>
          <button className="primary" disabled={creating} onClick={()=>void copy(address(selected))}><Copy size={15}/>{say(locale,'复制','Copy')}</button>
        </div> : <button className="primary" disabled={creating} onClick={()=>void create()}>{creating?say(locale,'生成中…','Generating…'):say(locale,'生成订阅','Generate')}</button>}
        <p className="import-hint">{current?say(locale,'在客户端中选择从链接导入，粘贴订阅地址。请勿分享地址或二维码。','Import the copied link in your app. Keep the link and QR code private.'):say(locale,'首次使用请先生成订阅，再复制到客户端。','Generate your subscription first, then copy it to your app.')}</p>
      </>}
    </section>
    {guide && <dialog className="guide-reader" ref={el=>{if(el&&!el.open)el.showModal?.()}} onClose={()=>setGuide(undefined)} aria-label={guide.name}>
      <header><h2>{guide.name}</h2><button aria-label={say(locale,'关闭','Close')} onClick={()=>setGuide(undefined)}><X size={18}/></button></header>
      <p>{guide.platform} · {formatNames[guide.subscription_format]}</p>
      <Content rich body={guide.guide||template(guide,locale)}/>
      <p>{say(locale,'订阅地址仅限本人使用，请勿分享。','Keep your subscription URL private.')}</p>
      <footer><a href={guide.url} target="_blank" rel="noopener noreferrer" className="table-button">{say(locale,'下载客户端','Download app')}</a>
        {current?<button className="primary" disabled={creating} onClick={()=>void copyText(address(guide.subscription_format)).then(()=>setCopied(true)).catch(e=>fail(errorText(locale,e)))}>{copied?say(locale,'已复制','Copied'):say(locale,'复制订阅','Copy link')}</button>
        :<button className="primary" disabled={busy||creating} onClick={()=>subscriptionError?void load():void create()}>{subscriptionError?say(locale,'重新加载','Retry'):say(locale,'生成订阅','Generate')}</button>}</footer>
    </dialog>}
    {current && qr && <dialog className="qr-view" aria-label={say(locale,'扫码导入','Scan to import')} ref={el => { if (el && !el.open) el.showModal?.() }} onClose={() => setQR(undefined)}>
      <h2>{formatNames[qr]}</h2>
      <QRCodeSVG value={address(qr)} size={232} marginSize={4}/>
      <p>{say(locale,'请用客户端扫码。二维码包含私人订阅地址，请勿分享。','Scan with your client. This code contains your private link. Do not share it.')}</p>
      <button className="primary" onClick={() => setQR(undefined)}>{say(locale,'关闭','Close')}</button>
    </dialog>}
    {!!data.clients.length && <section className="member-panel">
      <div className="member-heading"><h2>{say(locale,'客户端下载','Download apps')}</h2>
        <select value={platform} aria-label={say(locale,'按系统筛选','Filter by platform')} onChange={e=>setPlatform(e.target.value)}>
          <option value="">{say(locale,'全部系统','All platforms')}</option>
          {platforms.map(p=><option key={p}>{p}</option>)}
        </select>
      </div>
      {data.clients.filter(c=>!platform||platform===c.platform).map(c=>{
        const f=c.subscription_format as Format
        return <div className="app-download" key={c.id}>
          <span className="app-icon">{/ios|android|iphone|ipad/i.test(c.platform)?<Smartphone/>:<Monitor/>}</span>
          <div><strong>{c.name}</strong><span>{c.platform} · {formatNames[f]}</span></div>
          <button className="text-action" onClick={()=>{setCopied(false);setGuide(c)}}>{say(locale,'使用教程','Guide')}</button>
          {current && formatNames[f] && <button className="text-action" disabled={creating} onClick={()=>{select(f);void copy(address(f))}}>{say(locale,'复制订阅','Copy link')}</button>}
          <a className="table-button client-download-button" aria-label={say(locale,'下载 ','Download ')+c.name} href={c.url} target="_blank" rel="noopener noreferrer"><Download size={16}/>{say(locale,'下载','Download')}</a>
        </div>
      })}
    </section>}
    </div>
    <section className="member-panel bulletin">
      <div className="member-heading"><h2><Megaphone size={18}/> {say(locale,'公告','Announcements')}</h2><span>{data.announcements.length}</span></div>
      {data.announcements.map((n,i)=><details key={n.id} open={i===0}>
        <summary className="announcement-heading"><strong>{n.title}</strong><time>{new Date(n.created_at_ms).toLocaleDateString(locale)}</time></summary>
        <Content body={n.body} rich={n.rich}/>
      </details>)}
      {!data.announcements.length && <p>{say(locale,'暂无公告','No announcements yet')}</p>}
    </section>
    </div>
  </div>
}

type Format=ClientDownload['subscription_format']
const formatNames:Record<Format,string>={clash:'Clash',surge:'Surge',v2ray:'V2Ray',singbox:'sing-box',links:'Links'}
type Props={locale:Locale;fail:(message:string)=>void}
export function AnnouncementAdminPage(props:Props){return <ContentManager {...props} kind="notice"/>}
export function ClientDownloadAdminPage(props:Props){return <ContentManager {...props} kind="client"/>}

type Entry=Announcement|ClientDownload
function scheduled(r:Entry){
  return 'title' in r && r.enabled && (r.publish_at_ms??0)>Date.now()
}
function localTime(ms:number){
  const d=new Date(ms)
  return new Date(ms-d.getTimezoneOffset()*60000).toISOString().slice(0,16)
}
const draft=()=>({rich:false,at:'',title:'',body:'',name:'',platform:'',url:'',subscription_format:'clash' as Format,enabled:true,sort_order:0})
function ContentManager({locale,fail,kind}:Props & {kind:'notice'|'client'}){
  const notice=kind==='notice'
  const tr=(zh:string,en:string)=>say(locale,zh,en)
  const [rows,setRows]=useState<Entry[]>([])
  const [loading,setLoading]=useState(true)
  const [error,setError]=useState('')
  const [busy,setBusy]=useState(false)
  const [status,setStatus]=useState('')
  const [system,setSystem]=useState('')
  const [open,setOpen]=useState(false)
  const [id,setId]=useState('')
  const [form,setForm]=useState(draft)
  const [formError,setFormError]=useState('')
  const patch=(next:Partial<ReturnType<typeof draft>>)=>setForm(v=>({...v,...next}))
  async function load(){
    setLoading(true);setError('')
    try{setRows(notice?(await api.announcements()).announcements:(await api.clientDownloads()).clients)}
    catch(e){setError(errorText(locale,e));fail(errorText(locale,e))}
    finally{setLoading(false)}
  }
  useEffect(()=>{void load()},[])
  const [,tick]=useState(0)
  useEffect(()=>{
    if(!notice)return
    const timer=setInterval(()=>tick(t=>t+1),15000)
    return ()=>clearInterval(timer)
  },[notice])
  function edit(row?:Entry){
    setId(row?.id??'')
    setForm({...draft(),at:row&&scheduled(row)?localTime((row as Announcement).publish_at_ms!):"",sort_order:rows.reduce((order,r)=>'sort_order' in r?Math.max(order,r.sort_order+1):order,0),...row})
    setFormError('');setOpen(true)
  }
  async function submit(e:FormEvent){
    e.preventDefault()
    if(busy)return
    setBusy(true);setFormError('')
    try{
      if(notice){
        const at=form.enabled&&form.at?new Date(form.at).getTime():null
        if(at!==null&&(!Number.isFinite(at)||at<=Date.now())){setFormError(tr('请选择未来的时间','Choose a future date'));return}
        const previous=rows.find(r=>r.id===id) as Announcement|undefined
        const published=previous?.enabled&&!scheduled(previous)?previous.publish_at_ms:null
        const value={title:form.title.trim(),body:form.body.trim(),enabled:form.enabled,...(form.rich?{rich:true}:{}),...(at||published?{publish_at_ms:at||published}:{})}
        if(id)await api.updateAnnouncement(id,value)
        else await api.createAnnouncement(value)
      }else{
        const value={name:form.name.trim(),platform:form.platform.trim(),url:form.url.trim(),subscription_format:form.subscription_format,enabled:form.enabled,sort_order:form.sort_order}
        if(id)await api.updateClientDownload(id,value)
        else await api.createClientDownload(value)
      }
      setOpen(false);setStatus('');setSystem('');await load()
    }catch(e){const message=errorText(locale,e);setFormError(message);fail(message)}
    finally{setBusy(false)}
  }
  async function change(row:Entry,remove=false){
    if(busy)return
    const name='title' in row?row.title:row.name
    if(remove&&!window.confirm(tr(`确定删除「${name}」？`,`Delete “${name}”?`)))return
    setBusy(true)
    try{
      if('title' in row){
        if(remove)await api.deleteAnnouncement(row.id)
        else await api.updateAnnouncement(row.id,{title:row.title,body:row.body,rich:row.rich,enabled:!row.enabled})
      }else{
        const {name,platform,url,sort_order,subscription_format}=row
        if(remove)await api.deleteClientDownload(row.id)
        else await api.updateClientDownload(row.id,{name,platform,url,sort_order,subscription_format,enabled:!row.enabled})
      }
      await load()
    }catch(e){fail(errorText(locale,e))}
    finally{setBusy(false)}
  }
  const systems=Array.from(new Set(rows.flatMap(r=>'platform' in r?[r.platform]:[])))
  const stateKey=(r:Entry)=>scheduled(r)?"scheduled":String(r.enabled)
  const shown=rows.filter(r=>(!status||stateKey(r)===status)&&(!system||('platform' in r&&r.platform===system)))
  const stateName=(enabled:boolean)=>notice?(enabled?tr('已发布','Published'):tr('未发布','Unpublished')):(enabled?tr('已上架','Listed'):tr('已下架','Hidden'))
  const stamp=(ms:number)=>new Date(ms).toLocaleString(locale)
  const valid=notice?form.title.trim()&&(form.rich?excerpt(form.body):form.body.trim()):form.name.trim()&&form.platform.trim()&&form.url.trim()
  return <div className="page content-manager">
    <div className="page-header"><h1>{notice?tr('公告管理','Announcements'):tr('客户端下载','Client downloads')}</h1>
      <button className="primary" disabled={busy} onClick={()=>edit()}><Plus size={16}/>{notice?tr('发布','Publish'):tr('添加','Add')}</button>
    </div>
    <div className="monitor-tabs">
      {(notice?['','scheduled','true','false']:['','true','false']).map(key=><button key={key} aria-pressed={status===key} onClick={()=>setStatus(key)}>
        {key==="scheduled"?tr("待发布","Scheduled"):key?stateName(key==='true'):tr('全部','All')}<span>{rows.filter(r=>!key||stateKey(r)===key).length}</span>
      </button>)}
    </div>
    {error&&<button className="table-button" onClick={()=>void load()}>{tr('加载失败，重试','Loading failed. Retry')}</button>}
    <DataTable<Entry> proportional loading={loading} rows={shown} rowKey={r=>r.id} labels={tableLabels(locale)}
      searchValue={r=>'title' in r?r.title+' '+r.body:[r.name,r.platform,r.url,r.subscription_format].join(' ')}
      searchPlaceholder={notice?tr('搜索标题或内容','Search title or body'):tr('搜索名称、平台或下载地址','Search name, platform or URL')}
      empty={rows.length?tr('没有符合条件的记录','No matches'):notice?tr('暂无公告','No announcements'):tr('暂无客户端','No downloads')}
      toolbar={<>
        {!notice&&<select aria-label={tr('按系统筛选','Filter by platform')} value={system} onChange={e=>setSystem(e.target.value)}>
          <option value="">{tr('全部系统','All platforms')}</option>{systems.map(p=><option key={p}>{p}</option>)}
        </select>}
        <span className="result-count">{notice?tr('用户首页展示最新 50 条已发布公告','Latest 50 published notices appear on the portal'):tr('序号越小，展示越靠前','Lower numbers appear first')}</span>
      </>}
      actions={[
        {label:tr('编辑','Edit'),disabled:()=>busy,onClick:edit},
        {label:r=>scheduled(r)?tr('取消定时','Cancel schedule'):notice?(r.enabled?tr('撤下','Unpublish'):tr('发布公告','Publish')):(r.enabled?tr('下架','Hide'):tr('上架','List')),disabled:()=>busy,onClick:r=>void change(r)},
        {label:tr('删除','Delete'),danger:true,disabled:()=>busy,onClick:r=>void change(r,true)}
      ]}
      columns={contentColumns(locale,notice,stateName,stamp,edit)}/>
    {open&&<div className="modal-backdrop"><form className="modal content-editor" role="dialog" aria-modal="true" onSubmit={submit}>
      <header><h2>{notice?(id?tr('编辑公告','Edit announcement'):tr('发布公告','New announcement')):(id?tr('编辑客户端','Edit client'):tr('添加客户端','Add client'))}</h2>
        <button type="button" disabled={busy} aria-label={tr('关闭','Close')} onClick={()=>setOpen(false)}><X/></button></header>
      <div className="editor-panes">
        <div className="form-stack">
          {notice?<><label>{tr('标题','Title')}<input autoFocus required placeholder={tr('标题','Title')} value={form.title} onChange={e=>patch({title:e.target.value})}/></label>
            <Editor locale={locale} body={form.body} rich={form.rich} onChange={(body,rich)=>patch({body,rich})}/>
            <div className="release-time">
              <div className="format-picker" role="group" aria-label={tr('发布方式','Publication')}>
                <button type="button" aria-pressed={form.enabled&&!form.at} onClick={()=>patch({enabled:true,at:''})}>{tr('立即发布','Publish now')}</button>
                <button type="button" aria-pressed={!!form.at} onClick={()=>patch({enabled:true,at:form.at||localTime(Date.now()+3600000)})}>{tr('定时发布','Schedule')}</button>
                <button type="button" aria-pressed={!form.enabled} onClick={()=>patch({enabled:false,at:''})}>{tr('草稿','Draft')}</button>
              </div>
              {form.at&&<label>{tr('发布时间','Publish at')} · {Intl.DateTimeFormat().resolvedOptions().timeZone}
                <input required type="datetime-local" defaultValue={form.at} onChange={e=>patch({at:e.target.value||' '})}/></label>}
            </div></>:<>
            <label>{tr('名称','Name')}<input autoFocus required placeholder={tr('名称','Name')} value={form.name} onChange={e=>patch({name:e.target.value})}/></label>
            <label>{tr('平台','Platform')}<input required list="platform-choices" placeholder={tr('平台','Platform')} value={form.platform} onChange={e=>patch({platform:e.target.value})}/></label>
            <datalist id="platform-choices">{Array.from(new Set(['Windows','macOS','Android','iOS','Linux',...systems])).map(p=><option key={p}>{p}</option>)}</datalist>
            <label>{tr('下载地址','Download URL')}<input type="url" required pattern="https://.*" placeholder="https://" value={form.url} onChange={e=>patch({url:e.target.value})}/></label>
            <div className="content-pair">
              <label>{tr('订阅格式','Subscription format')}<select value={form.subscription_format} onChange={e=>patch({subscription_format:e.target.value as Format})}>{Object.entries(formatNames).map(([k,v])=><option value={k} key={k}>{v}</option>)}</select></label>
              <label>{tr('展示顺序','Order')}<input type="number" min="0" required value={form.sort_order} onChange={e=>patch({sort_order:Number(e.target.value)})}/></label>
            </div>
          </>}
          {!notice&&<label className="visibility-control"><input type="checkbox" checked={form.enabled} onChange={e=>patch({enabled:e.target.checked})}/>{tr('在用户首页显示','Show on user home')}</label>}
          {formError&&<div role="alert" className="form-error">{formError}</div>}
        </div>
        <section className="live-preview"><h3>{tr('用户视图预览','User preview')}</h3>
          {notice?<article><strong>{form.title||tr('公告标题','Announcement title')}</strong><Content rich={form.rich} body={form.body||tr('输入正文后在这里预览','Your message will appear here.')}/></article>
            :<article><strong>{form.name||tr('客户端名称','Client name')}</strong><p>{form.platform||'—'} · {formatNames[form.subscription_format]}</p>
              {/^https:\/\/[^/\s]/.test(form.url)&&<a href={form.url} target="_blank" rel="noopener noreferrer">{tr('检查下载链接 ↗','Check download link ↗')}</a>}</article>}
          {!form.enabled&&<p>{tr('保存后仅管理员可见','Visible only to administrators after saving')}</p>}
        </section>
      </div>
      <footer><button type="button" disabled={busy} onClick={()=>setOpen(false)}>{tr('取消','Cancel')}</button>
        <button className="primary" disabled={busy||!valid}>{busy?tr('保存中…','Saving…'):notice&&form.enabled&&form.at?tr('确认定时发布','Schedule publication'):id?tr('保存修改','Save changes'):notice?(form.enabled?tr('确认发布','Publish'):tr('保存草稿','Save draft')):tr('确认添加','Add')}</button></footer>
    </form></div>}
  </div>
}

function contentColumns(locale:Locale,notice:boolean,state:(enabled:boolean)=>string,stamp:(ms:number)=>string,edit:(r:Entry)=>void):import('./DataTable').TableColumn<Entry>[]{
  const tr=(zh:string,en:string)=>say(locale,zh,en)
  const columns:import('./DataTable').TableColumn<Entry>[]=[
    {id:'name',label:notice?tr('标题','Title'):tr('名称','Name'),width:210,hideable:false,sortValue:r=>'title'in r?r.title:r.name,render:r=><button className="trace-link" onClick={()=>edit(r)}>{'title'in r?r.title:r.name}</button>},
  ]
  if(notice)columns.push(
    {id:'body',label:tr('内容','Content'),width:360,render:r=><span className="notice-excerpt">{'body'in r?(r.rich?excerpt(r.body):r.body):''}</span>},
    {id:'created',label:tr('创建时间','Created'),width:190,sortValue:r=>r.created_at_ms,render:r=>stamp(r.created_at_ms)},
    {id:'published',label:tr('发布时间','Publish time'),width:190,sortValue:r=>'title'in r?r.publish_at_ms??r.created_at_ms:0,render:r=>'title'in r&&r.enabled?stamp(r.publish_at_ms??r.created_at_ms):'—'}
  )
  else columns.push(
    {id:'platform',label:tr('平台','Platform'),width:140,sortValue:r=>'platform'in r?r.platform:'',render:r=>'platform'in r?r.platform:''},
    {id:'url',label:tr('下载地址','Download URL'),width:220,render:r=>'url'in r&&<a className="trace-link" href={r.url} title={r.url} target="_blank" rel="noopener noreferrer">{r.url.split('/')[2]} ↗</a>},
    {id:'format',label:tr('订阅格式','Subscription format'),width:150,sortValue:r=>'subscription_format'in r?r.subscription_format:'',render:r=>'subscription_format'in r?formatNames[r.subscription_format]:''},
    {id:'order',label:tr('顺序','Order'),width:100,sortValue:r=>'sort_order'in r?r.sort_order:0,render:r=>'sort_order'in r?r.sort_order:''}
  )
  columns.push({id:'state',label:tr('状态','Status'),width:125,sortValue:r=>Number(r.enabled),render:r=>scheduled(r)?<span className="badge">{tr('待发布','Scheduled')}</span>:<span className={'badge '+(r.enabled?'good':'neutral')}>{state(r.enabled)}</span>})
  return columns
}

export function GuidesPage({locale,fail}:Props){
  const tr=(zh:string,en:string)=>say(locale,zh,en)
  const [rows,setRows]=useState<ClientDownload[]>([])
  const [loading,setLoading]=useState(true)
  const [item,setItem]=useState<ClientDownload>()
  const [body,setBody]=useState('')
  const [busy,setBusy]=useState(false)
  const [error,setError]=useState('')
  async function load(){
    setLoading(true)
    try{setRows((await api.clientDownloads()).clients)}
    catch(e){fail(errorText(locale,e))}
    finally{setLoading(false)}
  }
  useEffect(()=>{void load()},[])
  function edit(c:ClientDownload){
    setItem(c)
    setError('')
    setBody(c.guide||template(c,locale))
  }
  async function save(enabled:boolean,reset=false){
    if(!item||busy)return
    if(reset&&!window.confirm(tr('删除自定义内容并恢复内置教程？','Delete the custom text and restore the default guide?')))return
    setBusy(true)
    try{
      await api.saveGuide(item.id,reset?'':body,enabled)
      setItem(undefined)
      await load()
    }catch(e){setError(errorText(locale,e))}
    finally{setBusy(false)}
  }
  const state=(c:ClientDownload)=>c.guide_enabled?tr('已发布','Published'):c.guide?tr('草稿','Draft'):tr('内置教程','Default')
  const disabled=busy||!excerpt(body)
  return <div className="page content-manager">
    <div className="page-header"><h1>{tr('文档管理','Client guides')}</h1></div>
    <DataTable<ClientDownload> proportional rows={rows} loading={loading} labels={tableLabels(locale)} rowKey={c=>c.id}
      searchPlaceholder={tr('搜索客户端或系统','Search clients or platforms')} searchValue={c=>[c.name,c.platform,c.subscription_format].join(' ')}
      empty={tr('请先在「客户端下载」中添加客户端。','Add a client in Client downloads first.')}
      toolbar={<span className="result-count">{tr('每个客户端有一份教程，用户可在「我的订阅」中查看。','One guide per client, available in My subscription.')}</span>}
      columns={[
        {id:'client',label:tr('客户端','Client'),width:250,sortValue:c=>c.name,render:c=><strong>{c.name}</strong>},
        {id:'platform',label:tr('系统','Platform'),width:150,render:c=>c.platform},
        {id:'format',label:tr('订阅格式','Format'),width:150,render:c=>formatNames[c.subscription_format]},
        {id:'state',label:tr('教程状态','Guide'),width:160,render:c=><span className={'badge '+(c.guide_enabled?'good':'neutral')}>{state(c)}</span>},
        {id:'visibility',label:tr('用户可见内容','Visible to users'),width:180,render:c=>!c.enabled?tr('客户端已下架','Hidden'):c.guide_enabled?tr('自定义教程','Custom guide'):tr('内置教程','Default guide')},
        {id:'edit',label:tr('操作','Action'),width:120,render:c=><button className="trace-link" onClick={()=>edit(c)}>{tr('编辑教程','Edit guide')}</button>}
      ]}/>
    {item&&<div className="modal-backdrop"><section role="dialog" aria-modal="true" className="modal content-editor guide-editor">
      <header><h2>{item.name}</h2><button disabled={busy} aria-label={tr('关闭','Close')} onClick={()=>setItem(undefined)}><X/></button></header>
      <div className="editor-panes">
        <div className="form-stack">
          <Editor guide locale={locale} body={body} rich onChange={(value,rich)=>{
            if(rich)setBody(value)
            else{const el=document.createElement('div');el.textContent=value;setBody(el.innerHTML)}
          }}/>
          <span>{tr('用户可直接复制自己的订阅地址。请勿在正文粘贴私人链接。','Users copy their own URL. Never include private links here.')}</span>
          {error&&<div role="alert" className="form-error">{error}</div>}
        </div>
        <div className="live-preview">
          <article><h3>{tr("阅读预览","Preview")}</h3><Content rich body={body}/></article>
          {!item.enabled&&<p>{tr('客户端已下架，上架后用户才能看到教程。','This app must be listed before users can see the guide.')}</p>}
        </div>
      </div>
      <footer>{item.guide&&<button disabled={busy} onClick={()=>void save(false,true)}>{tr('恢复内置教程','Restore default')}</button>}
        <button disabled={disabled} onClick={()=>void save(false)}>{item.guide_enabled?tr('撤下并保存草稿','Unpublish and save draft'):tr('保存草稿','Save draft')}</button>
        <button disabled={disabled} className="primary" onClick={()=>void save(true)}>{tr('发布教程','Publish guide')}</button>
      </footer>
    </section></div>}
  </div>
}
