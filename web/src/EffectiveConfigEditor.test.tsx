// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'
import { Config } from './App'
import { readFileSync } from 'node:fs'

const styles = readFileSync('src/styles.css', 'utf8')

const apiMock = vi.hoisted(() => ({
  effectiveConfig: vi.fn(async () => ({
    content: { log: { loglevel: 'warning' }, inbounds: [{ tag: 'managed' }] },
    editable_content: { log: { loglevel: 'warning' } },
    desired_sha256: 'desired-1', applied_sha256: 'applied-1',
    protected: [{ path: '/inbounds', start: 0, end: 0 }],
  })),
  applyEffectiveConfig: vi.fn(async () => ({ id: 'apply-1', state: 'VALIDATING' })),
  configApply: vi.fn(async () => ({ id: 'apply-1', state: 'SUCCEEDED' })),
}))

vi.mock('./api', async () => {
  const actual = await vi.importActual<typeof import('./api')>('./api')
  return { ...actual, api: { ...actual.api, ...apiMock } }
})

describe('full configuration view', () => {
  afterEach(cleanup)
  beforeEach(() => apiMock.effectiveConfig.mockClear())

  test('shows one read-only canonical document and refreshes it', async () => {
    render(<Config locale="zh-CN" node="node-1" role="OWNER" agentManaged={false} fail={vi.fn()} />)
    expect((await screen.findAllByLabelText('完整配置只读预览'))).toHaveLength(1)
    const preview = screen.getByLabelText('完整配置只读预览')
    expect(preview.textContent).toContain('managed')
    expect(screen.queryByText("node-1.json")).toBeNull()
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "managed" } })
    expect(preview.querySelector(".json-match")?.textContent).toContain("managed")
    fireEvent.click(screen.getByRole('button', {name:'日志'}))
    expect(preview.textContent).toContain('warning')
    expect(preview.textContent).not.toContain('managed')
    fireEvent.click(screen.getByRole('button', {name:'自动换行'}))
    expect(preview.classList.contains('wrap-lines')).toBe(true)
    fireEvent.click(screen.getByRole('button', {name:'所有配置'}))
    expect(preview.textContent).toContain('managed')
    expect(preview.getAttribute('tabindex')).toBe('0')
    expect(styles).toMatch(/\.json-editor\.readonly\s*\{[^}]*height:calc\(100vh - 220px\)[^}]*resize:none/)
    expect(screen.queryByLabelText('可编辑配置')).toBeNull()
    expect(screen.queryByRole('button', { name: '保存并应用' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: '刷新' }))
    await waitFor(() => expect(apiMock.effectiveConfig).toHaveBeenCalledTimes(2))
  })
})
