// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'
import { api, invalidateReadCache, setUnauthorizedHandler } from './api'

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
  test("bounds cached windows", async () => {
    vi.mocked(fetch).mockImplementation(() => response({ points: [] }))
    for (let i = 0; i < 33; i++) await api.trafficSeries("node-1", i, i + 1000)
    await api.trafficSeries("node-1", 0, 1000)
    expect(fetch).toHaveBeenCalledTimes(34)
  })
  test("refreshes stale reads", async () => {
    vi.mocked(fetch).mockImplementation(() => response({ inbounds: [] }))
    const now = vi.spyOn(Date, "now").mockReturnValue(1000)
    try {
      await api.inbounds("node-1")
      now.mockReturnValue(31000)
      await api.inbounds("node-1")
      expect(fetch).toHaveBeenCalledTimes(2)
    } finally { now.mockRestore() }
  })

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

  test('reuses an already loaded traffic window across overview and traffic pages', async () => {
    vi.mocked(fetch).mockImplementation(() => response({ integrity: 'COMPLETE', gaps: [], points: [] }))
    await api.trafficSeries('node-1', 1000, 2000)
    await api.trafficSeries('node-1', 1000, 2000)
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  test('aborts stalled reads and allows an immediate retry', async () => {
    vi.useFakeTimers()
    try {
      vi.mocked(fetch).mockImplementationOnce((_, init) => new Promise((_, reject) => {
        init?.signal?.addEventListener('abort', () => reject(new Error('aborted')))
      })).mockImplementationOnce(() => response({revision: 2}))
      const timeout = expect(api.subscriptionConfig()).rejects.toMatchObject({ code: 'READ_TIMEOUT' })
      await vi.advanceTimersByTimeAsync(12001)
      await timeout
      await expect(api.subscriptionConfig()).resolves.toMatchObject({ revision: 2 })
    } finally { vi.useRealTimers() }
  })

  test('refreshes settings on demand after a revision conflict', async () => {
    vi.mocked(fetch).mockImplementationOnce(() => response({revision:1})).mockImplementationOnce(() => response({revision:2}))
    await api.subscriptionConfig()
    await api.subscriptionConfig()
    expect(fetch).toHaveBeenCalledTimes(1)
    await expect(api.subscriptionConfig(true)).resolves.toMatchObject({revision:2})
  })

  test('leaving a chart cancels the read without poisoning a return visit', async () => {
    const controller = new AbortController()
    vi.mocked(fetch).mockImplementationOnce((_, init) => new Promise((_, reject) => {
      init?.signal?.addEventListener('abort', () => reject(new Error('left page')))
    })).mockImplementationOnce(() => response({points:[]}))
    const first = api.trafficSeries('node-1', 1, 2, 3600000, controller.signal)
    controller.abort()
    const second = api.trafficSeries('node-1', 1, 2)
    await expect(first).rejects.toThrow('left page')
    await expect(second).resolves.toMatchObject({ points: [] })
  })
})

test('keeps the session for a wrong current password but signs out on expiry',async()=>{
  const logout=vi.fn()
  const unsubscribe=setUnauthorizedHandler(logout)
  vi.stubGlobal('fetch',vi.fn()
    .mockImplementationOnce(()=>response({error:{code:'INVALID_CREDENTIALS'}},401))
    .mockImplementationOnce(()=>response({error:{code:'UNAUTHORIZED'}},401)))
  try{
    await expect(api.changePassword('wrong','replacement-password')).rejects.toMatchObject({code:'INVALID_CREDENTIALS'})
    expect(logout).not.toHaveBeenCalled()
    await expect(api.changePassword('current','replacement-password')).rejects.toMatchObject({code:'UNAUTHORIZED'})
    expect(logout).toHaveBeenCalledOnce()
  }finally{unsubscribe();vi.unstubAllGlobals()}
})
