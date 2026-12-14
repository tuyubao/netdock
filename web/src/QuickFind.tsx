import { useEffect, useRef, useState } from 'react'
import { Search, Server, X, type LucideIcon } from 'lucide-react'
import { say } from './i18n'
import type { Locale, Node, Page } from './types'

export function QuickFind({ pages, nodes, locale, navigate }: {
  pages: [Page, string, LucideIcon][]
  nodes: Node[]
  locale: Locale
  navigate: (page: Page, nodeID?: string) => boolean
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const input = useRef<HTMLInputElement>(null)
  const [shown, setShown] = useState(false)
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(0)
  const title = say(locale, '查找页面或节点', 'Find a page or node')
  const open = () => {
    if (document.querySelector('.modal-backdrop,dialog[open]')) return
    setShown(true)
    setQuery('')
    setActive(0)
    dialog.current?.showModal()
    input.current?.focus()
  }
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        open()
      }
    }
    window.addEventListener('keydown', key)
    return () => window.removeEventListener('keydown', key)
  }, [])
  const match = (text: string) => text.toLowerCase().includes(query.trim().toLowerCase())
  const results = !shown ? [] : [
    ...pages.filter(([id, name]) => match(id + ' ' + name)).map(([id, name, icon]) => ({ id, name, icon, node: '' })),
    ...nodes.filter(n => match(n.name + ' ' + (n.advertised_host ?? ''))).slice(0, 20).map(n => ({
      id: 'health' as const, name: n.name, icon: Server, node: n.id
    })),
  ]
  const select = (index: number) => {
    const result = results[index]
    if (result && navigate(result.id, result.node)) dialog.current?.close()
  }
  return <>
    <button className="find-trigger" onClick={open} aria-label={title}><Search size={16}/><span>{title}</span><kbd>Ctrl K</kbd></button>
    <dialog className="quick-find" aria-label={title} ref={dialog} onClose={() => setShown(false)}>
      <div><Search size={18}/><input ref={input} value={query} aria-label={title} placeholder={title}
        onChange={e => { setQuery(e.target.value); setActive(0) }}
        onKeyDown={e => {
          if (e.nativeEvent.isComposing) return
          if (e.key === 'Enter') { e.preventDefault(); select(active) }
          if (results.length && ['ArrowDown', 'ArrowUp'].includes(e.key)) {
            e.preventDefault()
            const next = (active + (e.key === 'ArrowDown' ? 1 : -1) + results.length) % results.length
            setActive(next)
            dialog.current?.querySelectorAll('section button')[next]?.scrollIntoView({ block:'nearest' })
          }
        }} />
        <button aria-label={say(locale,'关闭','Close')} onClick={() => dialog.current?.close()}><X size={16}/></button>
      </div>
      <section>
        {!results.length && <p>{say(locale,'没有匹配的页面或节点','No matches')}</p>}
        {results.map(({ id, name, icon: Icon, node }, i) =>
          <button key={node ? 'node-' + node : id} className={i === active ? 'current' : ''} onClick={() => select(i)}>
            <Icon size={16}/>{name}{node && <span>{say(locale,'查看健康','View health')}</span>}
          </button>)}
      </section>
    </dialog>
  </>
}
