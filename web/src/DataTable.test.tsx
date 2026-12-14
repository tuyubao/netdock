// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { afterEach, describe, expect, test } from 'vitest'
import { DataTable } from './DataTable'

const styles = readFileSync(fileURLToPath(import.meta.url).replace(/DataTable\.test\.tsx$/, 'styles.css'), 'utf8')

describe('DataTable', () => {
  afterEach(cleanup)
  const rows = [{ id: 'b', name: 'Beta', status: 'OFFLINE' }, { id: 'a', name: 'Alpha', status: 'ONLINE' }]

  test('sorts rows and lets the operator hide optional columns', () => {
    render(<DataTable rows={rows} rowKey={(row) => row.id} columns={[
      { id: 'name', label: '名称', render: (row) => row.name, sortValue: (row) => row.name, hideable: false },
      { id: 'status', label: '状态', render: (row) => row.status, sortValue: (row) => row.status },
    ]} empty="暂无数据" />)
    fireEvent.click(screen.getByRole('button', { name: '按名称排序' }))
    expect(screen.getAllByRole('row')[1].textContent).toContain('Alpha')
    fireEvent.click(screen.getByRole('button', { name: '设置显示列' }))
    fireEvent.click(screen.getByRole('checkbox', { name: '状态' }))
    expect(screen.queryByRole('columnheader', { name: /状态/ })).toBeNull()
  })

  test('keeps existing rows visible while a refresh is loading', () => {
    const props = {
      rows: [{ id: 'one', name: 'Existing row' }],
      rowKey: (row: { id: string }) => row.id,
      columns: [{ id: 'name', label: 'Name', render: (row: { name: string }) => row.name }],
      empty: 'Empty',
    }
    const { rerender } = render(<DataTable {...props} loading={false} />)
    rerender(<DataTable {...props} loading />)
    expect(screen.getByText('Existing row')).toBeTruthy()
  })

  test('filters rows through the shared Cloudflare-style search field', () => {
    render(<DataTable rows={rows} rowKey={(row) => row.id} columns={[
      { id: 'name', label: '名称', render: (row) => row.name },
      { id: 'status', label: '状态', render: (row) => row.status },
    ]} searchValue={(row) => `${row.name} ${row.status}`} searchPlaceholder="搜索节点" empty="暂无数据" />)
    fireEvent.change(screen.getByRole('searchbox', { name: '搜索节点' }), { target: { value: 'Alpha' } })
    expect(screen.getByText('Alpha')).toBeTruthy()
    expect(screen.queryByText('Beta')).toBeNull()
  })

  test('keeps the settings and action column inside the table width', () => {
    const { container } = render(<DataTable rows={rows} rowKey={(row) => row.id} columns={[
      { id: 'name', label: '名称', width: 300, render: (row) => row.name },
      { id: 'status', label: '状态', width: 200, render: (row) => row.status },
    ]} empty="暂无数据" />)
    const dataColumns = container.querySelectorAll('colgroup col')
    expect(dataColumns[0].getAttribute('style')).toContain('100% - 56px')
    expect(dataColumns[2].getAttribute('style')).toContain('56px')
    expect(container.querySelector('.column-resizer')).toBeNull()
  })

  test('removes the orphan heading divider and preserves all four table corners', () => {
    expect(styles).toMatch(/\.panel:has\(>\.data-table-region\)>\.section-title\{border-bottom:0\}/)
    expect(styles).toMatch(/\.data-table th:first-child\{border-top-left-radius:6px\}/)
    expect(styles).toMatch(/\.data-table th:last-child\{border-top-right-radius:6px\}/)
    expect(styles).toMatch(/\.data-table tbody tr:last-child td:first-child\{border-bottom-left-radius:6px\}/)
    expect(styles).toMatch(/\.data-table tbody tr:last-child td:last-child\{border-bottom-right-radius:6px\}/)
  })

  test('does not render secondary small-print content in table cells', () => {
    const { container } = render(<DataTable rows={rows} rowKey={(row) => row.id} columns={[
      { id: 'name', label: '名称', render: (row) => <><strong>{row.name}</strong><small>internal detail</small></> },
    ]} empty="暂无数据" />)
    expect(container.querySelector('tbody small')).toBeNull()
    expect(screen.getByText('Beta')).toBeTruthy()
  })

  test('closes table menus when the operator clicks outside the table', () => {
    render(<DataTable rows={rows} rowKey={(row) => row.id} columns={[
      { id: 'name', label: '名称', render: (row) => row.name },
      { id: 'status', label: '状态', render: (row) => row.status },
    ]} actions={[{ label: '编辑', onClick: () => undefined }]} empty="暂无数据" />)

    fireEvent.click(screen.getByRole('button', { name: '操作 b' }))
    expect(screen.getByRole('button', { name: '编辑' })).toBeTruthy()
    fireEvent.pointerDown(document.body)
    expect(screen.queryByRole('button', { name: '编辑' })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: '设置显示列' }))
    expect(screen.getByRole('checkbox', { name: '状态' })).toBeTruthy()
    fireEvent.pointerDown(document.body)
    expect(screen.queryByRole('checkbox', { name: '状态' })).toBeNull()
  })
})

test('bounds rendered rows and searches across pages', () => {
  const rows = Array.from({ length: 1000 }, (_, i) => String(i))
  const view = render(<DataTable rows={rows} rowKey={String} searchValue={String} empty="empty"
    columns={[{ id: 'id', label: 'ID', render: String }]} />)
  expect(view.container.querySelectorAll('tbody tr')).toHaveLength(50)
  fireEvent.click(screen.getByText('下一页'))
  expect(screen.getByText('50')).toBeTruthy()
  fireEvent.change(screen.getByRole('searchbox'), { target: { value: '999' } })
  expect(screen.getByText('999')).toBeTruthy()
  view.unmount()
})
