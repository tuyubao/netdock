// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { OverviewPage } from './PhasePages'

const { overview } = vi.hoisted(() => ({ overview: vi.fn() }))
vi.mock('./api', () => ({ api: { overview, trafficSeries: vi.fn(async () => ({points: [], integrity: "COMPLETE"})) }, invalidateReadCache: vi.fn() }))

describe('OverviewPage', () => {
  afterEach(cleanup)
  beforeEach(() => overview.mockResolvedValue({
    since_ms: 0, until_ms: 1,
    summary: { nodes_online: 1, nodes_total: 2, active_users: 1, inbounds: 2, traffic_bytes: 3000 },
    management: { available: true, cpu_usage_percent: 10, memory_used_bytes: 10, memory_total_bytes: 20, storage_used_bytes: 30, storage_total_bytes: 40, network_up_bps: 50, network_down_bps: 60, uptime_seconds: 1, observed_at_ms: 1 },
    nodes: [{ id: 'n1', name: 'edge-1', advertised_host: '203.0.113.1', online: true, agent_status: 'ONLINE', inbound_count: 2, protocols: ['TROJAN'], bandwidth_up_bps: 10, bandwidth_down_bps: 20, host: { available: true, observed_at_ms: 1, cpu_usage_percent: 15, memory_used_bytes: 1, memory_total_bytes: 2, storage_used_bytes: 3, storage_total_bytes: 4, network_up_bps: 5, network_down_bps: 6 } }],
    users: [{ id: 'u1', display_name: 'alice', status: 'ACTIVE', traffic_limit_bytes: 10000, used_bytes: 5000, bandwidth_up_bps: 7, bandwidth_down_bps: 8, node_count: 1, protocols: ['TROJAN'] }],
  }))

  it('loads one aggregate response and renders node and user status tables', async () => {
    const { container } = render(<OverviewPage locale="zh-CN" fail={vi.fn()} />)
    await waitFor(() => expect(overview).toHaveBeenCalledTimes(1))
    expect(screen.getByText('edge-1')).toBeTruthy()
    expect(screen.getByText('alice')).toBeTruthy()
    expect(screen.getByText('4.9 KiB / 9.8 KiB')).toBeTruthy()
    expect(container.querySelectorAll('.overview-section')).toHaveLength(3)
    expect(container.querySelectorAll('.overview-metrics > .resource-grid')).toHaveLength(2)
    expect(screen.queryByText('管理节点资源')).toBeNull()
  })

  it('filters the existing snapshot and opens health for the plotted node', async () => {
    const navigate = vi.fn()
    render(<OverviewPage locale="zh-CN" fail={vi.fn()} navigate={navigate} />)
    fireEvent.click(await screen.findByRole('button', { name: /检查服务/ }))
    expect(navigate).toHaveBeenCalledWith('health', 'n1')
    fireEvent.click(screen.getByRole('button', { name: '仅离线' }))
    expect(screen.queryByText('edge-1')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: '需关注' }))
    expect(screen.queryByText('alice')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: '需关注' }))
    expect(screen.getByText('alice')).toBeTruthy()
  })
})
