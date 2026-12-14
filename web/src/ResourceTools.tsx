import {useEffect, useState} from 'react'
import {X} from 'lucide-react'
import {api} from './api'
import {say, errorText, displayLabel} from './i18n'
import type {Locale, Node, TrafficReport, Inbound} from './types'

export function endpoint(host?:string, port?:number) {
  if (!host || !port) return ''
  return (host.includes(':') && !host.startsWith('[') ? '['+host+']' : host)+':'+port
}

export function NodeUsage({node,locale,close,format}:{node:Node;locale:Locale;close:()=>void;format:(n:number)=>string}) {
  const [days,setDays] = useState(1)
  const [data,setData] = useState<TrafficReport>()
  const [error,setError] = useState('')
  useEffect(()=>{
    let active = true
    const until=Date.now()
    setError(''); setData(undefined)
    api.trafficRanking(node.id,until-days*86400000,until).then(report=>{if(active)setData(report)})
      .catch(e=>{if(active)setError(errorText(locale,e))})
    return ()=>{active=false}
  },[days,node.id,locale])
  const entries=data?.entries ?? []
  return <div className="modal-backdrop"><section className="modal" role="dialog" aria-label={node.name}>
    <header><h2>{node.name} · {say(locale,'用户流量排行','Top users')}</h2><button aria-label={say(locale,'关闭','Close')} onClick={close}><X/></button></header>
    <div className="form-stack">
      <div className="range-options">{[1,7,30].map(n=><button key={n} aria-pressed={days===n} onClick={()=>setDays(n)}>{say(locale,`近 ${n} 天`,`Last ${n}d`)}</button>)}</div>
      {error ? <div role="alert">{error}</div> : !data ? say(locale,'正在读取用量…','Loading usage…') : <>
        {(data.integrity!=='COMPLETE'||data.gaps?.length>0) && <div className="inline-warning">{say(locale,'流量统计可能不完整','Traffic data may be incomplete')} · {displayLabel(locale,data.integrity)}</div>}
        <div className="row-detail">{say(locale,'按上传和下载合计排序，最多显示 50 人','Top 50 by combined upload and download')}</div>
        {!entries.length && say(locale,'这段时间内没有流量记录。','No usage during this period.')}
        {entries.map(e=><div key={e.user_id} className="usage-line"><strong>{e.display_name}</strong><b>{format(e.total_bytes)}</b>
          <progress max={Math.max(1,entries[0].total_bytes)} value={e.total_bytes}/>
          <span>↑ {format(e.uplink_bytes)}　↓ {format(e.downlink_bytes)}</span>
        </div>)}
      </>}
    </div>
  </section></div>
}

export function InboundImpact({value,locale}:{value:Inbound;locale:Locale}) {
  const [count,setCount]=useState<number>()
  useEffect(()=>{
    let active=true
    api.users(value.node_id).then(r=>{
      if(active)setCount(r.users.filter(u=>u.credentials?.some(c=>c.assigned && c.inbound_id===value.id)).length)
    }).catch(()=>{if(active)setCount(-1)})
    return ()=>{active=false}
  },[value.id,value.node_id])
  return <span>{count==null ? say(locale,'正在检查分配情况…','Checking assignments…') : count<0 ? say(locale,'无法获取已分配人数','Assignments unavailable') : say(locale,`已分配给 ${count} 位用户`,`Assigned to ${count} users`)}</span>
}
