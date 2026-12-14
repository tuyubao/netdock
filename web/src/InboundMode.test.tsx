// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, test, vi } from 'vitest'
import { InboundForm, Inbounds } from './App'

const { apiMock } = vi.hoisted(() => ({ apiMock: {
  inbounds: vi.fn(),
  createInbound: vi.fn(async (_node: string, value: unknown) => ({ inbound: value, operation: { id: 'apply-1' } })),
  updateInbound: vi.fn(async () => ({ operation: { id: 'apply-1' } })),
  deleteInbound: vi.fn(async () => ({ operation: { id: 'apply-1' } })),
  configApply: vi.fn(async () => ({ id: 'apply-1', state: 'SUCCEEDED' })),
} }))

vi.mock('./api', async () => {
  const actual = await vi.importActual<typeof import('./api')>('./api')
  return { ...actual, api: { ...actual.api, ...apiMock } }
})

const node1 = { id: 'node-1', name: 'one', core_type: 'xray', desired_generation: 1, observed_generation: 1, status: 'ACTIVE' }
const node2 = { id: 'node-2', name: 'two', core_type: 'xray', desired_generation: 1, observed_generation: 1, status: 'ACTIVE' }
const inbound = (node: string, tag: string) => ({ id: 'shared', node_id: node, tag, protocol: 'TROJAN' as const, enabled: true, listen_address: '0.0.0.0', listen_port: 443, revision: 1, tls: {} })
const deferred = <T,>() => { let resolve!: (value: T) => void; const promise = new Promise<T>((done) => { resolve = done }); return { promise, resolve } }

describe('inbound multi-node view', () => {
  afterEach(() => { cleanup(); vi.clearAllMocks() })

  test('does not silently publish the listen port', async () => {
    render(<InboundForm locale="zh-CN" nodes={[{...node1,advertised_host:'example.org'}]} value={null} close={vi.fn()} saved={vi.fn()} fail={vi.fn()}/>)
    expect(screen.getByText(/订阅会跳过/)).toBeTruthy()
    fireEvent.click(screen.getByRole('button',{name:'使用监听端口'}))
    expect(screen.getByText('example.org:443')).toBeTruthy()
  })

  test('requires explicit reselection when the chosen node disappears', async () => {
    const props = { locale: 'zh-CN' as const, value: null, close: vi.fn(), saved: vi.fn(), fail: vi.fn() }
    const { rerender } = render(<InboundForm {...props} nodes={[node1, node2]} />)
    const select = screen.getByRole('combobox', { name: '节点' }) as HTMLSelectElement
    expect(select.value).toBe('')
    fireEvent.change(select, { target: { value: 'node-1' } })
    rerender(<InboundForm {...props} nodes={[node2]} />)
    expect(select.value).toBe('')
    fireEvent.change(select, { target: { value: 'node-2' } })
    fireEvent.change(screen.getByLabelText(/Tag/), { target: { value: 'new' } })
    fireEvent.change(screen.getByLabelText(/SNI/), { target: { value: 'proxy.example.com' } })
    fireEvent.change(screen.getByLabelText('证书引用（tls_dir 内文件名）'), { target: { value: 'cert.pem' } })
    fireEvent.change(screen.getByLabelText('私钥引用（tls_dir 内文件名）'), { target: { value: 'key.pem' } })
    fireEvent.click(screen.getByRole('button', { name: '保存并应用' }))
    await waitFor(() => expect(apiMock.createInbound).toHaveBeenCalledWith('node-2', expect.objectContaining({ node_id: 'node-2' })))
  })

  test('ignores an older inbound load after the node list changes', async () => {
    const oldOne = deferred<{ inbounds: ReturnType<typeof inbound>[] }>()
    const oldTwo = deferred<{ inbounds: ReturnType<typeof inbound>[] }>()
    const freshTwo = deferred<{ inbounds: ReturnType<typeof inbound>[] }>()
    apiMock.inbounds.mockImplementationOnce(() => oldOne.promise).mockImplementationOnce(() => oldTwo.promise).mockImplementationOnce(() => freshTwo.promise)
    const props = { locale: 'zh-CN' as const, role: 'OWNER' as const, fail: vi.fn() }
    const { rerender } = render(<Inbounds {...props} nodes={[node1, node2]} />)
    rerender(<Inbounds {...props} nodes={[node2]} />)
    freshTwo.resolve({ inbounds: [inbound('node-2', 'fresh-two')] })
    expect(await screen.findByText('fresh-two')).toBeTruthy()
    oldOne.resolve({ inbounds: [inbound('node-1', 'stale-one')] })
    oldTwo.resolve({ inbounds: [inbound('node-2', 'stale-two')] })
    await waitFor(() => expect(screen.queryByText('stale-one')).toBeNull())
    expect(screen.queryByText('stale-two')).toBeNull()
    expect(screen.getByText('fresh-two')).toBeTruthy()
  })

  test('does not reload inbound rows when only node status metadata refreshes', async () => {
    apiMock.inbounds.mockImplementation(async (node: string) => ({ inbounds: [inbound(node, `${node}-inbound`)] }))
    const props = { locale: 'zh-CN' as const, role: 'OWNER' as const, fail: vi.fn() }
    const { rerender } = render(<Inbounds {...props} nodes={[node1, node2]} />)
    await waitFor(() => expect(apiMock.inbounds).toHaveBeenCalledTimes(2))

    rerender(<Inbounds {...props} nodes={[
      { ...node1, agent_status: 'ONLINE' },
      { ...node2, agent_status: 'OFFLINE' },
    ]} />)

    expect(apiMock.inbounds).toHaveBeenCalledTimes(2)
  })
})
