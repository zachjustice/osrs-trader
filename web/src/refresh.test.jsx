// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

const { get } = vi.hoisted(() => ({ get: vi.fn() }))

vi.mock('./api.js', () => ({ api: { get } }))

import { useRefreshRound } from './refresh.js'

const sources = {
  offers: { path: '/api/offers', expect: () => true },
  flips: { path: '/api/flips', expect: () => true },
}

afterEach(() => {
  vi.restoreAllMocks()
  get.mockReset()
})

describe('useRefreshRound', () => {
  it('keeps a failed view stale while committing the other view from a partial refresh', async () => {
    const offersFirst = [{ uuid: 'first' }]
    const offersSecond = [{ uuid: 'second' }]
    const flipsFirst = { items: ['first'] }
    const failedFlips = { kind: 'network', message: 'Flip could not be reached.' }
    let now = 1_000
    vi.spyOn(Date, 'now').mockImplementation(() => now)
    get.mockResolvedValueOnce(offersFirst).mockResolvedValueOnce(flipsFirst)

    const { result } = renderHook(() => useRefreshRound(sources))
    await waitFor(() => expect(result.current.settled).toBe(true))
    expect(result.current).toMatchObject({
      running: false,
      failed: [],
      panels: {
        offers: { data: offersFirst, receivedAt: 1_000, error: null, path: '/api/offers' },
        flips: { data: flipsFirst, receivedAt: 1_000, error: null, path: '/api/flips' },
      },
    })

    now = 2_000
    get.mockResolvedValueOnce(offersSecond).mockRejectedValueOnce(failedFlips)
    act(() => result.current.refresh())

    await waitFor(() => expect(result.current.running).toBe(false))
    expect(result.current.settled).toBe(true)
    expect(result.current.failed).toEqual(['flips'])
    expect(result.current.panels).toEqual({
      offers: { data: offersSecond, receivedAt: 2_000, error: null, path: '/api/offers' },
      flips: { data: flipsFirst, receivedAt: 1_000, error: failedFlips, path: '/api/flips' },
    })
  })

  it('drops a failed view\'s data when its own path changed since it was read', async () => {
    const failedFlips = { kind: 'network', message: 'Flip could not be reached.' }
    const narrowed = { ...sources, flips: { path: '/api/flips?start_ms=1', expect: () => true } }
    get.mockResolvedValueOnce([{ uuid: 'first' }]).mockResolvedValueOnce({ items: ['first'] })

    const { result, rerender } = renderHook(({ current }) => useRefreshRound(current), { initialProps: { current: sources } })
    await waitFor(() => expect(result.current.settled).toBe(true))

    get.mockResolvedValueOnce([{ uuid: 'second' }]).mockRejectedValueOnce(failedFlips)
    rerender({ current: narrowed })

    await waitFor(() => expect(result.current.failed).toEqual(['flips']))
    expect(result.current.panels.flips).toEqual({ data: null, receivedAt: null, error: failedFlips, path: '/api/flips?start_ms=1' })
    expect(result.current.panels.offers.data).toEqual([{ uuid: 'second' }])
  })

  it('keeps a failed view stale when only another view\'s path changed', async () => {
    const failedOffers = { kind: 'network', message: 'Flip could not be reached.' }
    const narrowed = { ...sources, flips: { path: '/api/flips?start_ms=1', expect: () => true } }
    get.mockResolvedValueOnce([{ uuid: 'first' }]).mockResolvedValueOnce({ items: ['first'] })

    const { result, rerender } = renderHook(({ current }) => useRefreshRound(current), { initialProps: { current: sources } })
    await waitFor(() => expect(result.current.settled).toBe(true))

    get.mockRejectedValueOnce(failedOffers).mockResolvedValueOnce({ items: ['second'] })
    rerender({ current: narrowed })

    await waitFor(() => expect(result.current.failed).toEqual(['offers']))
    expect(result.current.panels.offers).toMatchObject({ data: [{ uuid: 'first' }], error: failedOffers, path: '/api/offers' })
    expect(result.current.panels.flips).toMatchObject({ data: { items: ['second'] }, error: null, path: '/api/flips?start_ms=1' })
  })
})
