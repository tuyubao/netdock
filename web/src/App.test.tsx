// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'
import { App } from './App'
import { COPY_SUCCESS_EVENT } from './clipboard'

const { apiMock } = vi.hoisted(() => ({ apiMock: {
  changePassword:vi.fn(async()=>undefined),
  me: vi.fn(async () => ({ id: 'admin-1', username: 'admin', role: 'OWNER' as const })),
  status: vi.fn(async () => ({
    node_id: 'node-1', desired_generation: 8, observed_generation: 8,
    readiness: { ready: false, reason: 'core unavailable' },
    database: { available: true, schema_version: 14 },
    core: { running: false },
    traffic: { collector_running: true, collector_healthy: true, open_gaps: 0 },
    host: { available: true, cpu_usage_percent: 12.5, memory_used_bytes: 1024, memory_total_bytes: 2048, storage_used_bytes: 4096, storage_total_bytes: 8192, swap_used_bytes: 0, swap_total_bytes: 0, uptime_seconds: 90000 },
    workers: [],
  })),
  controlNodes: vi.fn(async () => ({ control_mode: true, management_node_id: "node-1" as string | undefined, nodes: [{
    id: 'node-1', name: 'vultr-test-01', core_type: 'xray', advertised_host: 'test-proxy.netdock.cc',
    desired_generation: 8, observed_generation: 8, status: 'ACTIVE', agent_managed: true, agent_status: 'OFFLINE', agent_version: '0.1.0',
  }, {
    id: 'node-2', name: 'vultr-test-02', core_type: 'xray', advertised_host: 'test-2.netdock.cc',
    desired_generation: 2, observed_generation: 2, status: 'ACTIVE', agent_managed: true, agent_status: 'ONLINE',
  }] })),
  overview: vi.fn(async () => ({
    since_ms: 0, until_ms: 1,
    summary: { nodes_online: 1, nodes_total: 2, active_users: 0, inbounds: 2, traffic_bytes: 0 },
    management: { available: true, observed_at_ms: 1, cpu_usage_percent: 12.5, memory_used_bytes: 1024, memory_total_bytes: 2048, storage_used_bytes: 4096, storage_total_bytes: 8192, network_up_bps: 0, network_down_bps: 0, uptime_seconds: 90000 },
    nodes: [], users: [],
  })),
  inbounds: vi.fn(async (node: string) => ({ inbounds: [{
    id: `inbound-${node}`, node_id: node, tag: node === 'node-1' ? 'primary-inbound' : 'backup-inbound', protocol: 'TROJAN' as const,
    enabled: true, listen_address: '0.0.0.0', listen_port: node === 'node-1' ? 443 : 8443, revision: 1, tls: {},
  }] })),
  createInbound: vi.fn(async (_node: string, value: unknown) => ({ inbound: value, operation: { id: 'apply-1' } })),
  updateInbound: vi.fn(async (_node: string, _id: string, value: unknown) => ({ inbound: value, operation: { id: 'apply-1' } })),
  deleteInbound: vi.fn(async () => ({ operation: { id: 'apply-1' } })),
  configApply: vi.fn(async () => ({ id: 'apply-1', state: 'SUCCEEDED' })),
  users: vi.fn(async () => ({ runtime_available: true, readiness_reason: '', users: [] })),
  policies: vi.fn(async () => ({ policies: [] })),
  trafficSeries: vi.fn(async (_node: string, _since: number, _until: number) => ({ integrity: 'COMPLETE', gaps: [], points: [] })),
  trafficRanking: vi.fn(async (_node: string, _since: number, _until: number) => ({ integrity: 'COMPLETE', gaps: [], entries: [] })),
  trafficExportURL: vi.fn(() => '/api/v1/traffic/export'),
  revisions: vi.fn(async () => ({ revisions: [] })),
  monitorEvents: vi.fn(async () => ({events:[],total:120})),
  monitorSummary: vi.fn(async () => ({ open: 0, acknowledged: 0, resolved: 0, critical: 0, warning: 0, info: 0, unresolved: 0, last_seen_at_ms: 0 })),
  nodeStatus: vi.fn(async (id: string) => ({ node: { id, name: id, core_type: 'xray', desired_generation: 1, observed_generation: 1, status: 'ACTIVE', agent_status: 'ONLINE' }, traffic: { open_gaps: 0 }, runtime: { known: true, core_running: true } })),
  certificates: vi.fn(async () => ({ certificates: [] })),
  commands: vi.fn(async () => ({ commands: [] })),
  enrollmentTokens: vi.fn(async () => ({ enrollments: [] })),
  audits: vi.fn(async () => ({ logs: [{ id: 'audit-1', actor_type: 'ADMIN', actor_id: 'user-1', actor_name: 'alice', action: 'user.create', resource_type: 'user', outcome: 'SUCCESS', created_at_ms: 1 }], total: 1, limit: 100, offset: 0 })),
  remoteReconcile: vi.fn(async () => ({ command_id: 'cmd-1' })),
  logout: vi.fn(async () => undefined),
} }))

vi.mock('./api', () => ({
  APIError: class APIError extends Error { constructor(public status: number, public code: string, message: string) { super(message) } },
  api: apiMock,
  setUnauthorizedHandler: vi.fn(() => () => undefined),
}))

describe('application chrome', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    apiMock.controlNodes.mockResolvedValue({ control_mode: true, management_node_id: "node-1" as string | undefined, nodes: [{
      id: 'node-1', name: 'vultr-test-01', core_type: 'xray', advertised_host: 'test-proxy.netdock.cc',
      desired_generation: 8, observed_generation: 8, status: 'ACTIVE', agent_managed: true, agent_status: 'OFFLINE', agent_version: '0.1.0',
    }, {
      id: 'node-2', name: 'vultr-test-02', core_type: 'xray', advertised_host: 'test-2.netdock.cc',
      desired_generation: 2, observed_generation: 2, status: 'ACTIVE', agent_managed: true, agent_status: 'ONLINE',
    }] })
    apiMock.inbounds.mockImplementation(async (node: string) => ({ inbounds: [{
      id: `inbound-${node}`, node_id: node, tag: node === 'node-1' ? 'primary-inbound' : 'backup-inbound', protocol: 'TROJAN' as const,
      enabled: true, listen_address: '0.0.0.0', listen_port: node === 'node-1' ? 443 : 8443, revision: 1, tls: {},
    }] }))
  })
  afterEach(cleanup)

  test('uses compact headers and moves account details into the avatar menu', async () => {
    const { container } = render(<App />)
    await screen.findByRole('heading', { name: '概述' })

    expect(screen.queryByText('管理节点资源与服务规模概览。')).toBeNull()
    expect(screen.getAllByText('CPU').length).toBeGreaterThan(0)
    expect(screen.getAllByText('内存').length).toBeGreaterThan(0)
    expect(screen.getAllByText('磁盘').length).toBeGreaterThan(0)
    expect(screen.getAllByText('当前带宽').length).toBeGreaterThan(0)
    expect(screen.queryByText('流量趋势')).toBeNull()

    expect(container.querySelector('.node-picker')).toBeNull()
    expect(container.querySelector('.node-summary')).toBeNull()
    expect(container.querySelector('.eyebrow')).toBeNull()
    expect(screen.queryByText('所有者')).toBeNull()
    expect(screen.getByText('NetDock v0.1.0')).toBeTruthy()
    expect(container.querySelector('.sidebar-foot .status-dot')).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: '账户菜单' }))
    expect(screen.getByText('所有者')).toBeTruthy()
    expect(screen.getByText('admin')).toBeTruthy()
    expect(screen.getByRole('button', { name: '切换语言' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '退出登录' })).toBeTruthy()
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(screen.queryByRole('button', { name: '退出登录' })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: '账户菜单' }))
    fireEvent.mouseDown(document.body)
    expect(screen.queryByRole('button', { name: '退出登录' })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: '站内通知' }))
    await waitFor(() => expect(screen.getByText('服务健康异常')).toBeTruthy())
  })

  test('shows feedback after any successful copy operation', async () => {
    render(<App />)
    await screen.findByRole('heading', { name: '概述' })
    act(() => window.dispatchEvent(new CustomEvent(COPY_SUCCESS_EVENT)))
    const firstNotice = screen.getByRole('status')
    expect(firstNotice.textContent).toContain('已复制到剪贴板')
    act(() => window.dispatchEvent(new CustomEvent(COPY_SUCCESS_EVENT)))
    const secondNotice = screen.getByRole('status')
    expect(secondNotice.textContent).toContain('已复制到剪贴板')
    expect(secondNotice).not.toBe(firstNotice)
  })

  test('opens scoped history from health, paginates and resets when filtering', async () => {
    render(<App />)
    await screen.findByRole('heading', {name:'概述'})
    fireEvent.click(screen.getByRole('button',{name:/服务健康/}))
    fireEvent.click(await screen.findByRole('button',{name:'节点事件'}))
    await waitFor(()=>expect(apiMock.monitorEvents).toHaveBeenCalledWith(expect.objectContaining({node:'node-1',offset:0})))
    fireEvent.click(await screen.findByRole('button',{name:'下一页'}))
    await waitFor(()=>expect(apiMock.monitorEvents).toHaveBeenLastCalledWith(expect.objectContaining({offset:50})))
    fireEvent.click(screen.getByRole('button',{name:'待处理'}))
    await waitFor(()=>expect(apiMock.monitorEvents).toHaveBeenLastCalledWith(expect.objectContaining({offset:0,state:'OPEN'})))
  })

  test('shows audit actor usernames instead of internal ids', async () => {
    render(<App />)
    await screen.findByRole('heading', { name: '概述' })
    fireEvent.click(screen.getByRole('button', { name: '审计日志' }))
    expect(await screen.findByText('alice')).toBeTruthy()
    expect(screen.queryByText('user-1')).toBeNull()
    fireEvent.click(screen.getByText('alice'))
    fireEvent.change(screen.getByLabelText('操作结果'),{target:{value:'FAILURE'}})
    await waitFor(()=>expect(apiMock.audits).toHaveBeenLastCalledWith(expect.objectContaining({actor:'user-1',outcome:'FAILURE',offset:0})))
  })

  test('keeps node selection keyboard accessible after removing the global picker', async () => {
    render(<App />)
    await screen.findByRole('heading', { name: '概述' })
    fireEvent.click(screen.getByRole('button', { name: '节点' }))
    expect((await screen.findByText('在线', {selector: '.good'})).classList.contains('good')).toBe(true)
    const second = await screen.findByRole('button', { name: '选择节点 vultr-test-02' })
    expect(screen.queryByText('node-1')).toBeNull()
    expect(screen.queryByText('0.1.0')).toBeNull()
    expect(second.getAttribute('aria-pressed')).toBe('false')
    fireEvent.click(second)
    expect(second.getAttribute('aria-pressed')).toBe('true')
    fireEvent.click(screen.getByRole('button', { name: '用户' }))
    await waitFor(() => expect(apiMock.users).toHaveBeenCalledWith('node-2'))
  })

  test('shows accepted node commands as a five-second non-dismissible toast', async () => {
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const timeout = vi.spyOn(window, 'setTimeout')
    render(<App />)
    await screen.findByRole('heading', { name: '概述' })
    fireEvent.click(screen.getByRole('button', { name: '节点' }))
    fireEvent.click(await screen.findByRole('button', { name: '操作 node-1' }))
    fireEvent.click(screen.getByRole('button', { name: '同步用户' }))

    const toast = await screen.findByRole('status')
    expect(toast.textContent).toContain('已向 vultr-test-01 提交用户同步请求')
    expect(toast.textContent).not.toContain('cmd-1')
    expect(screen.queryByRole('button', { name: '关闭通知' })).toBeNull()

    const dismiss = timeout.mock.calls.find((call) => call[1] === 5000)?.[0]
    expect(dismiss).toBeTypeOf('function')
    act(() => { (dismiss as () => void)() })
    expect(screen.queryByRole('status')).toBeNull()
  })

  test('uses the configured host ID and switches only on explicit selection', async () => {
    const initial = await apiMock.controlNodes()
    apiMock.controlNodes.mockResolvedValueOnce({ ...initial, nodes: [...initial.nodes].reverse() })
    render(<App />)
    await screen.findByRole('heading', { name: '概述' })
    expect(screen.queryByRole('combobox', { name: '节点范围' })).toBeNull()
    expect(screen.getByRole('button', { name: '节点' })).toBeTruthy()
    expect((screen.getByRole('combobox', { name: '时间范围' }) as HTMLSelectElement).value).toBe('24')
    await waitFor(() => expect(apiMock.overview).toHaveBeenCalledTimes(1))
    fireEvent.click(screen.getByRole('button', { name: '用户' }))
    await waitFor(() => expect(apiMock.users).toHaveBeenCalledWith('node-1'))
    fireEvent.change(screen.getByRole('combobox', { name: '操作节点' }), { target: { value: 'node-2' } })
    await waitFor(() => expect(apiMock.users).toHaveBeenCalledWith('node-2'))

    fireEvent.click(screen.getByRole('button', { name: /服务健康/ }))
    await screen.findByRole('heading', { name: '服务健康' })
    expect(screen.queryByText('SQLite')).toBeNull()
    await screen.findByText(/当前状态未知/)
    expect(screen.queryByText('服务运行正常')).toBeNull()
    expect(screen.queryByText('节点公网设置')).toBeNull()
  })

  test('does not silently retarget a page when its node disappears', async () => {
    const initial = await apiMock.controlNodes()
    render(<App />)
    await screen.findByRole('heading', { name: '概述' })
    fireEvent.click(screen.getByRole('button', { name: '用户' }))
    await waitFor(() => expect(apiMock.users).toHaveBeenCalledWith('node-1'))
    apiMock.controlNodes.mockResolvedValueOnce({ ...initial, nodes: initial.nodes.slice(1) })
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    expect(await screen.findByText('原节点不可用，请重新选择。')).toBeTruthy()
    expect(apiMock.users).not.toHaveBeenCalledWith('node-2')
  })

  test('limits inbound requests and stops scheduling when leaving the page', async () => {
    const { nodes } = await apiMock.controlNodes()
    apiMock.controlNodes.mockResolvedValueOnce({
      control_mode: true, management_node_id: undefined,
      nodes: Array.from({ length: 12 }, (_, i) => ({ ...nodes[0], id: String(i) })),
    })
    let finish!: () => void
    const pending = new Promise<void>((resolve) => { finish = resolve })
    apiMock.inbounds.mockImplementation(async () => { await pending; return { inbounds: [] } })
    render(<App />)
    await screen.findByRole('heading', { name: '概述' })
    fireEvent.click(screen.getByRole('button', { name: '入站' }))
    await waitFor(() => expect(apiMock.inbounds).toHaveBeenCalledTimes(4))
    fireEvent.click(screen.getByRole('button', { name: '概述' }))
    await act(async () => { finish() })
    expect(apiMock.inbounds).toHaveBeenCalledTimes(4)
  })

  test('shows all nodes in one inbound table and routes create and delete to the row node', async () => {
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    render(<App />)
    await screen.findByRole('heading', { name: '概述' })
    fireEvent.click(screen.getByRole('button', { name: '入站' }))

    expect(await screen.findByText('primary-inbound')).toBeTruthy()
    expect(await screen.findByText('backup-inbound')).toBeTruthy()
    expect(screen.getByText('vultr-test-01',{selector:'strong'})).toBeTruthy()
    expect(screen.getByText('vultr-test-02',{selector:'strong'})).toBeTruthy()
    await waitFor(() => expect(apiMock.inbounds.mock.calls.map((call) => call[0])).toEqual(expect.arrayContaining(['node-1', 'node-2'])))

    fireEvent.click(screen.getByRole('button', { name: /添加/ }))
    const nodeSelect = screen.getByRole('combobox', { name: '节点' }) as HTMLSelectElement
    expect([...nodeSelect.options].map((option) => option.text)).toEqual(['请选择节点', 'vultr-test-01', 'vultr-test-02'])
    fireEvent.change(nodeSelect, { target: { value: 'node-2' } })
    fireEvent.change(screen.getByLabelText(/Tag/), { target: { value: 'new-inbound' } })
    fireEvent.change(screen.getByRole('textbox', {name: /SNI/}), { target: { value: 'proxy.example.com' } })
    fireEvent.change(screen.getByLabelText('证书引用（tls_dir 内文件名）'), { target: { value: 'cert.pem' } })
    fireEvent.change(screen.getByLabelText('私钥引用（tls_dir 内文件名）'), { target: { value: 'key.pem' } })
    fireEvent.click(screen.getByRole('button', { name: '保存并应用' }))
    await waitFor(() => expect(apiMock.createInbound).toHaveBeenCalledWith('node-2', expect.objectContaining({ node_id: 'node-2', tag: 'new-inbound' })))

    fireEvent.click(screen.getByRole('button', { name: '操作 node-2:inbound-node-2' }))
    fireEvent.click(screen.getByRole('button', { name: '删除' }))
    await waitFor(() => expect(apiMock.deleteInbound).toHaveBeenCalledWith('node-2', 'inbound-node-2', 1))
  })

  test('keeps successful inbound rows when another node is unavailable', async () => {
    apiMock.inbounds.mockImplementation(async (node: string) => {
      if (node === 'node-2') throw new Error('offline')
      return { inbounds: [{ id: 'inbound-node-1', node_id: 'node-1', tag: 'primary-inbound', protocol: 'TROJAN' as const, enabled: true, listen_address: '0.0.0.0', listen_port: 443, revision: 1, tls: {} }] }
    })
    render(<App />)
    await screen.findByRole('heading', { name: '概述' })
    fireEvent.click(screen.getByRole('button', { name: '入站' }))
    expect(await screen.findByText('primary-inbound')).toBeTruthy()
    expect(await screen.findByText('1 个节点入站数据不可用')).toBeTruthy()
  })

  test('keeps management overview available without a traffic analysis page', async () => {
    apiMock.controlNodes.mockResolvedValue({ control_mode: true, management_node_id: undefined, nodes: [] })
    render(<App />)
    await screen.findByRole('heading', { name: '概述' })
    expect(screen.queryByText('管理节点资源')).toBeNull()
    expect(screen.queryByRole('button', { name: '流量分析' })).toBeNull()
    expect(screen.queryByRole('heading', { name: '流量分析' })).toBeNull()
  })

  test('does not show the no-node gate before the initial node request finishes', async () => {
    let resolveNodes!: (value: Awaited<ReturnType<typeof apiMock.controlNodes>>) => void
    apiMock.controlNodes.mockReturnValueOnce(new Promise((resolve) => { resolveNodes = resolve }))
    render(<App />)
    await screen.findByRole('button', { name: '账户菜单' })
    expect(screen.queryByRole('heading', { name: '暂无节点' })).toBeNull()
    expect(await screen.findByRole('heading', { name: '概述' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '用户' }))
    expect(screen.getByText('加载中…')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '概述' }))
    resolveNodes({ control_mode: true, management_node_id: undefined, nodes: [] })
    expect(await screen.findByRole('heading', { name: '概述' })).toBeTruthy()
  })
})

test('language switch keeps the current session mounted', async () => {
  const view = render(<App />)
  await screen.findByRole('heading', { name: '概述' })
  const count = apiMock.me.mock.calls.length
  fireEvent.click(screen.getByRole('button', { name: '账户菜单' }))
  fireEvent.click(screen.getByRole('button', { name: '切换语言' }))
  expect(await screen.findByRole('heading', { name: 'Overview' })).toBeTruthy()
  expect(apiMock.me).toHaveBeenCalledTimes(count)
  view.unmount()
})

test('pauses polling while hidden and refreshes on return', async () => {
  const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
  const view = render(<App />)
  try {
    const calls = apiMock.controlNodes.mock.calls.length
    await screen.findByRole('heading', { name: '概述' })
    expect(apiMock.controlNodes).toHaveBeenCalledTimes(calls)
    hidden.mockReturnValue(false)
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    expect(apiMock.controlNodes).toHaveBeenCalledTimes(calls + 1)
  } finally {
    hidden.mockRestore()
    view.unmount()
  }
})

test('changes the signed-in account password only after confirmation',async()=>{
  render(<App/>)
  fireEvent.click(await screen.findByRole('button',{name:'账户菜单'}))
  fireEvent.click(screen.getByText('修改密码'))
  fireEvent.change(screen.getByLabelText('当前密码'),{target:{value:'current-example'}})
  fireEvent.change(screen.getByLabelText('新密码'),{target:{value:'updated-example'}})
  fireEvent.change(screen.getByLabelText('确认新密码'),{target:{value:'unequal-example'}})
  fireEvent.click(screen.getByText('保存'))
  expect(apiMock.changePassword).not.toHaveBeenCalled()
  fireEvent.change(screen.getByLabelText('确认新密码'),{target:{value:'updated-example'}})
  fireEvent.click(screen.getByText('保存'))
  expect(await screen.findByText('密码已修改')).toBeTruthy()
  expect(apiMock.changePassword).toHaveBeenCalledWith('current-example','updated-example')
  cleanup()
})
