// @vitest-environment jsdom
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, test, vi } from 'vitest'
import { PortalPage } from './PortalPages'

const { apiMock } = vi.hoisted(() => ({ apiMock: {
  portal: vi.fn(), portalSubscriptions: vi.fn(), createPortalSubscription: vi.fn(),
} }))

vi.mock('./api', async () => {
  const actual = await vi.importActual<typeof import('./api')>('./api')
  return { ...actual, api: { ...actual.api, ...apiMock } }
})

describe('PortalPage', () => {
  afterEach(() => { cleanup(); vi.clearAllMocks() })

  test('client download cards navigate directly to the configured external URL', async () => {
    apiMock.portal.mockResolvedValue({
      user: { id: 'user-1', username: 'alice', display_name: 'Alice', role: 'USER', status: 'ACTIVE', must_change_password: false },
      traffic: { uplink_bytes: 0, downlink_bytes: 0, used_bytes: 0 },
      announcements: [],
      clients: [{ id: 'client-1', name: 'Surge', platform: 'macOS', url: 'https://dl.nssurge.com/mac/v6/Surge-latest.zip', subscription_format: 'surge' }],
    })
    apiMock.portalSubscriptions.mockResolvedValue({ subscriptions: [] })

    render(<PortalPage locale="zh-CN" fail={vi.fn()} />)

    const link = await screen.findByRole('link', { name: /Surge/ })
    expect(link.getAttribute('href')).toBe('https://dl.nssurge.com/mac/v6/Surge-latest.zip')
    expect(link.getAttribute('target')).toBeNull()
  })

  test('shows immediate progress and prevents duplicate subscription creation', async () => {
    apiMock.portal.mockResolvedValue({
      user: { id: 'user-1', username: 'alice', display_name: 'Alice', role: 'USER', status: 'ACTIVE', must_change_password: false },
      traffic: { uplink_bytes: 0, downlink_bytes: 0, used_bytes: 0 }, announcements: [], clients: [],
    })
    apiMock.portalSubscriptions.mockResolvedValue({ subscriptions: [] })
    apiMock.createPortalSubscription.mockReturnValue(new Promise(() => undefined))

    render(<PortalPage locale="zh-CN" fail={vi.fn()} />)
    const button = await screen.findByRole('button', { name: '生成订阅' })
    button.click()

    expect((await screen.findByRole('button', { name: '生成中…' }) as HTMLButtonElement).disabled).toBe(true)
    expect(apiMock.createPortalSubscription).toHaveBeenCalledTimes(1)
  })
})
