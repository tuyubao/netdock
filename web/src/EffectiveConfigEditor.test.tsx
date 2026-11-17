// @vitest-environment jsdom
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { describe, expect, test, vi } from 'vitest'
import { Config } from './App'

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

describe('full configuration editor', () => {
  test('keeps managed sections read-only and waits for save and apply', async () => {
    render(<Config locale="zh-CN" node="node-1" role="OWNER" agentManaged={false} fail={vi.fn()} />)
    const editor = await screen.findByLabelText('可编辑配置')
    expect(screen.getByLabelText('完整配置只读预览').textContent).toContain('managed')
    fireEvent.change(editor, { target: { value: '{"log":{"loglevel":"info"}}' } })
    fireEvent.click(screen.getByRole('button', { name: '保存并应用' }))
    await waitFor(() => expect(apiMock.applyEffectiveConfig).toHaveBeenCalledWith('node-1', { log: { loglevel: 'info' } }, 'desired-1', 'applied-1'))
    await screen.findByText('配置已应用，Xray 健康检查通过。')
  })
})
