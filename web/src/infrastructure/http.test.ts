import { expect, it, vi } from 'vitest'
import { z } from 'zod'
import { HttpClient } from './http'
import { getFixture, response, sessionFixtures } from '../../tests/fixtures'

it('retires personal identity on authentication failure after the allowed CSRF retry', async () => {
  const expire = vi.fn()
  let posts = 0
  const fetcher = vi.fn<typeof fetch>((path) =>
    Promise.resolve(
      response(
        getFixture(
          sessionFixtures,
          path === '/api/auth/csrf'
            ? 'csrf'
            : ++posts === 1
              ? 'csrf_rejected'
              : 'me_anonymous',
        ),
      ),
    ),
  )
  const http = new HttpClient(fetcher, () => true, expire)
  await expect(
    http.request(
      '/api/personal',
      z.unknown(),
      { generation: 0, signal: new AbortController().signal },
      { method: 'POST', personal: true },
    ),
  ).rejects.toMatchObject({ status: 401 })
  expect(expire).toHaveBeenCalledOnce()
})

it('retries a PUT exactly once after an explicit CSRF rejection', async () => {
  let puts = 0
  const fetcher = vi.fn<typeof fetch>((path) =>
    Promise.resolve(
      response(
        getFixture(
          sessionFixtures,
          path === '/api/auth/csrf'
            ? 'csrf'
            : ++puts === 1
              ? 'csrf_rejected'
              : 'login',
        ),
      ),
    ),
  )
  const http = new HttpClient(fetcher, () => true, vi.fn())
  await expect(
    http.request(
      '/api/me/profile',
      z.unknown(),
      { generation: 0, signal: new AbortController().signal },
      { method: 'PUT', body: { display_name: 'Renamed Operator' } },
    ),
  ).resolves.toBeDefined()
  expect(puts).toBe(2)
  expect(
    fetcher.mock.calls.filter(([path]) => path === '/api/auth/csrf'),
  ).toHaveLength(2)
  expect(
    fetcher.mock.calls.filter(([path]) => path === '/api/me/profile'),
  ).toHaveLength(2)
})

it('rejects a superseded authentication failure without retiring the next Account', async () => {
  const expire = vi.fn()
  let current = true
  const fixture = getFixture(sessionFixtures, 'me_anonymous')
  const staleResponse = response(fixture)
  vi.spyOn(staleResponse, 'text').mockImplementation(
    () =>
      new Promise((resolve) => {
        queueMicrotask(() => {
          resolve(JSON.stringify(fixture.body))
          // Account replacement can run after parsing but before the caller's catch.
          queueMicrotask(() => {
            current = false
          })
        })
      }),
  )
  const http = new HttpClient(
    () => Promise.resolve(staleResponse),
    () => current,
    expire,
  )
  await expect(
    http.request(
      '/api/personal',
      z.unknown(),
      { generation: 0, signal: new AbortController().signal },
      { personal: true },
    ),
  ).rejects.toMatchObject({ kind: 'cancelled' })
  expect(expire).not.toHaveBeenCalled()
})
