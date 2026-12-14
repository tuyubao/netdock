// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, test, vi } from 'vitest'
import { NodesPage } from './PhasePages'

const { apiMock } = vi.hoisted(() => ({ apiMock: {
  controlNodes: vi.fn(),
  remoteObserve: vi.fn(),
  updateControlNode: vi.fn(),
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
    fireEvent.change(screen.getByLabelText("筛选节点"), {target:{value:"pending"}})
    expect(screen.queryByText("Visible immediately")).toBeNull()
  })

  test('shows only useful node actions with clear operator labels', () => {
    apiMock.controlNodes.mockReturnValue(new Promise(() => undefined))
    render(<NodesPage locale="zh-CN" role="OWNER" selected="node-1" initialNodes={[node]} onSelect={vi.fn()} onChanged={vi.fn()} fail={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: '操作 node-1' }))

    expect(screen.queryByRole('button', { name: '选择' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Observe' })).toBeNull()
    expect(screen.getByRole('button', { name: '同步用户' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '重启 Xray' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '编辑' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '注册 Agent' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '删除' })).toBeTruthy()
  })

  test('does not overwrite the client endpoint on rename or cancelled address change', () => {
    apiMock.controlNodes.mockReturnValue(new Promise(() => undefined))
    apiMock.updateControlNode.mockReturnValue(new Promise(() => undefined))
    vi.spyOn(window, 'confirm').mockReturnValue(false)
    render(<NodesPage locale="zh-CN" role="OWNER" selected="node-1" initialNodes={[{ ...node, advertised_host: 'old.example.com' }]} onSelect={vi.fn()} onChanged={vi.fn()} fail={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: '操作 node-1' }))
    fireEvent.click(screen.getByRole('button', { name: '编辑' }))
    const endpoint = screen.getByLabelText('客户端连接地址')
    fireEvent.change(endpoint, { target: { value: 'new.example.com' } })
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    expect(apiMock.updateControlNode).not.toHaveBeenCalled()
    fireEvent.change(endpoint, { target: { value: 'old.example.com' } })
    fireEvent.change(screen.getByLabelText('节点名称'), { target: { value: 'renamed' } })
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    expect(apiMock.updateControlNode).toHaveBeenCalledWith('node-1', { name: 'renamed' })
  })

  test('does not dispatch synchronization or restart when confirmation is cancelled', () => {
    apiMock.controlNodes.mockReturnValue(new Promise(() => undefined))
    vi.spyOn(window, 'confirm').mockReturnValue(false)
    render(<NodesPage locale="zh-CN" role="OWNER" selected="node-1" initialNodes={[node]} onSelect={vi.fn()} onChanged={vi.fn()} fail={vi.fn()} />)

    fireEvent.click(screen.getByRole('button', { name: '操作 node-1' }))
    fireEvent.click(screen.getByRole('button', { name: '同步用户' }))
    fireEvent.click(screen.getByRole('button', { name: '操作 node-1' }))
    fireEvent.click(screen.getByRole('button', { name: '重启 Xray' }))

    expect(apiMock.remoteReconcile).not.toHaveBeenCalled()
    expect(apiMock.remoteRestart).not.toHaveBeenCalled()
  })
})
