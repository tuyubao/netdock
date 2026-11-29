// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, test, vi } from 'vitest'
import { AnnouncementAdminPage, ClientDownloadAdminPage, PortalPage } from './PortalPages'

const { apiMock } = vi.hoisted(() => ({ apiMock: {
  portal: vi.fn(), portalSubscriptions: vi.fn(), createPortalSubscription: vi.fn(), rotatePortalSubscription: vi.fn(),
  announcements: vi.fn(), createAnnouncement: vi.fn(), deleteAnnouncement: vi.fn(),
  updateAnnouncement: vi.fn(), clientDownloads: vi.fn(), createClientDownload: vi.fn(), updateClientDownload: vi.fn(), deleteClientDownload: vi.fn(),
} }))

vi.mock('./api', async () => {
  const actual = await vi.importActual<typeof import('./api')>('./api')
  return { ...actual, api: { ...actual.api, ...apiMock } }
})

describe('PortalPage', () => {
  afterEach(() => { cleanup(); vi.clearAllMocks() })

  test('client download cards expose a dedicated download button', async () => {
    apiMock.portal.mockResolvedValue({
      user: { id: 'user-1', username: 'alice', display_name: 'Alice', role: 'USER', status: 'ACTIVE', must_change_password: false },
      traffic: { uplink_bytes: 0, downlink_bytes: 0, used_bytes: 0 },
      announcements: [],
      clients: [{ id: 'client-1', name: 'Surge', platform: 'macOS', url: 'https://dl.nssurge.com/mac/v6/Surge-latest.zip', subscription_format: 'surge' }],
    })
    apiMock.portalSubscriptions.mockResolvedValue({ current: null })

    render(<PortalPage locale="zh-CN" fail={vi.fn()} />)

    expect(await screen.findByText('Surge')).toBeTruthy()
    const link = screen.getByRole('link', { name: '下载 Surge' })
    expect(link.getAttribute('href')).toBe('https://dl.nssurge.com/mac/v6/Surge-latest.zip')
    expect(link.getAttribute('target')).toBeNull()
    expect(link.classList.contains('table-button')).toBe(true)
    expect(link.querySelector('.lucide-download')).toBeTruthy()
    expect(link.textContent).toBe('')
  })

  test('shows each announcement with its publication date', async () => {
    apiMock.portal.mockResolvedValue({
      user: { id: 'user-1', username: 'alice', display_name: 'Alice', role: 'USER', status: 'ACTIVE', must_change_password: false },
      traffic: { uplink_bytes: 0, downlink_bytes: 0, used_bytes: 0 },
      announcements: [
        { id: 'notice-1', title: '测试版本发布', body: '测试环境', created_at_ms: Date.UTC(2026, 10, 18) },
        { id: 'notice-2', title: 'NetDock上线了', body: '欢迎大家使用', created_at_ms: Date.UTC(2026, 10, 17) },
      ],
      clients: [],
    })
    apiMock.portalSubscriptions.mockResolvedValue({ current: null })

    render(<PortalPage locale="zh-CN" fail={vi.fn()} />)

    expect(await screen.findByText('2026/11/18')).toBeTruthy()
    expect(screen.getByText('2026/11/17')).toBeTruthy()
    expect(screen.getByText('测试版本发布').closest('.announcement-heading')).toBeTruthy()
  })

  test('shows immediate progress and prevents duplicate subscription creation', async () => {
    apiMock.portal.mockResolvedValue({
      user: { id: 'user-1', username: 'alice', display_name: 'Alice', role: 'USER', status: 'ACTIVE', must_change_password: false },
      traffic: { uplink_bytes: 0, downlink_bytes: 0, used_bytes: 0 }, announcements: [], clients: [],
    })
    apiMock.portalSubscriptions.mockResolvedValue({ current: null })
    apiMock.createPortalSubscription.mockReturnValue(new Promise(() => undefined))

    render(<PortalPage locale="zh-CN" fail={vi.fn()} />)
    const button = await screen.findByRole('button', { name: '生成订阅' })
    button.click()

    expect((await screen.findByRole('button', { name: '生成中…' }) as HTMLButtonElement).disabled).toBe(true)
    expect(apiMock.createPortalSubscription).toHaveBeenCalledTimes(1)
  })

  test('shows the current masked subscription with creation time and copy actions', async () => {
    const writeText = vi.fn(async () => undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    apiMock.portal.mockResolvedValue({
      user: { id: 'user-1', username: 'alice', display_name: 'Alice', role: 'USER', status: 'ACTIVE', must_change_password: false },
      traffic: { uplink_bytes: 0, downlink_bytes: 0, used_bytes: 0 }, announcements: [], clients: [],
    })
    apiMock.portalSubscriptions.mockResolvedValue({ current: {
      id: 'token-1', label: 'default', created_at_ms: Date.UTC(2026, 10, 17),
      urls: { clash: '/api/token?format=clash', surge: '/api/token?format=surge', v2ray: '/api/token?format=v2ray' },
    } })

    render(<PortalPage locale="zh-CN" fail={vi.fn()} />)

    expect((await screen.findByRole('table')).classList.contains('data-table')).toBe(true)
    expect(screen.getByRole('table').closest('.data-table-shell')).toBeTruthy()
    expect(await screen.findAllByText('2026/11/17')).toHaveLength(3)
    expect(screen.queryByText(/panel\.example/)).toBeNull()
    const copies = screen.getAllByRole('button', { name: '复制' })
    fireEvent.click(copies[0])
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('http://localhost:3000/api/token?format=clash'))
  })

  test('replaces revoked copy targets immediately after regeneration', async () => {
    const writeText = vi.fn(async () => undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    apiMock.portal.mockResolvedValue({
      user: { id: 'user-1', username: 'alice', display_name: 'Alice', role: 'USER', status: 'ACTIVE', must_change_password: false },
      traffic: { uplink_bytes: 0, downlink_bytes: 0, used_bytes: 0 }, announcements: [], clients: [],
    })
    apiMock.portalSubscriptions.mockResolvedValue({ current: {
      id: 'old-id', label: 'default', created_at_ms: Date.UTC(2026, 10, 16),
      urls: { clash: '/api/old?format=clash', surge: '/api/old?format=surge', v2ray: '/api/old?format=v2ray' },
    } })
    apiMock.rotatePortalSubscription.mockResolvedValue({
      token: 'new secret', url: '/s/new', url_complete: false,
      subscription: { id: 'new-id', user_id: 'user-1', label: 'default', created_at_ms: Date.UTC(2026, 10, 17) },
    })

    render(<PortalPage locale="zh-CN" fail={vi.fn()} />)
    fireEvent.click(await screen.findByRole('button', { name: '重新生成' }))
    await waitFor(() => expect(apiMock.rotatePortalSubscription).toHaveBeenCalledWith('old-id'))
    const copies = screen.getAllByRole('button', { name: '复制' })
    fireEvent.click(copies[0])
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('http://localhost:3000/api/v1/subscriptions/public/new%20secret?format=clash'))
  })
})

describe('portal content administration', () => {
  afterEach(() => { cleanup(); vi.clearAllMocks() })

  test('adds a client download from a modal and closes it after success', async () => {
    apiMock.clientDownloads.mockResolvedValue({ clients: [] })
    apiMock.createClientDownload.mockResolvedValue({})
    render(<ClientDownloadAdminPage locale="zh-CN" fail={vi.fn()} />)

    expect(screen.queryByPlaceholderText('名称')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: '添加' }))
    fireEvent.change(screen.getByPlaceholderText('名称'), { target: { value: 'Surge' } })
    fireEvent.change(screen.getByPlaceholderText('平台'), { target: { value: 'macOS' } })
    fireEvent.change(screen.getByPlaceholderText('https://'), { target: { value: 'https://example.com/surge.zip' } })
    fireEvent.click(screen.getByRole('button', { name: '确认添加' }))

    await waitFor(() => expect(apiMock.createClientDownload).toHaveBeenCalledWith({ name: 'Surge', platform: 'macOS', url: 'https://example.com/surge.zip', subscription_format: 'clash', enabled: true, sort_order: 0 }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  test('keeps the client modal and draft after creation fails', async () => {
    apiMock.clientDownloads.mockResolvedValue({ clients: [] })
    apiMock.createClientDownload.mockRejectedValue(new Error('create failed'))
    render(<ClientDownloadAdminPage locale="zh-CN" fail={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: '添加' }))
    fireEvent.change(screen.getByPlaceholderText('名称'), { target: { value: 'Surge' } })
    fireEvent.change(screen.getByPlaceholderText('平台'), { target: { value: 'macOS' } })
    fireEvent.change(screen.getByPlaceholderText('https://'), { target: { value: 'https://example.com/surge.zip' } })
    fireEvent.click(screen.getByRole('button', { name: '确认添加' }))
    await waitFor(() => expect(apiMock.createClientDownload).toHaveBeenCalledTimes(1))
    expect(screen.getByRole('dialog')).toBeTruthy()
    expect((screen.getByPlaceholderText('名称') as HTMLInputElement).value).toBe('Surge')
  })

  test('closes after create succeeds even when the following refresh fails', async () => {
    apiMock.clientDownloads.mockResolvedValueOnce({ clients: [] }).mockRejectedValueOnce(new Error('refresh failed'))
    apiMock.createClientDownload.mockResolvedValue({})
    render(<ClientDownloadAdminPage locale="zh-CN" fail={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: '添加' }))
    fireEvent.change(screen.getByPlaceholderText('名称'), { target: { value: 'Surge' } })
    fireEvent.change(screen.getByPlaceholderText('平台'), { target: { value: 'macOS' } })
    fireEvent.change(screen.getByPlaceholderText('https://'), { target: { value: 'https://example.com/surge.zip' } })
    fireEvent.click(screen.getByRole('button', { name: '确认添加' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(apiMock.createClientDownload).toHaveBeenCalledTimes(1)
  })

  test('publishes an announcement from a modal and closes it after success', async () => {
    apiMock.announcements.mockResolvedValue({ announcements: [] })
    apiMock.createAnnouncement.mockResolvedValue({})
    render(<AnnouncementAdminPage locale="zh-CN" fail={vi.fn()} />)

    expect(screen.queryByPlaceholderText('标题')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: '发布' }))
    fireEvent.change(screen.getByPlaceholderText('标题'), { target: { value: '维护通知' } })
    fireEvent.change(screen.getByPlaceholderText('内容'), { target: { value: '今晚升级' } })
    fireEvent.click(screen.getByRole('button', { name: '确认发布' }))

    await waitFor(() => expect(apiMock.createAnnouncement).toHaveBeenCalledWith({ title: '维护通知', body: '今晚升级', enabled: true }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  test('renders announcements in the shared data table', async () => {
    apiMock.announcements.mockResolvedValue({ announcements: [{ id: 'notice-1', title: '维护通知', body: '今晚升级', enabled: true, created_at_ms: Date.UTC(2026, 10, 18), updated_at_ms: Date.UTC(2026, 10, 18) }] })
    render(<AnnouncementAdminPage locale="zh-CN" fail={vi.fn()} />)
    expect(await screen.findByRole('table')).toBeTruthy()
    expect(screen.getByText('标题')).toBeTruthy()
    expect(screen.getByText('内容')).toBeTruthy()
    expect(screen.getByText('发布时间')).toBeTruthy()
    expect(screen.getByRole('button', { name: '操作 notice-1' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '操作 notice-1' }))
    fireEvent.click(screen.getByRole('button', { name: '编辑' }))
    expect((screen.getByPlaceholderText('标题') as HTMLInputElement).value).toBe('维护通知')
    expect((screen.getByPlaceholderText('内容') as HTMLTextAreaElement).value).toBe('今晚升级')
    fireEvent.click(screen.getByRole('button', { name: '保存修改' }))
    await waitFor(() => expect(apiMock.updateAnnouncement).toHaveBeenCalledWith('notice-1', { title: '维护通知', body: '今晚升级', enabled: true }))
  })

  test('renders client downloads in the shared data table', async () => {
    apiMock.clientDownloads.mockResolvedValue({ clients: [{ id: 'client-1', name: 'Surge', platform: 'macOS', url: 'https://example.com/surge.zip', subscription_format: 'surge', enabled: true, sort_order: 0, created_at_ms: 1, updated_at_ms: 1 }] })
    render(<ClientDownloadAdminPage locale="zh-CN" fail={vi.fn()} />)
    expect(await screen.findByRole('table')).toBeTruthy()
    expect(screen.getByText('名称')).toBeTruthy()
    expect(screen.getByText('平台')).toBeTruthy()
    expect(screen.getByText('下载地址')).toBeTruthy()
    expect(screen.getByText('订阅格式')).toBeTruthy()
    expect(screen.getByRole('button', { name: '操作 client-1' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '操作 client-1' }))
    fireEvent.click(screen.getByRole('button', { name: '编辑' }))
    expect((screen.getByPlaceholderText('名称') as HTMLInputElement).value).toBe('Surge')
    expect((screen.getByPlaceholderText('https://') as HTMLInputElement).value).toBe('https://example.com/surge.zip')
    fireEvent.click(screen.getByRole('button', { name: '保存修改' }))
    await waitFor(() => expect(apiMock.updateClientDownload).toHaveBeenCalledWith('client-1', { name: 'Surge', platform: 'macOS', url: 'https://example.com/surge.zip', subscription_format: 'surge', enabled: true, sort_order: 0 }))
  })
})
