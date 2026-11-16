// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, test, vi } from 'vitest'
import { NodesPage } from './PhasePages'

const { apiMock } = vi.hoisted(() => ({ apiMock: {
  controlNodes: vi.fn(),
  remoteObserve: vi.fn(),
  remoteReconcile: vi.fn(),
  remoteRestart: vi.fn(),
} }))
vi.mock('./api', async () => {
  const actual = await vi.importActual<typeof import('./api')>('./api')
  return { ...actual, api: { ...actual.api, ...apiMock } }
})

const node = { id: 'node-1', name: 'Visible immediately', core_type: 'xray', desired_generation: 1, observed_generation: 1, status: 'ACTIVE' }

describe('NodesPage initial data', () => {
  afterEach(() => { cleanup(); vi.clearAllMocks() })

  test('shows nodes already loaded by the application while background refresh is pending', () => {
    apiMock.controlNodes.mockReturnValue(new Promise(() => undefined))
    render(<NodesPage locale="zh-CN" role="OWNER" selected="node-1" initialNodes={[node]} onSelect={vi.fn()} onChanged={vi.fn()} fail={vi.fn()} />)
    expect(screen.getByText('Visible immediately')).toBeTruthy()
  })

  test('shows only useful node actions with clear operator labels', () => {
    apiMock.controlNodes.mockReturnValue(new Promise(() => undefined))
    render(<NodesPage locale="zh-CN" role="OWNER" selected="node-1" initialNodes={[node]} onSelect={vi.fn()} onChanged={vi.fn()} fail={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: '操作 node-1' }))

    expect(screen.queryByRole('button', { name: '选择' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Observe' })).toBeNull()
    expect(screen.getByRole('button', { name: '同步用户' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '重启核心' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '编辑' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '注册 Agent' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '删除' })).toBeTruthy()
  })

  test('does not dispatch synchronization or restart when confirmation is cancelled', () => {
    apiMock.controlNodes.mockReturnValue(new Promise(() => undefined))
    vi.spyOn(window, 'confirm').mockReturnValue(false)
    render(<NodesPage locale="zh-CN" role="OWNER" selected="node-1" initialNodes={[node]} onSelect={vi.fn()} onChanged={vi.fn()} fail={vi.fn()} />)

    fireEvent.click(screen.getByRole('button', { name: '操作 node-1' }))
    fireEvent.click(screen.getByRole('button', { name: '同步用户' }))
    fireEvent.click(screen.getByRole('button', { name: '操作 node-1' }))
    fireEvent.click(screen.getByRole('button', { name: '重启核心' }))

    expect(apiMock.remoteReconcile).not.toHaveBeenCalled()
    expect(apiMock.remoteRestart).not.toHaveBeenCalled()
  })
})
