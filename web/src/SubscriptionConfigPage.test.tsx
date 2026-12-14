// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'
import { SubscriptionConfigPage } from './SubscriptionConfigPage'

const baseConfig = {
  revision: 1, title: 'NetDock Subscription', description: 'Refresh for current rules',
  default_policy: 'group-auto', clash_mixed_port: 7890, surge_log_level: 'info',
  clash: { mode: 'rule', log_level: 'info', ipv6: false, allow_lan: false, bind_address: '*', dns: { enabled: true, ipv6: false, enhanced_mode: 'fake-ip', nameservers: ['https://dns.alidns.com/dns-query'], fallback_nameservers: [], default_nameservers: ['223.5.5.5'], proxy_nameservers: [], fake_ip_range: '198.18.0.1/16', fake_ip_filter: ['*.lan'], respect_rules: false } },
  surge: { log_level: 'info', dns_servers: ['system'], skip_proxy: [], ipv6: false, proxy_test_url: 'https://proxy.example/', internet_test_url: '', test_timeout_seconds: 5 },
  client_cards: [
    { client: 'clash', enabled: true, position: 0 },
    { client: 'surge', enabled: true, position: 1 },
    { client: 'v2ray', enabled: true, position: 2 },
    { client: 'links', enabled: true, position: 3 },
  ],
  groups: [{ id: 'group-auto', name: 'AUTO', type: 'select', position: 0, test_url: '', interval_seconds: 0, members: [{ target: 'ALL_PROXIES', position: 0 }, { target: 'DIRECT', position: 1 }], clash: { lazy: false, timeout_ms: 0, max_failed_times: 0, default_selected: '', include_all_proxies: false, filter: '', exclude_filter: '', expected_status: '', disable_udp: false, hidden: false, strategy: '' }, surge: { timeout_seconds: 0, evaluate_before_use: false, no_alert: false, hidden: false, icon_url: '', category: '', underlying_proxy: '', persistent: false } }],
  rules: [], updated_at_ms: 0,
}

const { apiMock } = vi.hoisted(() => ({ apiMock: {
  subscriptionConfig: vi.fn(),
  updateSubscriptionConfig: vi.fn(),
  validateSubscriptionConfig: vi.fn(),
  previewSubscriptionConfig: vi.fn(),
  renderSubscriptionSource: vi.fn(),
  parseSubscriptionSource: vi.fn(),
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
    apiMock.renderSubscriptionSource.mockResolvedValue({ source: '# managed\ntitle: NetDock Subscription\ndescription: Refresh for current rules\nmixed-port: 7890\nproxies: NETDOCK_MANAGED\n' })
    apiMock.parseSubscriptionSource.mockResolvedValue({ valid: true, errors: [], config: { ...structuredClone(baseConfig), clash_mixed_port: 7891 } })
  })
  afterEach(cleanup)

  test('keeps typed separators until list edits finish', async () => {
    render(<SubscriptionConfigPage locale="zh-CN" role="OWNER" fail={vi.fn()} />)
    fireEvent.click(await screen.findByRole('button', { name: /^策略组 / }))
    const members = await screen.findByLabelText('策略组成员') as HTMLInputElement
    fireEvent.change(members, { target: { value: 'DIRECT，' } })
    expect(members.value).toBe('DIRECT，')
    fireEvent.change(members, { target: { value: 'DIRECT，ALL_PROXIES' } })
    fireEvent.blur(members)
    expect(members.value).toBe('DIRECT, ALL_PROXIES')
    expect(screen.queryByLabelText('Clash DNS 服务器')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'DNS' }))
    const dns = screen.getByLabelText('Clash DNS 服务器') as HTMLTextAreaElement
    fireEvent.change(dns, { target: { value: '1.1.1.1\n' } })
    expect(dns.value).toBe('1.1.1.1\n')
  })

  test('selects client cards, edits ordered clients and rules, and saves the current revision', async () => {
    render(<SubscriptionConfigPage locale="zh-CN" role="OWNER" fail={vi.fn()} />)
    await screen.findByRole('heading', { name: '订阅配置' })
    expect(screen.queryByDisplayValue('NetDock Subscription')).toBeNull()
    expect(screen.getByLabelText('Clash Mixed Port')).toBeTruthy()
    expect(screen.getByRole('button', { name: '选择 规则列表' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: '选择 Links' })).toBeNull()
    expect(screen.queryByRole('button', { name: '选择 sing-box' })).toBeNull()
    expect(screen.queryByRole('button', { name: '选择 NetDock JSON' })).toBeNull()
    expect(screen.getByLabelText('Clash 运行模式')).toBeTruthy()
    expect(screen.queryByLabelText('Clash DNS 服务器')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'DNS' }))
    expect(screen.getByLabelText('Clash DNS 服务器')).toBeTruthy()
    expect(screen.queryByRole('button', { name: '新增规则' })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: '选择 规则列表' }))
    expect(screen.queryByRole('button', { name: '新增规则' })).toBeNull()
    const rulesEditor = screen.getByLabelText('规则文本')
    fireEvent.change(rulesEditor, { target: { value: '# YouTube\nDOMAIN-SUFFIX,Example.COM,Proxy\nUSER-AGENT,*Telegram*,Proxy\nIP-CIDR,10.0.0.0/8,DIRECT,no-resolve\nFINAL,Proxy' } })
    expect((rulesEditor as HTMLTextAreaElement).value).toContain('# YouTube')

    fireEvent.click(screen.getByRole('button', { name: '选择 Clash / Mihomo' }))
    expect(screen.getByRole('button', { name: '选择 Clash / Mihomo' })).toBeTruthy()
    expect(screen.queryByText('已启用')).toBeNull()
    expect(screen.queryByRole('checkbox', { name: '启用 Clash / Mihomo' })).toBeNull()
    expect(screen.queryByRole('button', { name: '下移 Clash / Mihomo' })).toBeNull()
    expect(screen.getByRole('button', { name: '停用 Clash / Mihomo' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '选择 Surge' }))
    expect(screen.getByLabelText('Surge 日志级别')).toBeTruthy()
    expect(screen.getByLabelText('Surge DNS 服务器')).toBeTruthy()
    expect(screen.getByLabelText('Surge 测试超时')).toBeTruthy()
    expect(screen.queryByRole('button', { name: '新增规则' })).toBeNull()
    expect(screen.queryByLabelText('Clash Mixed Port')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: '选择 规则列表' }))
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => expect(apiMock.updateSubscriptionConfig).toHaveBeenCalledTimes(1))
    expect((screen.getByLabelText('规则文本') as HTMLTextAreaElement).value).toContain('# YouTube')
    const sent = apiMock.updateSubscriptionConfig.mock.calls[0][0]
    expect(sent.expected_revision).toBe(1)
    expect(sent).toMatchObject({
      title: 'NetDock Subscription', description: 'Refresh for current rules',
      default_policy: 'group-auto', clash_mixed_port: 7890, surge_log_level: 'info',
    })
    expect(sent.client_cards.map((item: { client: string }) => item.client)).toEqual(['clash', 'surge', 'v2ray', 'links'])
    expect(sent.rules).toEqual([
      expect.objectContaining({ type: 'domain_suffix', value: 'Example.COM', policy: 'group-auto', no_resolve: false }),
      expect.objectContaining({ type: 'user_agent', value: '*Telegram*', policy: 'group-auto', no_resolve: false }),
      expect.objectContaining({ type: 'ip_cidr', value: '10.0.0.0/8', policy: 'DIRECT', no_resolve: true }),
    ])
    expect(sent.clash).toMatchObject({ mode: 'rule' })
    expect(sent.surge).toMatchObject({ test_timeout_seconds: 5 })
  })

  test('shows readable V2Ray links instead of overflowing base64', async () => {
    apiMock.previewSubscriptionConfig.mockImplementation(async (_value, format) => ({
      text: format === 'v2ray' ? window.btoa('trojan://secret@example.com:443#Preview') : 'preview',
      warnings: 0,
      contentType: 'text/plain',
    }))
    render(<SubscriptionConfigPage locale="zh-CN" role="OWNER" fail={vi.fn()} />)
    fireEvent.click(await screen.findByRole('button', { name: '选择 v2ray' }))
    expect(await screen.findByText('trojan://secret@example.com:443#Preview')).toBeTruthy()
    expect(screen.getByText(/可直接导入 v2rayN、v2rayNG 和 V2rayU/)).toBeTruthy()
  })

  test('synchronizes Clash form and protected source without discarding invalid drafts', async () => {
    render(<SubscriptionConfigPage locale="zh-CN" role="OWNER" fail={vi.fn()} />)
    await screen.findByRole('heading', { name: '订阅配置' })
    expect(screen.getByLabelText('Clash Mixed Port')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '源码编辑' }))
    await waitFor(() => expect(apiMock.renderSubscriptionSource).toHaveBeenCalledWith(expect.objectContaining({ expected_revision: 1 }), 'clash'))
    const editor = await screen.findByLabelText('Clash 配置源码') as HTMLTextAreaElement
    expect(editor.value).toContain('title: NetDock Subscription')
    expect(editor.value).toContain('mixed-port: 7890')
    fireEvent.change(editor, { target: { value: editor.value.replace('7890', '7891') } })
    fireEvent.click(screen.getByRole('button', { name: '同步到表单' }))
    await waitFor(() => expect(apiMock.parseSubscriptionSource).toHaveBeenCalledWith(expect.anything(), expect.stringContaining('7891'), 'clash'))
    fireEvent.click(screen.getByRole('button', { name: '表单编辑' }))
    expect((screen.getByLabelText('Clash Mixed Port') as HTMLInputElement).value).toBe('7891')

    fireEvent.click(screen.getByRole('button', { name: '源码编辑' }))
    const invalid = await screen.findByLabelText('Clash 配置源码') as HTMLTextAreaElement
    fireEvent.change(invalid, { target: { value: 'proxies:\n  - password: leaked' } })
    apiMock.parseSubscriptionSource.mockResolvedValueOnce({ valid: false, errors: [{ line: 2, path: 'proxies', code: 'managed', message: 'managed by NetDock' }], config: structuredClone(baseConfig) })
    fireEvent.click(screen.getByRole('button', { name: '同步到表单' }))
    expect(await screen.findByText(/第 2 行.*managed by NetDock/)).toBeTruthy()
    expect((screen.getByLabelText('Clash 配置源码') as HTMLTextAreaElement).value).toContain('password: leaked')
  })

  test('shows source render failures next to the editor controls', async () => {
    apiMock.renderSubscriptionSource.mockRejectedValueOnce(new Error('规则数量超过配置上限'))
    render(<SubscriptionConfigPage locale="zh-CN" role="OWNER" fail={vi.fn()} />)
    await screen.findByRole('heading', { name: '订阅配置' })

    fireEvent.click(screen.getByRole('button', { name: '源码编辑' }))

    expect(await screen.findByText('规则数量超过配置上限')).toBeTruthy()
    expect(screen.queryByLabelText('Clash 配置源码')).toBeNull()
  })

  test('warns before leaving a client with unapplied source changes', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    render(<SubscriptionConfigPage locale="zh-CN" role="OWNER" fail={vi.fn()} />)
    await screen.findByRole('heading', { name: '订阅配置' })
    fireEvent.click(screen.getByRole('button', { name: '源码编辑' }))
    const editor = await screen.findByLabelText('Clash 配置源码') as HTMLTextAreaElement
    fireEvent.change(editor, { target: { value: `${editor.value}\n# draft` } })
    fireEvent.click(screen.getByRole('button', { name: '选择 Surge' }))
    expect(confirm).toHaveBeenCalled()
    expect(screen.getByLabelText('Clash 配置源码')).toBeTruthy()
    confirm.mockRestore()
  })

  test('invalidates cached source after form changes and ignores a stale parse response', async () => {
    render(<SubscriptionConfigPage locale="zh-CN" role="OWNER" fail={vi.fn()} />)
    await screen.findByRole('heading', { name: '订阅配置' })
    fireEvent.click(screen.getByRole('button', { name: '源码编辑' }))
    await screen.findByLabelText('Clash 配置源码')
    fireEvent.click(screen.getByRole('button', { name: '表单编辑' }))
    fireEvent.click(await screen.findByRole('button', { name: /^策略组 / }))
    fireEvent.change(screen.getByLabelText('策略组名称'), { target: { value: 'AUTO-UPDATED' } })
    fireEvent.click(screen.getByRole('button', { name: '源码编辑' }))
    await waitFor(() => expect(apiMock.renderSubscriptionSource).toHaveBeenCalledTimes(2))

    let resolveParse!: (value: unknown) => void
    apiMock.parseSubscriptionSource.mockReturnValueOnce(new Promise((resolve) => { resolveParse = resolve }))
    const editor = screen.getByLabelText('Clash 配置源码') as HTMLTextAreaElement
    fireEvent.change(editor, { target: { value: `${editor.value}\n# first` } })
    fireEvent.click(screen.getByRole('button', { name: '同步到表单' }))
    fireEvent.change(editor, { target: { value: `${editor.value}\n# newer` } })
    resolveParse({ valid: true, errors: [], config: { ...structuredClone(baseConfig), clash_mixed_port: 7000 } })
    await waitFor(() => expect((screen.getByLabelText('Clash 配置源码') as HTMLTextAreaElement).value).toContain('# newer'))
    expect((screen.getByRole('button', { name: '保存配置' }) as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByText('源码有尚未同步到表单的修改；同步后才能校验或保存。')).toBeTruthy()
  })

  test('adds, edits, and removes policy groups with stable IDs', async () => {
    render(<SubscriptionConfigPage locale="zh-CN" role="ADMIN" fail={vi.fn()} />)
    await screen.findByRole('heading', { name: '订阅配置' })
    fireEvent.click(screen.getByRole('button', { name: /^策略组 / }))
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
    expect(screen.queryByDisplayValue('NetDock Subscription')).toBeNull()
    fireEvent.click(await screen.findByRole('button', { name: /^策略组 / }))
    expect((screen.getByLabelText('策略组名称') as HTMLInputElement).disabled).toBe(true)
    expect(screen.queryByRole('button', { name: '源码编辑' })).toBeNull()
  })

  test('renders safely when an older API returns null collections', async () => {
    apiMock.subscriptionConfig.mockResolvedValueOnce({ ...structuredClone(baseConfig), rules: null })
    render(<SubscriptionConfigPage locale="zh-CN" role="ADMIN" fail={vi.fn()} />)
    expect(await screen.findByRole('heading', { name: '订阅配置' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '选择 规则列表' }))
    expect((screen.getByLabelText('规则文本') as HTMLTextAreaElement).value).toBe('FINAL,AUTO')
  })

  test('rejects malformed shared rule text before saving', async () => {
    render(<SubscriptionConfigPage locale="zh-CN" role="ADMIN" fail={vi.fn()} />)
    await screen.findByRole('heading', { name: '订阅配置' })
    fireEvent.click(screen.getByRole('button', { name: '选择 规则列表' }))
    fireEvent.change(screen.getByLabelText('规则文本'), { target: { value: 'DOMAIN-SUFFIX,t.me' } })
    expect(screen.getByText('第 1 行：规则必须包含类型、规则值和策略')).toBeTruthy()
    expect((screen.getByRole('button', { name: '保存配置' }) as HTMLButtonElement).disabled).toBe(true)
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
