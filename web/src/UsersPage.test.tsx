// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, test, vi } from 'vitest'
import { UsersPage } from './PhasePages'

const deferred = <T,>() => { let resolve!: (value: T) => void; const promise = new Promise<T>((done) => { resolve = done }); return { promise, resolve } }
const { apiMock } = vi.hoisted(() => ({ apiMock: {
  users: vi.fn(), inbounds: vi.fn(), policies: vi.fn(),
} }))

vi.mock('./api', async () => {
  const actual = await vi.importActual<typeof import('./api')>('./api')
  return { ...actual, api: { ...actual.api, ...apiMock } }
})

describe('UsersPage progressive loading', () => {
  afterEach(() => { cleanup(); vi.clearAllMocks() })

  test('shows users before inbound and policy metadata finish', async () => {
    const inboundResult = deferred<{ inbounds: never[] }>()
    const policyResult = deferred<{ policies: never[] }>()
    apiMock.users.mockResolvedValue({ runtime_available: true, readiness_reason: '', users: [{
      id: 'user-1', display_name: 'Fast user', status: 'ACTIVE', credentials: [],
    }] })
    apiMock.inbounds.mockReturnValue(inboundResult.promise)
    apiMock.policies.mockReturnValue(policyResult.promise)

    render(<UsersPage locale="zh-CN" node="node-1" role="OWNER" fail={vi.fn()} />)

    expect(await screen.findByText('Fast user')).toBeTruthy()
    inboundResult.resolve({ inbounds: [] })
    policyResult.resolve({ policies: [] })
  })

  test('renders account-only users when the API has no credentials', async () => {
    apiMock.users.mockResolvedValue({ runtime_available: true, readiness_reason: '', users: [{
      id: 'owner-1', username: 'admin', display_name: 'admin', role: 'OWNER', status: 'ACTIVE', credentials: null as unknown as [],
    }] })
    apiMock.inbounds.mockResolvedValue({ inbounds: [] })
    apiMock.policies.mockResolvedValue({ policies: [] })

    render(<UsersPage locale="zh-CN" node="node-1" role="OWNER" fail={vi.fn()} />)

    expect((await screen.findAllByText('admin')).length).toBeGreaterThan(0)
  })

  test('does not ask operators to choose a proxy credential when adding a user', async () => {
    apiMock.users.mockResolvedValue({ runtime_available: true, readiness_reason: '', users: [] })
    apiMock.inbounds.mockResolvedValue({ inbounds: [{ id: 'inbound-1', tag: 'trojan-tls-8443', protocol: 'TROJAN' }] })
    apiMock.policies.mockResolvedValue({ policies: [] })

    render(<UsersPage locale="zh-CN" node="node-1" role="OWNER" fail={vi.fn()} />)

    fireEvent.click(await screen.findByRole('button', { name: /添加用户/ }))
    expect(await screen.findByRole('heading', { name: '添加用户' })).toBeTruthy()
    expect(screen.queryByLabelText('凭据')).toBeNull()
  })
})
