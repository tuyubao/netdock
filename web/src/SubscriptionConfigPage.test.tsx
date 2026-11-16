// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'
import { SubscriptionConfigPage } from './SubscriptionConfigPage'

const baseConfig = {
  revision: 1, title: 'NetDock Subscription', description: 'Refresh for current rules',
  default_policy: 'group-auto', clash_mixed_port: 7890, surge_log_level: 'info',
  client_cards: [
    { client: 'clash', enabled: true, position: 0 },
    { client: 'surge', enabled: true, position: 1 },
    { client: 'links', enabled: true, position: 2 },
  ],
  groups: [{ id: 'group-auto', name: 'AUTO', type: 'select', position: 0, test_url: '', interval_seconds: 0, members: [{ target: 'ALL_PROXIES', position: 0 }, { target: 'DIRECT', position: 1 }] }],
  rules: [], updated_at_ms: 0,
}

const { apiMock } = vi.hoisted(() => ({ apiMock: {
  subscriptionConfig: vi.fn(),
  updateSubscriptionConfig: vi.fn(),
  validateSubscriptionConfig: vi.fn(),
  previewSubscriptionConfig: vi.fn(),
} }))

vi.mock('./api', () => ({
  APIError: class APIError extends Error { constructor(public status: number, public code: string, message: string) { super(message) } },
  api: apiMock,
}))

describe('SubscriptionConfigPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    apiMock.subscriptionConfig.mockResolvedValue(structuredClone(baseConfig))
    apiMock.updateSubscriptionConfig.mockImplementation(async (value) => ({ ...structuredClone(baseConfig), ...value, revision: 2 }))
    apiMock.validateSubscriptionConfig.mockResolvedValue({ valid: true, errors: [], config: structuredClone(baseConfig) })
    apiMock.previewSubscriptionConfig.mockResolvedValue({ text: 'mixed-port: 7890\nrules:\n  - MATCH,AUTO\n', warnings: 0, contentType: 'application/yaml' })
  })
  afterEach(cleanup)

  test('edits ordered clients and rules, previews formats, and saves the current revision', async () => {
    render(<SubscriptionConfigPage locale="zh-CN" role="OWNER" fail={vi.fn()} />)
    await screen.findByRole('heading', { name: '订阅配置' })
    expect(screen.getByDisplayValue('NetDock Subscription')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: '下移 Clash / Mihomo' }))
    fireEvent.click(screen.getByRole('button', { name: '新增规则' }))
    const dialog = screen.getByRole('dialog', { name: '新增规则' })
    expect(dialog.contains(document.activeElement)).toBe(true)
    expect((document.activeElement as HTMLInputElement).getAttribute('aria-label')).toBe('规则值')
    fireEvent.change(screen.getByLabelText('规则值'), { target: { value: ' Example.COM ' } })
    fireEvent.click(screen.getByRole('button', { name: '添加规则' }))
    expect(await screen.findByDisplayValue('Example.COM')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: '预览 Clash' }))
    expect(await screen.findByText(/mixed-port: 7890/)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '预览 Surge' }))
    await waitFor(() => expect(apiMock.previewSubscriptionConfig).toHaveBeenLastCalledWith(expect.anything(), 'surge'))

    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => expect(apiMock.updateSubscriptionConfig).toHaveBeenCalledTimes(1))
    const sent = apiMock.updateSubscriptionConfig.mock.calls[0][0]
    expect(sent.expected_revision).toBe(1)
    expect(sent.client_cards.map((item: { client: string }) => item.client)).toEqual(['surge', 'clash', 'links'])
    expect(sent.rules[0]).toMatchObject({ type: 'domain_suffix', value: 'Example.COM', policy: 'group-auto' })
  })

  test('adds, edits, and removes policy groups with stable IDs', async () => {
    render(<SubscriptionConfigPage locale="zh-CN" role="ADMIN" fail={vi.fn()} />)
    await screen.findByRole('heading', { name: '订阅配置' })
    fireEvent.click(screen.getByRole('button', { name: '新增策略组' }))
    const input = screen.getByDisplayValue('New Group')
    fireEvent.change(input, { target: { value: 'Streaming' } })
    expect(screen.getByDisplayValue('Streaming')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '删除策略组 Streaming' }))
    expect(screen.queryByDisplayValue('Streaming')).toBeNull()
  })

  test('keeps viewers read-only', async () => {
    render(<SubscriptionConfigPage locale="zh-CN" role="USER" fail={vi.fn()} />)
    await screen.findByRole('heading', { name: '订阅配置' })
    expect(screen.getByText('只读角色可以查看配置和顺序，但不能修改或预览凭据结构。')).toBeTruthy()
    expect(screen.queryByRole('button', { name: '保存配置' })).toBeNull()
    expect(screen.queryByRole('button', { name: '新增规则' })).toBeNull()
    expect((screen.getByDisplayValue('NetDock Subscription') as HTMLInputElement).disabled).toBe(true)
  })

  test('renders safely when an older API returns null collections', async () => {
    apiMock.subscriptionConfig.mockResolvedValueOnce({ ...structuredClone(baseConfig), rules: null })
    render(<SubscriptionConfigPage locale="zh-CN" role="ADMIN" fail={vi.fn()} />)
    expect(await screen.findByRole('heading', { name: '订阅配置' })).toBeTruthy()
    expect(screen.getByText('暂无自定义规则')).toBeTruthy()
  })

  test('shows a reload action after a stale revision conflict', async () => {
    const conflict = Object.assign(new Error('changed'), { status: 409, code: 'REVISION_CONFLICT' })
    apiMock.updateSubscriptionConfig.mockRejectedValueOnce(conflict)
    render(<SubscriptionConfigPage locale="zh-CN" role="ADMIN" fail={vi.fn()} />)
    await screen.findByRole('heading', { name: '订阅配置' })
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    expect(await screen.findByText('配置已被其他管理员更新，请重新加载。')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '重新加载' }))
    await waitFor(() => expect(apiMock.subscriptionConfig).toHaveBeenCalledTimes(2))
  })
})
