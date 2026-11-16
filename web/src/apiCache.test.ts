// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'
import { api, invalidateReadCache } from './api'

const response = (body: unknown, status = 200) => Promise.resolve(new Response(JSON.stringify(body), {
  status,
  headers: { 'Content-Type': 'application/json' },
}))

describe('table read cache', () => {
  beforeEach(() => {
    invalidateReadCache()
    vi.stubGlobal('fetch', vi.fn())
  })
  afterEach(() => vi.unstubAllGlobals())

  test('coalesces and reuses successful table reads', async () => {
    vi.mocked(fetch).mockImplementation(() => response({ inbounds: [] }))
    const first = api.inbounds('node-1')
    const second = api.inbounds('node-1')
    await Promise.all([first, second])
    await api.inbounds('node-1')
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  test('evicts a rejected read so retry can recover', async () => {
    vi.mocked(fetch)
      .mockImplementationOnce(() => response({ error: { message: 'temporary' } }, 503))
      .mockImplementationOnce(() => response({ inbounds: [] }))
    await expect(api.inbounds('node-1')).rejects.toThrow('temporary')
    await expect(api.inbounds('node-1')).resolves.toEqual({ inbounds: [] })
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  test('invalidates cached reads after a mutation', async () => {
    vi.mocked(fetch)
      .mockImplementationOnce(() => response({ inbounds: [] }))
      .mockImplementationOnce(() => response({ id: 'inbound-1' }, 201))
      .mockImplementationOnce(() => response({ inbounds: [{ id: 'inbound-1' }] }))
    await api.inbounds('node-1')
    await api.createInbound('node-1', { tag: 'new' })
    await api.inbounds('node-1')
    expect(fetch).toHaveBeenCalledTimes(3)
  })

  test('prefetches common node tables into the same cache', async () => {
    vi.mocked(fetch).mockImplementation((input) => {
      const path = String(input)
      if (path.includes('/users')) return response({ runtime_available: true, readiness_reason: '', users: [] })
      if (path.includes('/inbounds')) return response({ inbounds: [] })
      return response({ policies: [] })
    })
    await api.prefetchNodeTables('node-1')
    await Promise.all([api.users('node-1'), api.inbounds('node-1'), api.policies()])
    expect(fetch).toHaveBeenCalledTimes(3)
  })

  test('does not cache runtime node status probes', async () => {
    vi.mocked(fetch).mockImplementation(() => response({ node: { id: 'node-1' } }))
    await api.nodeStatus('node-1')
    await api.nodeStatus('node-1')
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  test('clears cached table data when authentication expires', async () => {
    vi.mocked(fetch)
      .mockImplementationOnce(() => response({ runtime_available: true, readiness_reason: '', users: [] }))
      .mockImplementationOnce(() => response({ error: { message: 'expired' } }, 401))
      .mockImplementationOnce(() => response({ runtime_available: true, readiness_reason: '', users: [] }))
    await api.users('node-1')
    await expect(api.me()).rejects.toThrow('expired')
    await api.users('node-1')
    expect(fetch).toHaveBeenCalledTimes(3)
  })

  test('an obsolete rejection cannot evict a newer cached request', async () => {
    let rejectOld!: (error: Error) => void
    const old = new Promise<Response>((_resolve, reject) => { rejectOld = reject })
    vi.mocked(fetch)
      .mockImplementationOnce(() => old)
      .mockImplementationOnce(() => response({ inbounds: [{ id: 'fresh' }] }))
    const obsolete = api.inbounds('node-1')
    invalidateReadCache()
    await api.inbounds('node-1')
    rejectOld(new Error('obsolete'))
    await expect(obsolete).rejects.toThrow('obsolete')
    await api.inbounds('node-1')
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  test('prefetches the remaining console pages as one-shot reads', async () => {
    vi.mocked(fetch).mockImplementation(() => response({
      config: {}, admins: [], logs: [], revisions: [], deployments: [], events: [], total: 0,
      certificates: [], commands: [], targets: [], diagnostics: [], configured: false,
    }))
    await api.prefetchConsolePages('node-1', true)
    const prefetchedCalls = vi.mocked(fetch).mock.calls.length
    await Promise.all([
      api.subscriptionConfig(), api.admins(), api.audits({ limit: 100 }),
      api.revisions('node-1'), api.deployments('node-1'),
    ])
    expect(fetch).toHaveBeenCalledTimes(prefetchedCalls)
    await api.admins()
    expect(fetch).toHaveBeenCalledTimes(prefetchedCalls + 1)
  })

  test('reuses an already loaded traffic window across overview and traffic pages', async () => {
    vi.mocked(fetch).mockImplementation(() => response({ integrity: 'COMPLETE', gaps: [], points: [] }))
    await api.trafficSeries('node-1', 1000, 2000)
    await api.trafficSeries('node-1', 1000, 2000)
    expect(fetch).toHaveBeenCalledTimes(1)
  })
})
