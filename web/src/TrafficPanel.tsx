import { useEffect, useState } from 'react'
import { api } from './api'
import { say } from './i18n'
import type { Locale, Overview, TrafficReport } from './types'

export function TrafficPanel({ overview, hostID, locale, format, openHealth }: {
  overview: Overview
  hostID?: string
  locale: Locale
  format: (n: number) => string
  openHealth?: (id: string) => void
}) {
  const [choice, setChoice] = useState('')
  const [report, setReport] = useState<TrafficReport>()
  const [failed, setFailed] = useState(false)
  const [index, setIndex] = useState<number>()
  const { nodes, since_ms: start, until_ms: end } = overview
  const target = nodes.find(n => n.id === (choice || hostID)) ?? (nodes.length === 1 ? nodes[0] : undefined)
  const id = target?.id
  const step = (end - start <= 86400000 ? 1 : end - start <= 604800000 ? 6 : 24) * 3600000
  const first = Math.floor(start / step) * step
  useEffect(() => {
    const controller = new AbortController()
    let active = true
    setReport(undefined)
    setIndex(undefined)
    setFailed(false)
    if (id && end > start) {
      api.trafficSeries(id, start, end, step, controller.signal).then(data => {
        if (active) setReport(data)
      }).catch(() => { if (active) setFailed(true) })
    }
    return () => { active = false; controller.abort() }
  }, [id, overview, start, end, step])
  const points = report?.points ?? []
  const lookup = new Map(points.map(p => [p.bucket_start_ms, p]))
  const slots = Array.from({ length: Math.min(32, Math.max(0, Math.ceil((end - first) / step))) }, (_, i) => first + step * i)
  const peak = Math.max(1, ...points.map(p => p.uplink_bytes + p.downlink_bytes))
  const label = (ms: number) => new Date(ms).toLocaleString(locale, step === 3600000
    ? { hour: '2-digit', minute: '2-digit', hour12: false }
    : { month: 'numeric', day: 'numeric', ...(step < 86400000 && {hour: '2-digit', hour12: false}) })
  const period = (ms: number) => label(Math.max(start, ms)) + (step < 86400000 ? ' – ' + label(Math.min(end, ms + step)) : '')
  const selected = index === undefined ? points : points.filter(p => p.bucket_start_ms === index)
  const sum = (key: 'uplink_bytes'|'downlink_bytes') => format(selected.reduce((v, p) => v + p[key], 0))
  return <section className="traffic-panel">
    <div className="traffic-heading">
      <h2>{say(locale,'节点流量','Node traffic')}</h2>
      {nodes.length > 1 && <select aria-label={say(locale,'查看流量的节点','Traffic node')} value={id ?? ''} onChange={e => setChoice(e.target.value)}>
        {!id && <option value="">{say(locale,'选择节点','Select node')}</option>}
        {nodes.map(n => <option key={n.id} value={n.id}>{n.name}</option>)}
      </select>}
      {id && openHealth && <button className="text-action" onClick={() => openHealth(id)}>{say(locale,'检查服务','Check health')} ↗</button>}
    </div>
    {failed ? <p>{say(locale,'流量读取失败，请刷新重试。','Could not load traffic. Refresh to retry.')}</p>
      : !id ? <p>{say(locale,'选择节点后查看流量。','Choose a node to see traffic.')}</p>
      : !report ? <p>{say(locale,'正在读取流量…','Loading traffic…')}</p>
      : !points.length ? <p>{say(locale,'这段时间没有流量记录。','No recorded traffic for this period.')}</p>
      : <>
      <div className="traffic-key">
        {index !== undefined && <span>{period(index)}</span>}
        {selected.length ? <><span>{say(locale,'上传','Upload')} <b>{sum('uplink_bytes')}</b></span>
        <span>{say(locale,'下载','Download')} <b>{sum('downlink_bytes')}</b></span></> : say(locale,'无记录','No record')}
      </div>
      <div className="traffic-bars" onMouseLeave={() => setIndex(undefined)} onBlur={() => setIndex(undefined)}>
        {slots.map(ms => {
          const p = lookup.get(ms)
          return <button key={ms} aria-label={period(ms) + (p ? ' ↑ ' + format(p.uplink_bytes) + ' ↓ ' + format(p.downlink_bytes) : say(locale,' 无记录',' No record'))}
            onMouseEnter={() => setIndex(ms)} onFocus={() => setIndex(ms)} onClick={() => setIndex(ms)}
            className={index === ms ? 'selected' : ''}>
            {p && <><i style={{height: p.uplink_bytes / peak * 100 + '%'}}/><i style={{height: p.downlink_bytes / peak * 100 + '%'}}/></>}
          </button>
        })}
      </div>
      <div className="traffic-axis">{[start, (start + end) / 2, end].map(ms => <span key={ms}>{label(ms)}</span>)}</div>
      </>}
    {report && report.integrity !== 'COMPLETE' && <div className="traffic-warning">{say(locale,'该时段的流量记录可能不完整','Traffic data may be incomplete')}</div>}
  </section>
}
