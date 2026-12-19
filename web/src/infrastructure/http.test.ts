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

function deferred() {
  let resolve!: (value: Response) => void
  const promise = new Promise<Response>((r) => {
    resolve = r
  })
  return { promise, resolve }
}

function csrfReply(token: string) {
  return response({
    ...getFixture(sessionFixtures, 'csrf'),
    body: { csrf_token: token },
  })
}

function sentTokens(fetcher: ReturnType<typeof vi.fn<typeof fetch>>) {
  return fetcher.mock.calls
    .filter(([path]) => path !== '/api/auth/csrf')
    .map(([, init]) => new Headers(init?.headers).get('X-CSRF-Token'))
}

it('shares one CSRF acquisition between writes that start before its reply', async () => {
  const reply = deferred()
  const fetcher = vi.fn<typeof fetch>((path) =>
    path === '/api/auth/csrf'
      ? reply.promise
      : Promise.resolve(response(getFixture(sessionFixtures, 'login'))),
  )
  const http = new HttpClient(fetcher, () => true, vi.fn())
  const lease = { generation: 0, signal: new AbortController().signal }
  const writes = [
    http.request('/api/one', z.unknown(), lease, { method: 'POST' }),
    http.request('/api/two', z.unknown(), lease, { method: 'PUT' }),
    http.token(lease),
  ]
  await Promise.resolve()
  reply.resolve(csrfReply('shared'))
  await Promise.all(writes)
  expect(
    fetcher.mock.calls.filter(([path]) => path === '/api/auth/csrf'),
  ).toHaveLength(1)
  expect(sentTokens(fetcher)).toEqual(['shared', 'shared'])
  expect(http.currentToken(lease)).toBe('shared')
})

it('lets a cancelled waiter detach without cancelling the shared acquisition', async () => {
  const reply = deferred()
  const fetcher = vi.fn<typeof fetch>(() => reply.promise)
  const http = new HttpClient(fetcher, () => true, vi.fn())
  const lease = { generation: 0, signal: new AbortController().signal }
  const waiter = new AbortController()
  const detached = http.token(lease, waiter.signal)
  const remaining = http.token(lease)
  waiter.abort()
  await expect(detached).rejects.toMatchObject({ kind: 'cancelled' })
  expect(fetcher.mock.calls[0]?.[1]?.signal?.aborted).toBe(false)
  reply.resolve(csrfReply('kept'))
  await expect(remaining).resolves.toBe('kept')
  expect(fetcher).toHaveBeenCalledOnce()
})

it('scopes CSRF acquisition to its generation when the generation retires', async () => {
  const retired = deferred()
  const next = deferred()
  const replies = [retired.promise, next.promise]
  let generation = 0
  // The fetcher ignores abort so a retired reply still arrives late.
  const fetcher = vi.fn<typeof fetch>(
    () => replies.shift() ?? Promise.reject(new Error('unexpected request')),
  )
  const http = new HttpClient(
    fetcher,
    (lease) => lease.generation === generation,
    vi.fn(),
  )
  const retiring = new AbortController()
  const first = { generation: 0, signal: retiring.signal }
  const stale = http.token(first)
  retiring.abort()
  generation = 1
  const following = { generation: 1, signal: new AbortController().signal }
  const current = http.token(following)
  expect(fetcher).toHaveBeenCalledTimes(2)
  next.resolve(csrfReply('next'))
  await expect(current).resolves.toBe('next')
  retired.resolve(csrfReply('retired'))
  await expect(stale).rejects.toMatchObject({ kind: 'cancelled' })
  expect(http.currentToken(following)).toBe('next')
  expect(http.currentToken(first)).toBeNull()
  await expect(http.token(following)).resolves.toBe('next')
  expect(fetcher).toHaveBeenCalledTimes(2)
})

it('shares one refresh between writes rejected with the same CSRF token', async () => {
  let tokens = 0
  const fetcher = vi.fn<typeof fetch>((path, init) => {
    if (path === '/api/auth/csrf')
      return Promise.resolve(csrfReply(`token-${++tokens}`))
    const token = new Headers(init?.headers).get('X-CSRF-Token')
    return Promise.resolve(
      response(
        getFixture(
          sessionFixtures,
          token === 'token-1' ? 'csrf_rejected' : 'login',
        ),
      ),
    )
  })
  const http = new HttpClient(fetcher, () => true, vi.fn())
  const lease = { generation: 0, signal: new AbortController().signal }
  await http.token(lease)
  await Promise.all([
    http.request('/api/one', z.unknown(), lease, { method: 'POST' }),
    http.request('/api/two', z.unknown(), lease, { method: 'POST' }),
  ])
  expect(tokens).toBe(2)
  expect(sentTokens(fetcher)).toEqual([
    'token-1',
    'token-1',
    'token-2',
    'token-2',
  ])
})

it('does not retry a write rejected again after its CSRF refresh', async () => {
  const fetcher = vi.fn<typeof fetch>((path) =>
    Promise.resolve(
      response(
        getFixture(
          sessionFixtures,
          path === '/api/auth/csrf' ? 'csrf' : 'csrf_rejected',
        ),
      ),
    ),
  )
  const http = new HttpClient(fetcher, () => true, vi.fn())
  await expect(
    http.request(
      '/api/one',
      z.unknown(),
      { generation: 0, signal: new AbortController().signal },
      { method: 'POST' },
    ),
  ).rejects.toMatchObject({ kind: 'csrf' })
  expect(sentTokens(fetcher)).toHaveLength(2)
  expect(
    fetcher.mock.calls.filter(([path]) => path === '/api/auth/csrf'),
  ).toHaveLength(2)
})
