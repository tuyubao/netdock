import { Children, cloneElement, isValidElement, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { ChevronRight, Check, ChevronDown, ChevronUp, MoreHorizontal, Search, Settings } from 'lucide-react'

export type TableColumn<T> = {
  id: string
  label: string
  render: (row: T) => ReactNode
  sortValue?: (row: T) => string | number
  width?: number
  minWidth?: number
  hideable?: boolean
}

export type TableAction<T> = {
  label: string | ((row: T) => string)
  onClick: (row: T) => void
  danger?: boolean
  disabled?: (row: T) => boolean
}

const pageSize = 50

function withoutSmallPrint(node: ReactNode): ReactNode {
  return Children.map(node, (child) => {
    if (!isValidElement<{ children?: ReactNode }>(child)) return child
    if (child.type === 'small') return null
    if (child.props.children === undefined) return child
    return cloneElement(child, undefined, withoutSmallPrint(child.props.children))
  })
}

export function DataTable<T>({ inspect, proportional, toolbar, rows, rowKey, columns, actions = [], empty, loading = false, labels, searchValue, searchPlaceholder = '搜索' }: {
  rows: T[]
  rowKey: (row: T) => string
  columns: TableColumn<T>[]
  actions?: TableAction<T>[]
  empty: string
  loading?: boolean
  searchValue?: (row: T) => string
  inspect?: (row:T)=>ReactNode
  proportional?: boolean
  toolbar?: ReactNode
  searchPlaceholder?: string
  labels?: { sort: (label: string) => string; columns: string; actions: string; previous?: string; next?: string; loading: string }
}) {
  const copy = labels ?? { sort: (label: string) => `按${label}排序`, columns: '设置显示列', actions: '操作', loading: '加载中…' }
  const [hidden, setHidden] = useState<Set<string>>(new Set())
  const [sort, setSort] = useState<{ id: string; direction: 'asc' | 'desc' } | null>(null)
  const [page, setPage] = useState(0)
  const [query, setQuery] = useState('')
  const [settingsOpen, setSettingsOpen] = useState(false)
  const [actionOpen, setActionOpen] = useState('')
  const regionRef = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const closeOutside = (event: PointerEvent) => {
      if (!(event.target instanceof Element && regionRef.current?.contains(event.target) && event.target.closest(".table-settings-cell, .table-action-cell"))) {
        setSettingsOpen(false)
        setActionOpen('')
      }
    }
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setSettingsOpen(false)
        setActionOpen('')
      }
    }
    document.addEventListener('pointerdown', closeOutside)
    document.addEventListener('keydown', closeOnEscape)
    return () => {
      document.removeEventListener('pointerdown', closeOutside)
      document.removeEventListener('keydown', closeOnEscape)
    }
  }, [])
  const visible = columns.filter((column) => !hidden.has(column.id))
  const totalWidth = visible.reduce((sum, column) => sum + (column.width ?? 180), 0)
  const filtered = useMemo(() => !query.trim() || !searchValue ? rows : rows.filter((row) => searchValue(row).toLocaleLowerCase().includes(query.trim().toLocaleLowerCase())), [query, rows, searchValue])
  const sorted = useMemo(() => {
    if (!sort) return filtered
    const column = columns.find((item) => item.id === sort.id)
    if (!column?.sortValue) return filtered
    return [...filtered].sort((a, b) => {
      const left = column.sortValue!(a); const right = column.sortValue!(b)
      const result = typeof left === 'number' && typeof right === 'number' ? left - right : String(left).localeCompare(String(right))
      return sort.direction === 'asc' ? result : -result
    })
  }, [filtered, columns, sort])
  const toggleSort = (column: TableColumn<T>) => {
    if (!column.sortValue) return
    setPage(0)
    setActionOpen('')
    setSort((current) => current?.id === column.id ? { id: column.id, direction: current.direction === 'asc' ? 'desc' : 'asc' } : { id: column.id, direction: 'asc' })
  }
  const pageCount = Math.ceil(sorted.length / pageSize)
  const current = Math.max(0, Math.min(page, pageCount - 1))
  const start = current * pageSize
  const changePage = (index: number) => {
    setPage(index)
    setActionOpen('')
    regionRef.current?.scrollIntoView?.({ block: 'nearest' })
  }
  const [picked,pick]=useState('')
  const detail=inspect && (sorted.find(row=>rowKey(row)===picked) ?? sorted[0])
  const detailRef=useRef<HTMLDivElement>(null)
  function selectDetail(key:string) {
    pick(key)
    if (window.innerWidth < 1120) detailRef.current?.scrollIntoView?.({block:'nearest'})
  }
  const initialLoading = loading && rows.length === 0
  return <div className={detail ? 'data-table-region inspect-layout' : 'data-table-region'} ref={regionRef}>
    <div className="table-tools">{searchValue && <label className="data-table-search"><Search size={16} /><input type="search" aria-label={searchPlaceholder} placeholder={searchPlaceholder} value={query} onChange={(event) => { setQuery(event.target.value); setPage(0); setActionOpen('') }} /></label>}{toolbar}</div>
    <div className="data-table-shell"><div className="table-wrap"><table className="data-table"><colgroup>{visible.map((column) => <col key={column.id} style={{ width: proportional ? `${94 * (column.width ?? 180) / totalWidth}%` : `calc((100% - 56px) * ${(column.width ?? 180) / totalWidth})` }} />)}<col style={{ width: proportional ? '6%' : 56 }} /></colgroup>
      <thead><tr>{visible.map((column) => <th key={column.id} aria-sort={sort?.id === column.id ? (sort.direction === 'asc' ? 'ascending' : 'descending') : undefined}>
        <button className="column-sort" aria-label={column.sortValue ? copy.sort(column.label) : undefined} onClick={() => toggleSort(column)} disabled={!column.sortValue}><span>{column.label}</span>{sort?.id === column.id ? (sort.direction === 'asc' ? <ChevronUp /> : <ChevronDown />) : column.sortValue ? <ChevronDown className="sort-muted" /> : null}</button>
      </th>)}<th className="table-settings-cell"><button aria-label={copy.columns} aria-expanded={settingsOpen} onClick={() => { setActionOpen(''); setSettingsOpen((open) => !open) }}><Settings size={16} /></button>{settingsOpen && <div className="column-menu">{columns.filter((column) => column.hideable !== false).map((column) => <label key={column.id}><input type="checkbox" checked={!hidden.has(column.id)} onChange={() => { setHidden((current) => { const next = new Set(current); next.has(column.id) ? next.delete(column.id) : next.add(column.id); return next }); setSettingsOpen(false) }} /><Check size={15} />{column.label}</label>)}</div>}</th></tr></thead>
      <tbody>{initialLoading ? <tr><td colSpan={visible.length + 1}><div className="empty compact">{copy.loading}</div></td></tr> : sorted.slice(start, start + pageSize).map((row) => { const key = rowKey(row); return <tr key={key} data-selected={detail && rowKey(detail)===key ? true : undefined} onClick={inspect ? e=>{if(!(e.target as HTMLElement).closest('button'))selectDetail(key)}:undefined}>{visible.map((column) => <td key={column.id} data-label={column.label}>{withoutSmallPrint(column.render(row))}</td>)}<td className="table-action-cell">{inspect && <button aria-label={/[一-龥]/.test(copy.loading)?'查看详情':'View details'} onClick={()=>selectDetail(key)}><ChevronRight size={16}/></button>}{actions.length > 0 && <><button aria-label={`${copy.actions} ${key}`} aria-expanded={actionOpen === key} onClick={() => { setSettingsOpen(false); setActionOpen(actionOpen === key ? '' : key) }}><MoreHorizontal size={18} /></button>{actionOpen === key && <div className="row-action-menu">{actions.map((action) => { const actionLabel = typeof action.label === 'function' ? action.label(row) : action.label; return <button key={actionLabel} className={action.danger ? 'danger' : ''} disabled={action.disabled?.(row)} onClick={() => { setActionOpen(''); action.onClick(row) }}>{actionLabel}</button> })}</div>}</>}</td></tr> })}</tbody>
    </table>{!initialLoading && sorted.length === 0 && <div className="empty" aria-live="polite">{query.trim() && rows.length ? <button className="table-button" onClick={() => setQuery('')}>{/[一-鿿]/.test(copy.loading) ? '没有匹配项，清空搜索' : 'No matches. Clear search'}</button> : empty}</div>}</div></div>
    {inspect && detail && <div ref={detailRef} className="record-inspector" aria-live="polite" key={rowKey(detail)}>{inspect(detail)}</div>}
    {pageCount > 1 && <div className="table-pagination">
      <span aria-live="polite">{start + 1}–{Math.min(start + pageSize, sorted.length)} / {sorted.length}</span>
      <button type="button" disabled={!current} onClick={() => changePage(current - 1)}>{labels?.previous ?? '上一页'}</button>
      <button type="button" disabled={current + 1 >= pageCount} onClick={() => changePage(current + 1)}>{labels?.next ?? '下一页'}</button>
    </div>}
  </div>
}
