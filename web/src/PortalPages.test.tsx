// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, test, vi } from 'vitest'
import { GuidesPage, AnnouncementAdminPage, ClientDownloadAdminPage, PortalPage } from './PortalPages'

const { apiMock } = vi.hoisted(() => ({ apiMock: {
  portal: vi.fn(), portalSubscriptions: vi.fn(), createPortalSubscription: vi.fn(), rotatePortalSubscription: vi.fn(),
  saveGuide:vi.fn(), announcements: vi.fn(), createAnnouncement: vi.fn(), deleteAnnouncement: vi.fn(),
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
    expect(link.getAttribute('target')).toBe('_blank')
    expect(link.classList.contains('table-button')).toBe(true)
    expect(link.querySelector('.lucide-download')).toBeTruthy()
    expect(link.textContent).toBe('下载')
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

    expect(await screen.findByRole('heading',{name:'订阅导入'})).toBeTruthy()
    expect(await screen.findAllByText('2026/11/17')).toHaveLength(1)
    expect(screen.queryByText(/panel\.example/)).toBeNull()
    expect(document.querySelector('.qr-view')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'clash 二维码' }))
    expect(document.querySelector('.qr-view svg')).toBeTruthy()
    expect(document.querySelector('.qr-view')?.textContent).not.toContain('/api/token')
    fireEvent.click(screen.getByText('关闭'))
    expect(document.querySelector('.qr-view')).toBeNull()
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
    const confirm = vi.spyOn(window,'confirm').mockReturnValueOnce(false).mockReturnValueOnce(true)
    fireEvent.click(await screen.findByRole('button', { name: '重新生成' }))
    expect(apiMock.rotatePortalSubscription).not.toHaveBeenCalled()
    fireEvent.click(await screen.findByRole('button', { name: '重新生成' }))
    confirm.mockRestore()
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
    fireEvent.input(screen.getByRole('textbox',{name:'内容'}), { target: { innerHTML: '今晚升级' } })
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
    expect(screen.getByText('创建时间')).toBeTruthy()
    expect(screen.getByRole('button', { name: '操作 notice-1' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '操作 notice-1' }))
    fireEvent.click(screen.getByRole('button', { name: '编辑' }))
    expect((screen.getByPlaceholderText('标题') as HTMLInputElement).value).toBe('维护通知')
    expect(screen.getByRole('textbox',{name:'内容'}).textContent).toBe('今晚升级')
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

describe('publishing and importing',()=>{
  afterEach(()=>{cleanup();vi.clearAllMocks()})
  test('can save an unpublished announcement with a preview',async()=>{
    apiMock.announcements.mockResolvedValue({announcements:[]})
    render(<AnnouncementAdminPage locale="zh-CN" fail={vi.fn()}/>)
    fireEvent.click(screen.getByRole('button',{name:'发布'}))
    fireEvent.change(screen.getByPlaceholderText('标题'),{target:{value:'Draft'}})
    fireEvent.input(screen.getByRole('textbox',{name:'内容'}),{target:{innerHTML:'Update'}})
    expect(screen.getByText('Draft')).toBeTruthy()
    fireEvent.click(screen.getByRole('button',{name:'草稿'}))
    fireEvent.click(screen.getByRole('button',{name:'保存草稿'}))
    await waitFor(()=>expect(apiMock.createAnnouncement).toHaveBeenCalledWith({title:'Draft',body:'Update',enabled:false}))
  })
  test('matches the client format to the private subscription without disclosing it',async()=>{
    const writeText=vi.fn(async()=>undefined)
    Object.defineProperty(navigator,'clipboard',{configurable:true,value:{writeText}})
    apiMock.portal.mockResolvedValue({user:{username:'alice',status:'ACTIVE'},traffic:{used_bytes:3},clients:[{name:'Box',id:'b',platform:'Android',url:'https://example.org',subscription_format:'singbox'}],announcements:[]})
    apiMock.portalSubscriptions.mockResolvedValue({current:{id:'id',created_at_ms:0,urls:{clash:'https://example.org/token-private?format=clash'}}})
    render(<PortalPage locale="zh-CN" fail={vi.fn()}/>)
    fireEvent.click(await screen.findByRole('button',{name:'复制订阅'}))
    await waitFor(()=>expect(writeText).toHaveBeenCalledWith('https://example.org/token-private?format=singbox'))
    expect(document.body.textContent).not.toContain('alice')
    fireEvent.click(screen.getByRole('button',{name:'使用教程'}))
    expect(screen.getByText(/新建配置/)).toBeTruthy()
    expect(document.body.textContent).not.toContain('token-private')
  })
  test('keeps downloads usable if the current token request fails',async()=>{
    apiMock.portal.mockResolvedValue({user:{username:'alice',status:'ACTIVE'},traffic:{used_bytes:3},clients:[{name:'Box',id:'b',platform:'Android',url:'https://example.org',subscription_format:'singbox'}],announcements:[]})
    apiMock.portalSubscriptions.mockRejectedValueOnce(new Error('offline'))
    render(<PortalPage locale="zh-CN" fail={vi.fn()}/>)
    expect(await screen.findByRole('link',{name:'下载 Box'})).toBeTruthy()
    expect(await screen.findByText(/订阅读取失败/)).toBeTruthy()
    expect(screen.queryByRole('button',{name:'生成订阅'})).toBeNull()
  })
})

test('schedules formatted content and strips active markup',async()=>{
  apiMock.announcements.mockResolvedValue({announcements:[]})
  render(<AnnouncementAdminPage locale="zh-CN" fail={vi.fn()}/>)
  fireEvent.click(screen.getByRole('button',{name:'发布'}))
  fireEvent.change(screen.getByPlaceholderText('标题'),{target:{value:'Later'}})
  fireEvent.input(screen.getByRole('textbox',{name:'内容'}),{target:{innerHTML:'<b>news</b><img src="x"><a href="javascript:alert(1)">text</a>'}})
  fireEvent.click(screen.getByRole('button',{name:'定时发布'}))
  fireEvent.click(screen.getByRole('button',{name:'确认定时发布'}))
  await waitFor(()=>expect(apiMock.createAnnouncement).toHaveBeenCalledWith({title:'Later',body:'<b>news</b><a>text</a>',rich:true,enabled:true,publish_at_ms:expect.any(Number)}))
  cleanup()
})

test('publishes a guide for only the selected client',async()=>{
  apiMock.clientDownloads.mockResolvedValue({clients:[{id:'mac',name:'Surge',platform:'macOS',subscription_format:'surge',enabled:true}]})
  render(<GuidesPage locale="zh-CN" fail={vi.fn()}/>)
  fireEvent.click(await screen.findByText('编辑教程'))
  fireEvent.input(screen.getByRole('textbox',{name:'内容'}),{target:{innerHTML:'<h2>macOS</h2><blockquote>Note</blockquote><pre>example</pre><b>macOS</b>'}})
  fireEvent.click(screen.getByText('发布教程'))
  await waitFor(()=>expect(apiMock.saveGuide).toHaveBeenCalledWith('mac','<h2>macOS</h2><blockquote>Note</blockquote><pre>example</pre><b>macOS</b>',true))
  cleanup()
})

test('v2rayN tutorial copies the V2Ray subscription',async()=>{
  const writeText=vi.fn(async()=>undefined)
  Object.defineProperty(navigator,'clipboard',{configurable:true,value:{writeText}})
  apiMock.portal.mockResolvedValue({user:{status:'ACTIVE'},traffic:{},clients:[{id:'v',name:'v2rayN',platform:'Windows',subscription_format:'v2ray',url:'https://github.com/2dust/v2rayN/releases/latest'}],announcements:[]})
  apiMock.portalSubscriptions.mockResolvedValue({current:{id:'x',created_at_ms:1,urls:{v2ray:'/sample?format=v2ray'}}})
  render(<PortalPage locale="zh-CN" fail={vi.fn()}/>)
  fireEvent.click(await screen.findByText('使用教程'))
  expect(screen.getByText(/v2rayN.exe/)).toBeTruthy()
  fireEvent.click(screen.getByRole('dialog',{hidden:true}).querySelector('button.primary')!)
  await waitFor(()=>expect(writeText).toHaveBeenCalledWith(location.origin+'/sample?format=v2ray'))
  cleanup()
})
