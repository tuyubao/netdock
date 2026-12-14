import { useEffect, useMemo, useRef, useState } from 'react'
import { ArrowDown, ArrowUp, Braces, Code2, Search, WrapText } from 'lucide-react'
import { say } from './i18n'
import type { Locale } from './types'

function colorLine(line: string) {
  const parts = line.match(/^(\s*)("(?:[^"\\]|\\.)*": )?(.+?)(,?)$/)
  if (!parts) return line
  const [, space, key, value, comma] = parts
  const kind = value.startsWith('"') ? 'string' : /^[-\d]|^(true|false|null)$/.test(value) ? 'literal' : ''
  return <>{space}{key && <span className="json-key">{key}</span>}<span className={kind}>{value}</span>{comma}</>
}

export function ConfigPreview({ content, locale }: { content: Record<string, unknown>; locale: Locale }) {
  const [section, setSection] = useState<string | null>(null)
  const [wrap, setWrap] = useState(false)
  const editor = useRef<HTMLPreElement>(null)
  const labels: Record<string,string> = {
    log:'日志', inbounds:'入站', outbounds:'出站', routing:'路由', dns:'DNS', api:'管理接口',
    stats:'统计', policy:'策略', transport:'传输', reverse:'反向代理', observatory:'连接观测', metrics:'监控指标',
  }
  const keys = Object.keys(content)
  const current = section !== null && keys.includes(section) ? section : null
  const [query, setQuery] = useState('')
  const [index, setIndex] = useState(0)
  const active = useRef<HTMLSpanElement>(null)
  const text = useMemo(() => JSON.stringify(current === null ? content : { [current]: content[current] }, null, 2), [content, current])
  const lines = useMemo(() => text.split('\n'), [text])
  const matches = useMemo(() => {
    const term = query.trim().toLowerCase()
    return term ? lines.flatMap((line, i) => line.toLowerCase().includes(term) ? [i] : []) : []
  }, [lines, query])
  const position = matches.length ? index % matches.length : 0
  const selected = matches[position]
  const step = (direction: number) => {
    if (matches.length) setIndex((position + direction + matches.length) % matches.length)
  }
  useEffect(() => {
    active.current?.scrollIntoView?.({ block: 'nearest' })
  }, [selected, lines])
  useEffect(() => {
    if (editor.current && !query) editor.current.scrollTop = 0
  }, [current, query])
  const title = say(locale, '查找配置', 'Find in configuration')
  return <section className="editor-panel managed-config config-browser">
    <nav className="config-outline" aria-label={say(locale,'配置目录','Configuration sections')}>
      {[null, ...keys].map(key => {
        const value = key === null ? content : content[key]
        const count = Array.isArray(value) ? value.length : null
        return <button type="button" key={key === null ? 'all' : 'part-' + key} aria-pressed={key === current}
          onClick={() => { setSection(key); setQuery(''); setIndex(0) }}>
          {key === null ? <Braces size={15}/> : <Code2 size={15}/>}
          {key === null ? say(locale,'所有配置','All sections') : say(locale, Object.prototype.hasOwnProperty.call(labels,key) ? labels[key] : key, key)}
          {count !== null && <span>{count}</span>}
        </button>
      })}
    </nav>
    <div className="config-code">
    <div className="editor-toolbar">
      <div><Code2 size={17} /><strong>{current ?? 'config.json'}</strong><span className="readonly-tag">{say(locale, '只读', 'Read only')}</span></div>
      <button className="wrap-code" aria-pressed={wrap} onClick={() => setWrap(!wrap)}><WrapText size={15}/>{say(locale,'自动换行','Wrap')}</button>
      <div className="config-find">
        <Search size={15} />
        <input type="search" value={query} placeholder={title} aria-label={title}
          onChange={e => { setQuery(e.target.value); setIndex(0) }}
          onKeyDown={e => {
            if (e.key === 'Enter') step(e.shiftKey ? -1 : 1)
            if (e.key === 'Escape') setQuery('')
          }} />
        {query && <output>{matches.length ? position + 1 : 0}/{matches.length}</output>}
        <button aria-label={say(locale, '上一处', 'Previous match')} disabled={!matches.length} onClick={() => step(-1)}><ArrowUp size={14} /></button>
        <button aria-label={say(locale, '下一处', 'Next match')} disabled={!matches.length} onClick={() => step(1)}><ArrowDown size={14} /></button>
      </div>
    </div>
    <pre ref={editor} className={'json-editor readonly' + (wrap ? ' wrap-lines' : '')} tabIndex={0} aria-label={say(locale, '完整配置只读预览', 'Read-only full configuration')}>
      {lines.length > 2500 ? (selected === undefined ? text :
        <>{lines.slice(0, selected).map(line => line + '\n').join('')}<span className="json-match" ref={active}>{lines[selected]}</span>{selected < lines.length - 1 && '\n' + lines.slice(selected + 1).join('\n')}</>) :
        lines.map((line, i) => <span key={i} data-number={i + 1} ref={i === selected ? active : undefined} className={i === selected ? 'json-line json-match' : 'json-line'}>{colorLine(line)}{i < lines.length - 1 ? '\n' : ''}</span>)}
    </pre>
    </div>
  </section>
}
