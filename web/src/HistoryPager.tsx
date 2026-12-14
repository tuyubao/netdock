import { say } from './i18n'
import type { Locale } from './types'

export const batchSize = 50

export function HistoryPager({locale, offset, total, busy, move}: {
  locale: Locale; offset: number; total: number; busy: boolean; move: (offset: number) => void
}) {
  if (total <= batchSize && !offset) return null
  return <nav className="history-pager" aria-label={say(locale,'历史记录翻页','History pagination')}>
    <span>{offset < total ? `${offset+1}–${Math.min(total,offset+batchSize)} / ${total}` : '—'}</span>
    <button className="table-button" disabled={busy || !offset} onClick={() => move(offset-batchSize)}>{say(locale,'上一页','Previous')}</button>
    <button className="table-button" disabled={busy || offset+batchSize >= total} onClick={() => move(offset+batchSize)}>{say(locale,'下一页','Next')}</button>
  </nav>
}
