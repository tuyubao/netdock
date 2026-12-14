// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, test, vi } from 'vitest'
import { UsersPage } from './PhasePages'

const deferred = <T,>() => { let resolve!: (value: T) => void; const promise = new Promise<T>((done) => { resolve = done }); return { promise, resolve } }
const { apiMock } = vi.hoisted(() => ({ apiMock: {
  createUser: vi.fn(), users: vi.fn(), inbounds: vi.fn(), policies: vi.fn(),
  updateUserAccount: vi.fn(), updatePolicy: vi.fn(), replaceUserInbounds: vi.fn(),
  subscriptions: vi.fn(), subscriptionURL: vi.fn(), revokeSubscription: vi.fn(),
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

  test('keeps the one-time password when an additional binding fails after quota setup', async () => {
    apiMock.users.mockResolvedValue({users:[],runtime_available:true})
    apiMock.policies.mockResolvedValue({policies:[]})
    apiMock.inbounds.mockResolvedValue({inbounds:['first','second'].map(id=>({id,tag:id,protocol:'VLESS',enabled:true}))})
    apiMock.createUser.mockResolvedValue({user_id:'new',temporary_password:'temporary-test-value'})
    apiMock.updatePolicy.mockResolvedValue({})
    apiMock.replaceUserInbounds.mockRejectedValueOnce(new Error('failed'))
    render(<UsersPage locale="zh-CN" node="node-1" role="OWNER" fail={vi.fn()}/>)
    await vi.waitFor(()=>expect((screen.getByRole('button',{name:/添加用户/}) as HTMLButtonElement).disabled).toBe(false))
    fireEvent.click(screen.getByRole('button',{name:/添加用户/}))
    for(const label of ['显示名称','登录用户名']) fireEvent.change(screen.getByLabelText(label),{target:{value:'alex'}})
    fireEvent.click(screen.getByRole('checkbox',{name:/second/}))
    fireEvent.change(screen.getByLabelText(/流量额度/),{target:{value:'2'}})
    fireEvent.click(screen.getByRole('checkbox',{name:/自动暂停/}))
    fireEvent.click(screen.getByRole('button',{name:'创建用户'}))
    expect(await screen.findByText(/核实其他入站/)).toBeTruthy()
    expect(screen.getByText('temporary-test-value')).toBeTruthy()
    expect(apiMock.updatePolicy).toHaveBeenCalledWith('new',{traffic_limit_bytes:2147483648,quota_action:'SUSPEND'})
    expect(apiMock.replaceUserInbounds).toHaveBeenCalledWith('new','node-1',['first','second'])
    expect(apiMock.createUser).toHaveBeenCalledTimes(1)
  })

  test('edits a user with declarative multiple inbound bindings and waits for sync', async () => {
    const current = {
      expires_at_ms: 1912345678123, id: 'owner-1', username: 'admin', display_name: 'admin', role: 'OWNER', login_enabled: true,
      status: 'ACTIVE', expiry_action: 'NONE', quota_action: 'NONE', credentials: [{
        id: 'cred-1', inbound_id: 'inbound-1', protocol: 'TROJAN', runtime_key: 'nd:1', desired_present: true, assigned: true,
        sync_state: 'IN_SYNC', credential_verified: 'UNKNOWN', generation: 1,
      }],
    }
    const removing = { ...current, credentials: [{
      ...current.credentials[0], desired_present: false, assigned: false, sync_state: 'PENDING', generation: 2,
    }, {
      id: 'cred-2', inbound_id: 'inbound-2', protocol: 'VLESS', runtime_key: 'nd:2', desired_present: true, assigned: true,
      sync_state: 'IN_SYNC', credential_verified: 'UNKNOWN', generation: 2,
    }] }
    const synced = { ...removing, credentials: removing.credentials.map((item) => ({ ...item, sync_state: 'IN_SYNC' })) }
    apiMock.users.mockResolvedValueOnce({ runtime_available: true, readiness_reason: '', users: [current] })
      .mockResolvedValueOnce({ runtime_available: true, readiness_reason: '', users: [removing] })
      .mockResolvedValue({ runtime_available: true, readiness_reason: '', users: [synced] })
    apiMock.inbounds.mockResolvedValue({ inbounds: [
      { id: 'inbound-1', tag: 'trojan-tls-8443', protocol: 'TROJAN' },
      { id: 'inbound-2', tag: 'vless-tls-443', protocol: 'VLESS' },
    ] })
    apiMock.policies.mockResolvedValue({ policies: [] })
    apiMock.updateUserAccount.mockResolvedValue({})
    apiMock.updatePolicy.mockResolvedValue({})
    apiMock.replaceUserInbounds.mockResolvedValue({ operations: [{ id: 'op-1' }, { id: 'op-2' }] })

    render(<UsersPage locale="zh-CN" node="node-1" role="OWNER" fail={vi.fn()} />)
    fireEvent.click(await screen.findByRole('button', { name: '操作 owner-1' }))
    fireEvent.click(screen.getByRole('button', { name: '编辑账号' }))
    const first = await screen.findByRole('checkbox', { name: /trojan-tls-8443/ })
    const second = screen.getByRole('checkbox', { name: /vless-tls-443/ })
    expect((first as HTMLInputElement).checked).toBe(true)
    expect((second as HTMLInputElement).checked).toBe(false)
    fireEvent.click(first)
    fireEvent.click(second)
    fireEvent.click(screen.getByRole('button', { name: '保存并应用' }))

    await vi.waitFor(() => expect(apiMock.replaceUserInbounds).toHaveBeenCalledWith('owner-1', 'node-1', ['inbound-2']))
    expect(apiMock.updatePolicy).toHaveBeenCalledWith("owner-1", expect.objectContaining({expires_at_ms:1912345678123}))
    await vi.waitFor(() => expect(screen.queryByRole('heading', { name: '编辑用户' })).toBeNull())
    expect(apiMock.users).toHaveBeenCalledTimes(4)
  })

  test('manages subscriptions with copy and delete actions only', async () => {
    apiMock.users.mockResolvedValue({ runtime_available: true, readiness_reason: '', users: [{
      id: 'user-1', username: 'alice', display_name: 'Alice', role: 'USER', status: 'ACTIVE', credentials: [],
    }] })
    apiMock.inbounds.mockResolvedValue({ inbounds: [] })
    apiMock.policies.mockResolvedValue({ policies: [] })
    apiMock.subscriptions.mockResolvedValue({ subscriptions: [{ id: 'token-1', user_id: 'user-1', label: 'phone', created_at_ms: 1 }] })
    apiMock.subscriptionURL.mockResolvedValue({ url: 'https://panel.example/api/v1/subscriptions/public/secret' })
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: vi.fn(async () => undefined) } })

    render(<UsersPage locale="zh-CN" node="node-1" role="OWNER" fail={vi.fn()} />)
    fireEvent.click(await screen.findByRole('button', { name: '操作 user-1' }))
    fireEvent.click(screen.getByRole('button', { name: '订阅' }))
    await screen.findByText('phone')
    fireEvent.click(screen.getByRole('button', { name: '操作 token-1' }))
    expect(screen.getByRole('button', { name: '复制' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '删除' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: '轮换' })).toBeNull()
    expect(screen.queryByRole('button', { name: '预览' })).toBeNull()
    expect(screen.queryByText('预览格式')).toBeNull()
  })
})
