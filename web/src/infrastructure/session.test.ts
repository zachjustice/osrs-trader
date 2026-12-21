import { describe, expect, it, vi } from 'vitest'
import { z } from 'zod'
import { MutationObserver, QueryObserver } from '@tanstack/react-query'
import { createSession } from './session'
import type { Session } from './session'
import {
  pendingPluginContext,
  rememberAuthorization,
  rememberPurchase,
  signInDestination,
} from './navigation'
import {
  getFixture,
  response,
  authorizationFixtures,
  recoveryFixtures,
  resendFixtures,
  accountSessionsFixtures,
  historySnapshotFixtures,
  sessionFixtures as fixtures,
} from '../../tests/fixtures'
import { sessionsSchema } from './schemas'
import type { Fixture } from '../../tests/fixtures'

const fixture = (name: string) => response(getFixture(fixtures, name))

const billingID = '12345678-1234-4234-8234-123456789abc'
const purchaseHandle = '22345678-1234-4234-8234-123456789abc'

describe('billing transport and Account lifetime', () => {
  it('sends the verified preview and Checkout through CSRF and validates their responses', async () => {
    const fetcher = vi.fn<typeof fetch>((path) => {
      if (path === '/api/me') return Promise.resolve(fixture('me'))
      if (path === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
      if (path === '/api/billing/preview')
        return Promise.resolve(
          new Response(
            JSON.stringify({
              characters: 3,
              interval: 'annual',
              amount_cents: 2000,
              currency: 'usd',
              effective: 'after payment confirmation',
            }),
          ),
        )
      if (path === '/api/billing/checkout')
        return Promise.resolve(
          new Response(
            JSON.stringify({
              purchase_id: billingID,
              url: 'https://checkout.example/session',
            }),
          ),
        )
      throw new Error('Unexpected request')
    })
    const session = createSession({ fetcher })
    await session.resolveIdentity()
    expect(
      (
        await session.queryClient.fetchQuery(
          session.billingPreviewOptions(3, 'annual'),
        )
      ).amount_cents,
    ).toBe(2000)
    window.localStorage.clear()
    rememberPurchase(purchaseHandle)
    await session.startCheckout({
      context: purchaseHandle,
      mutationKey: 'purchase-key',
    })
    expect(signInDestination('/account')).toBe('/account')
    for (const path of ['/api/billing/preview', '/api/billing/checkout']) {
      const request = fetcher.mock.calls.find(([input]) => input === path)?.[1]
      expect(request).toMatchObject({
        method: 'POST',
        headers: { 'X-CSRF-Token': 'fixture-csrf-token' },
      })
    }
    expect(
      fetcher.mock.calls.find(([path]) => path === '/api/billing/preview')?.[1]
        ?.body,
    ).toBe('{"characters":3,"interval":"annual"}')
  })

  it('rejects malformed billing successes and errors, and forgets unavailable contexts', async () => {
    let reply = new Response('{}')
    const fetcher = vi.fn<typeof fetch>((path) => {
      if (path === '/api/me') return Promise.resolve(fixture('me'))
      if (path === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
      return Promise.resolve(reply.clone())
    })
    const session = createSession({ fetcher })
    await session.resolveIdentity()
    reply = new Response(
      '{"plan":"free","allowance":"bad","billing_notice":null}',
    )
    await expect(
      session.queryClient.fetchQuery(session.billingOptions()),
    ).rejects.toMatchObject({ kind: 'malformed' })
    reply = new Response(
      '{"characters":3,"interval":"annual","amount_cents":"bad","currency":"usd","effective":"after payment confirmation"}',
    )
    await expect(
      session.queryClient.fetchQuery(
        session.billingPreviewOptions(3, 'annual'),
      ),
    ).rejects.toMatchObject({ kind: 'malformed' })
    reply = new Response('{"context":"bad","characters":3,"interval":"annual"}')
    await expect(
      session.createBillingContext(3, 'annual'),
    ).rejects.toMatchObject({ kind: 'malformed' })
    reply = new Response('{"context":"bad","characters":3,"interval":"annual"}')
    await expect(
      session.queryClient.fetchQuery(
        session.billingContextOptions(purchaseHandle),
      ),
    ).rejects.toMatchObject({ kind: 'malformed' })
    reply = new Response(
      '{"purchase_id":"bad","url":"https://checkout.example"}',
    )
    await expect(
      session.startCheckout({
        characters: 3,
        interval: 'annual',
        mutationKey: 'purchase-key',
      }),
    ).rejects.toMatchObject({ kind: 'malformed' })
    reply = new Response('{"detail":42}', { status: 409 })
    await expect(
      session.startCheckout({
        characters: 3,
        interval: 'annual',
        mutationKey: 'purchase-key',
      }),
    ).rejects.toMatchObject({ kind: 'malformed' })
    reply = new Response(
      '{"purchase_id":"bad","status":"pending","characters":3,"interval":"annual"}',
    )
    await expect(
      session.queryClient.fetchQuery(session.purchaseOptions(billingID)),
    ).rejects.toMatchObject({ kind: 'malformed' })
    reply = new Response('{"detail":42}', { status: 503 })
    await expect(
      session.queryClient.fetchQuery(session.purchaseOptions(billingID)),
    ).rejects.toMatchObject({ kind: 'malformed' })
    reply = new Response('{"url":17}')
    await expect(session.billingPortal()).rejects.toMatchObject({
      kind: 'malformed',
    })
    window.localStorage.clear()
    rememberPurchase(purchaseHandle)
    reply = new Response(
      '{"code":"context_unavailable","detail":"Purchase context is unavailable."}',
      { status: 404 },
    )
    await expect(
      session.queryClient.fetchQuery(
        session.billingContextOptions(purchaseHandle),
      ),
    ).rejects.toMatchObject({ code: 'context_unavailable' })
    expect(signInDestination('/account')).toBe('/account')
    rememberPurchase(purchaseHandle)
    await expect(
      session.startCheckout({
        context: purchaseHandle,
        mutationKey: 'purchase-key',
      }),
    ).rejects.toMatchObject({ code: 'context_unavailable' })
    expect(signInDestination('/account')).toBe('/account')
  })

  it('rejects Checkout and reconciliation results after Account retirement', async () => {
    for (const operation of ['checkout', 'reconcile'] as const) {
      let release: (value: Response) => void = () => {
        throw new Error('request not started')
      }
      const fetcher = vi.fn<typeof fetch>((path) => {
        if (path === '/api/me') return Promise.resolve(fixture('me'))
        if (path === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
        return new Promise<Response>((resolve) => {
          release = resolve
        })
      })
      const session = createSession({ fetcher })
      await session.resolveIdentity()
      const pending =
        operation === 'checkout'
          ? session.startCheckout({
              characters: 1,
              interval: 'monthly',
              mutationKey: 'purchase-key',
            })
          : session.queryClient.fetchQuery(session.purchaseOptions(billingID))
      const path =
        operation === 'checkout'
          ? '/api/billing/checkout'
          : '/api/billing/purchases/' + billingID + '/reconcile'
      await vi.waitFor(() =>
        expect(fetcher.mock.calls.some(([input]) => input === path)).toBe(true),
      )
      const rejected =
        operation === 'checkout'
          ? expect(pending).rejects.toMatchObject({ kind: 'cancelled' })
          : expect(pending).rejects.toMatchObject({ message: 'CancelledError' })
      session.retire('anonymous')
      release(
        new Response(
          JSON.stringify(
            operation === 'checkout'
              ? {
                  purchase_id: billingID,
                  url: 'https://checkout.example/session',
                }
              : {
                  purchase_id: billingID,
                  status: 'completed',
                  characters: 1,
                  interval: 'monthly',
                },
          ),
        ),
      )
      await rejected
      expect(session.queryClient.getQueryCache().getAll()).toHaveLength(0)
    }
  })

  it('polls only while a purchase remains pending', async () => {
    let status = 'pending'
    const fetcher = vi.fn<typeof fetch>((path) => {
      if (path === '/api/me') return Promise.resolve(fixture('me'))
      if (path === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
      if (path === '/api/billing/purchases/' + billingID + '/reconcile')
        return Promise.resolve(
          new Response(
            JSON.stringify({
              purchase_id: billingID,
              status,
              characters: 1,
              interval: 'monthly',
            }),
          ),
        )
      throw new Error('Unexpected request')
    })
    const session = createSession({ fetcher })
    await session.resolveIdentity()
    const options = session.purchaseOptions(billingID)
    await session.queryClient.fetchQuery(options)
    const query = new QueryObserver(
      session.queryClient,
      options,
    ).getCurrentQuery()
    if (typeof options.refetchInterval !== 'function')
      throw new Error('Missing purchase polling policy')
    expect(options.refetchInterval(query)).toBe(3000)
    status = 'completed'
    await session.queryClient.invalidateQueries({ queryKey: options.queryKey })
    await session.queryClient.fetchQuery(options)
    expect(options.refetchInterval(query)).toBe(false)
    session.retire('anonymous')
    expect(session.queryClient.getQueryCache().getAll()).toHaveLength(0)
  })
})

it('reads History through the selected Character and keys the snapshot beneath it', async () => {
  const fetcher = vi.fn<typeof fetch>((input) => {
    if (input === '/api/me') return Promise.resolve(fixture('me'))
    if (
      typeof input === 'string' &&
      input.startsWith('/api/characters/character-alt/history?')
    ) {
      const recorded = getFixture(historySnapshotFixtures, 'history')
      return Promise.resolve(
        response({
          ...recorded,
          body: {
            ...z.record(z.string(), z.unknown()).parse(recorded.body),
            character_id: 'character-alt',
          },
        }),
      )
    }
    throw new Error('Unexpected request')
  })
  const session = createSession({ fetcher })
  await session.resolveIdentity()
  const snapshot = await session.queryClient.fetchQuery(
    session.historyOptions(
      'character-alt',
      { range: '7d', startDate: '', endDate: '', itemId: null, query: '' },
      { sort: 'completed_at', direction: 'desc' },
    ),
  )
  expect(snapshot.character_id).toBe('character-alt')
  const request = fetcher.mock.calls
    .map(([path]) => (typeof path === 'string' ? path : undefined))
    .find((path) => path?.startsWith('/api/characters/character-alt/history?'))
  const params = new URLSearchParams(request?.split('?')[1])
  expect(params.get('range')).toBe('7d')
  expect(params.get('sort')).toBe('completed_at')
  expect(params.get('direction')).toBe('desc')
  expect(params.get('tz') ?? 'UTC').toBe(
    Intl.DateTimeFormat().resolvedOptions().timeZone,
  )
  expect(
    session.queryClient
      .getQueryCache()
      .getAll()
      .some((query) => query.queryKey.includes('character-alt')),
  ).toBe(true)
})

it('cancels a delayed History read when its Character is retired', async () => {
  let release: (value: Response) => void = () => {
    throw new Error('History did not start')
  }
  const fetcher = vi.fn<typeof fetch>((input) => {
    if (input === '/api/me') return Promise.resolve(fixture('me'))
    if (typeof input === 'string' && input.includes('/history?'))
      return new Promise<Response>((resolve) => {
        release = resolve
      })
    throw new Error('Unexpected request')
  })
  const session = createSession({ fetcher })
  await session.resolveIdentity()
  const options = session.historyOptions(
    'character-main',
    { range: '7d', startDate: '', endDate: '', itemId: null, query: '' },
    { sort: 'completed_at', direction: 'desc' },
  )
  const read = session.queryClient.fetchQuery(options)
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2))

  await session.retireHistory('character-main')
  const recorded = getFixture(historySnapshotFixtures, 'history')
  release(
    response({
      ...recorded,
      body: {
        ...z.record(z.string(), z.unknown()).parse(recorded.body),
        character_id: 'character-main',
      },
    }),
  )

  await expect(read).rejects.toBeDefined()
  expect(session.queryClient.getQueryData(options.queryKey)).toBeUndefined()
})
function server() {
  let identity = 'me'
  const fetcher = vi.fn<typeof fetch>((input) => {
    if (input === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
    if (input === '/api/auth/login') return Promise.resolve(fixture('login'))
    if (input === '/api/auth/logout') return Promise.resolve(fixture('logout'))
    if (input === '/api/me') return Promise.resolve(fixture(identity))
    throw new Error('Unexpected request')
  })
  return {
    fetcher,
    session: createSession({ fetcher }),
    identity: (next: string) => {
      identity = next
    },
  }
}

describe('Account transport and lifetime', () => {
  it('keeps personal results on a failed account-wide sign-out, then retires them after a CSRF-protected retry', async () => {
    const { session, fetcher } = server()
    await session.resolveIdentity()
    window.localStorage.clear()
    rememberAuthorization('opaque-sign-out')
    const generation = session.getSnapshot().generation
    session.queryClient.setQueryData(['personal', generation, 'history'], {
      private: 'investigation',
    })
    let attempts = 0
    fetcher.mockImplementation((input) => {
      if (input === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
      if (input === '/api/me/sign-out-everywhere')
        return Promise.resolve(
          response(
            getFixture(
              accountSessionsFixtures,
              ++attempts === 1
                ? 'sign_out_everywhere_failed'
                : 'signed_out_everywhere',
            ),
          ),
        )
      throw new Error('Unexpected request')
    })

    await expect(session.signOutEverywhere()).rejects.toMatchObject({
      kind: 'server',
    })
    expect(session.getSnapshot()).toMatchObject({
      status: 'verified',
      generation,
    })
    expect(
      session.queryClient.getQueryData(['personal', generation, 'history']),
    ).toEqual({ private: 'investigation' })
    expect(pendingPluginContext()).toBe('/authorize?request_id=opaque-sign-out')

    await session.signOutEverywhere()
    expect(
      fetcher.mock.calls.filter(
        ([path]) => path === '/api/me/sign-out-everywhere',
      ),
    ).toHaveLength(2)
    expect(
      fetcher.mock.calls.find(
        ([path]) => path === '/api/me/sign-out-everywhere',
      )?.[1],
    ).toMatchObject({
      method: 'POST',
      body: null,
      headers: { 'X-CSRF-Token': 'fixture-csrf-token' },
    })
    expect(session.getSnapshot()).toMatchObject({
      status: 'anonymous',
      user: null,
    })
    expect(session.queryClient.getQueryCache().getAll()).toHaveLength(0)
    expect(pendingPluginContext()).toBeNull()
    window.localStorage.clear()
  })

  it('uses CSRF to revoke the current Browser session and retires its Account immediately', async () => {
    const { session, fetcher } = server()
    await session.resolveIdentity()
    const generation = session.getSnapshot().generation
    session.queryClient.setQueryData(
      ['personal', generation, 'sessions'],
      sessionsSchema.parse(
        getFixture(accountSessionsFixtures, 'sessions').body,
      ),
    )
    fetcher.mockImplementation((input) => {
      if (input === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
      if (input === '/api/sessions/session-browser-current')
        return Promise.resolve(
          response(
            getFixture(accountSessionsFixtures, 'current_session_revoked'),
          ),
        )
      throw new Error('Unexpected request')
    })

    await session.revokeSession('session-browser-current', true)

    const request = fetcher.mock.calls.find(
      ([path]) => path === '/api/sessions/session-browser-current',
    )?.[1]
    expect(request?.method).toBe('DELETE')
    expect(request?.headers).toMatchObject({
      'X-CSRF-Token': 'fixture-csrf-token',
    })
    expect(session.getSnapshot()).toMatchObject({
      status: 'anonymous',
      user: null,
    })
    expect(
      session.queryClient.getQueryData(['personal', generation, 'sessions']),
    ).toBeUndefined()
  })

  it('rejects malformed success and error responses before exposing data', async () => {
    const { session, fetcher } = server()
    await session.resolveIdentity()
    fetcher.mockResolvedValue(new Response('{"user":{}}', { status: 200 }))
    await expect(session.resolveIdentity()).rejects.toMatchObject({
      kind: 'malformed',
    })
    fetcher.mockResolvedValue(new Response('{"detail":42}', { status: 503 }))
    await expect(session.resolveIdentity()).rejects.toMatchObject({
      kind: 'malformed',
    })
  })

  it('refreshes CSRF once after a confirmed CSRF rejection and never replays credential failures', async () => {
    const { session, fetcher } = server()
    let posts = 0
    fetcher.mockImplementation((input) => {
      if (input === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
      if (input === '/api/auth/login')
        return Promise.resolve(
          fixture(++posts === 1 ? 'csrf_rejected' : 'login_invalid'),
        )
      throw new Error('Unexpected request')
    })
    await expect(
      session.signIn({ email: 'ledger@example.com', password: 'wrong' }),
    ).rejects.toMatchObject({ kind: 'unauthorized' })
    expect(posts).toBe(2)
    const sent = fetcher.mock.calls.filter(
      ([path]) => path === '/api/auth/login',
    )
    expect(sent[0]?.[1]).toMatchObject({
      credentials: 'same-origin',
      headers: { 'X-CSRF-Token': 'fixture-csrf-token' },
    })
    expect(
      fetcher.mock.calls.filter(([path]) => path === '/api/auth/csrf'),
    ).toHaveLength(2)
    expect(session.queryClient.getMutationCache().getAll()).toHaveLength(0)
  })

  it('aborts personal reads and rejects late results after an Account change even if transport ignores abort', async () => {
    const { session, fetcher, identity } = server()
    await session.resolveIdentity()
    let release: (value: Response) => void = () => {
      throw new Error('Request did not start')
    }
    fetcher.mockImplementationOnce(
      () =>
        new Promise<Response>((resolve) => {
          release = resolve
        }),
    )
    const lease = session.capture()
    const delayed = session.read(
      '/api/sessions',
      z.object({ sessions: z.array(z.unknown()) }),
      lease,
    )
    const failed = expect(delayed).rejects.toMatchObject({ kind: 'cancelled' })
    identity('me_other')
    await session.resolveIdentity()
    expect(lease.signal.aborted).toBe(true)
    release(new Response('{"sessions":[]}'))
    await failed
    expect(session.getSnapshot().user?.email).toBe('second@example.com')
  })

  it('retires Query data, mutation data and subscriptions on sign-out and authentication failure', async () => {
    const { session, identity } = server()
    await session.resolveIdentity()
    session.queryClient.setQueryData(['personal', 'record'], 'private')
    await session.signOut()
    expect(session.queryClient.getQueryCache().getAll()).toHaveLength(0)
    expect(session.getSnapshot().user).toBeNull()
    identity('me')
    await session.resolveIdentity()
    identity('me_anonymous')
    expect(await session.resolveIdentity()).toBeNull()
    expect(session.getSnapshot().status).toBe('anonymous')
    expect(session.queryClient.getQueryCache().getAll()).toHaveLength(0)
  })

  it('publishes every authenticated snapshot with its user', async () => {
    const { session, identity } = server()
    const snapshots: ReturnType<Session['getSnapshot']>[] = []
    session.subscribe(() => snapshots.push(session.getSnapshot()))
    identity('me_anonymous')
    await session.resolveIdentity()
    identity('me_pending')
    await session.resolveIdentity()
    identity('me')
    await session.resolveIdentity()
    identity('me_other')
    await session.resolveIdentity()
    await session.signIn({ email: 'a@example.com', password: 'secret' })
    await session.signOut()
    expect(snapshots.map((snapshot) => snapshot.status)).toEqual(
      expect.arrayContaining([
        'anonymous',
        'pending',
        'verified',
        'signed-out',
      ]),
    )
    for (const snapshot of snapshots)
      expect(snapshot.user !== null).toBe(
        snapshot.status === 'pending' || snapshot.status === 'verified',
      )
  })

  it('retires the lease and both caches before the first retirement notification', async () => {
    const { session } = server()
    await session.resolveIdentity()
    const generation = session.getSnapshot().generation
    const personalKey = ['personal', generation, 'sessions']
    session.queryClient.setQueryData(
      personalKey,
      sessionsSchema.parse(
        getFixture(accountSessionsFixtures, 'sessions').body,
      ),
    )
    const mutation = new MutationObserver(session.queryClient, {
      mutationKey: ['personal', generation, 'revoke'],
      mutationFn: () => new Promise<never>(() => {}),
    })
    const unobserve = mutation.subscribe(() => {})
    mutation.mutate().catch(() => {})
    expect(session.queryClient.getMutationCache().getAll()).toHaveLength(1)
    const lease = session.capture()
    // Observers may render the next Account on notification, so everything
    // is checked at that instant rather than after retirement returns.
    const seen: {
      leaseCurrent: boolean
      leaseAborted: boolean
      snapshot: ReturnType<Session['getSnapshot']>
      personal: unknown
      mutations: number
    }[] = []
    const unsubscribe = session.subscribe(() =>
      seen.push({
        leaseCurrent: session.isCurrent(lease),
        leaseAborted: lease.signal.aborted,
        snapshot: session.getSnapshot(),
        personal: session.queryClient.getQueryData(personalKey),
        mutations: session.queryClient.getMutationCache().getAll().length,
      }),
    )

    session.retire('anonymous')
    expect(seen).toEqual([
      {
        leaseCurrent: false,
        leaseAborted: true,
        snapshot: {
          generation: generation + 1,
          status: 'anonymous',
          user: null,
        },
        personal: undefined,
        mutations: 0,
      },
    ])

    unsubscribe()
    session.retire()
    expect(session.getSnapshot().generation).toBe(generation + 2)
    expect(seen).toHaveLength(1)
    unobserve()
  })

  it('lets a pending logout finish after page cache retirement', async () => {
    const { session, fetcher } = server()
    await session.resolveIdentity()
    let releaseLogout: (value: Response) => void = () => {
      throw new Error('Logout did not start')
    }
    fetcher.mockImplementation((input) => {
      if (input === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
      if (input === '/api/auth/logout')
        return new Promise<Response>((resolve) => {
          releaseLogout = resolve
        })
      throw new Error('Unexpected request')
    })
    const logout = session.signOut()
    await vi.waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith(
        '/api/auth/logout',
        expect.anything(),
      ),
    )
    const lease = session.capture()
    session.queryClient.setQueryData(['personal', 'record'], 'private')
    session.retire()
    expect(session.queryClient.getQueryCache().getAll()).toHaveLength(0)
    expect(session.getSnapshot()).toMatchObject({
      generation: lease.generation,
      status: 'signing-out',
      user: null,
    })
    expect(lease.signal.aborted).toBe(false)
    releaseLogout(fixture('logout'))
    await logout
    expect(session.getSnapshot()).toMatchObject({
      generation: lease.generation,
      status: 'signed-out',
      user: null,
    })
  })

  it('keeps a retiring Account signed out through deferred identity replies and a failed logout', async () => {
    const { session, fetcher } = server()
    await session.resolveIdentity()
    const deferred: ((value: Response) => void)[] = []
    let logouts = 0
    fetcher.mockImplementation((input) => {
      if (input === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
      if (input === '/api/me')
        return new Promise<Response>((resolve) => deferred.push(resolve))
      if (input === '/api/auth/logout')
        return new Promise<Response>((resolve) => {
          deferred.push(resolve)
          logouts++
        })
      throw new Error('Unexpected request')
    })
    const stale = session.resolveIdentity()
    const staleRefused = expect(stale).rejects.toMatchObject({
      kind: 'cancelled',
    })
    await vi.waitFor(() => expect(deferred).toHaveLength(1))
    const releaseStale = deferred[0]
    const signingOut = session.signOut()
    const failed = expect(signingOut).rejects.toMatchObject({ kind: 'server' })
    expect(session.signOut()).toBe(signingOut)
    expect(session.getSnapshot()).toMatchObject({
      status: 'signing-out',
      user: null,
    })
    expect(session.queryClient.getQueryCache().getAll()).toHaveLength(0)
    await vi.waitFor(() => expect(logouts).toBe(1))
    const releaseLogout = deferred[1]
    expect(await session.resolveIdentity()).toBeNull()
    releaseStale?.(fixture('me'))
    await staleRefused
    expect(session.getSnapshot().status).toBe('signing-out')
    expect(session.identityIsStale()).toBe(false)

    releaseLogout?.(
      new Response(
        JSON.stringify({ code: 'internal_error', detail: 'unavailable' }),
        { status: 500 },
      ),
    )
    await failed
    expect(session.getSnapshot()).toMatchObject({
      status: 'sign-out-failed',
      user: null,
    })
    session.retire()
    expect(await session.resolveIdentity()).toBeNull()
    expect(session.getSnapshot()).toMatchObject({
      status: 'sign-out-failed',
      user: null,
    })
    // Only the initial read and the one refused after signing out began.
    expect(
      fetcher.mock.calls.filter(([path]) => path === '/api/me'),
    ).toHaveLength(2)

    const retry = session.signOut()
    expect(session.getSnapshot().status).toBe('signing-out')
    await vi.waitFor(() => expect(logouts).toBe(2))
    deferred[2]?.(fixture('logout'))
    await retry
    expect(session.getSnapshot()).toMatchObject({
      status: 'signed-out',
      user: null,
    })
  })

  it('consumes a caller cancellation signal and rejects a late identity after retirement', async () => {
    const { session, fetcher } = server()
    let release: (value: Response) => void = () => {
      throw new Error('Request did not start')
    }
    fetcher.mockImplementationOnce(
      () =>
        new Promise<Response>((resolve) => {
          release = resolve
        }),
    )
    const request = session.resolveIdentity()
    const failed = expect(request).rejects.toBeDefined()
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalled())
    session.retire()
    release(fixture('me'))
    await failed
    expect(session.getSnapshot().user).toBeNull()
  })

  it('refuses a late profile update after the Account changes', async () => {
    const { session, fetcher, identity } = server()
    await session.resolveIdentity()
    let release: (value: Response) => void = () => {
      throw new Error('Request did not start')
    }
    fetcher.mockImplementation((input) => {
      if (input === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
      if (input === '/api/me/profile')
        return new Promise<Response>((resolve) => {
          release = resolve
        })
      if (input === '/api/me') return Promise.resolve(fixture('me_other'))
      throw new Error('Unexpected request')
    })
    const update = session.updateDisplayName('Renamed Operator')
    const cancelled = expect(update).rejects.toMatchObject({
      kind: 'cancelled',
    })
    await vi.waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith(
        '/api/me/profile',
        expect.anything(),
      ),
    )
    identity('me_other')
    await session.resolveIdentity()
    release(fixture('login'))
    await cancelled
    expect(session.getSnapshot().user?.email).toBe('second@example.com')
  })
})

it('removes a delayed personal Query and refuses an old authentication failure after Account change', async () => {
  const { session, fetcher, identity } = server()
  await session.resolveIdentity()
  let release: (value: Response) => void = () => {
    throw new Error('Request did not start')
  }
  fetcher.mockImplementationOnce(
    () =>
      new Promise<Response>((resolve) => {
        release = resolve
      }),
  )
  const options = session.authorizationOptions('opaque-281')
  const request = session.queryClient.fetchQuery(options)
  const cancelled = expect(request).rejects.toBeDefined()
  identity('me_other')
  await session.resolveIdentity()
  release(response(getFixture(authorizationFixtures, 'preview')))
  await cancelled
  expect(session.queryClient.getQueryData(options.queryKey)).toBeUndefined()
  expect(session.getSnapshot().user?.email).toBe('second@example.com')
})

it('honors caller cancellation without ending the current Account', async () => {
  const { session, fetcher } = server()
  await session.resolveIdentity()
  const caller = new AbortController()
  let release: (value: Response) => void = () => {
    throw new Error('Request did not start')
  }
  fetcher.mockImplementationOnce(
    () =>
      new Promise<Response>((resolve) => {
        release = resolve
      }),
  )
  const request = session.read(
    '/api/sessions',
    z.unknown(),
    session.capture(),
    caller.signal,
  )
  const cancelled = expect(request).rejects.toMatchObject({ kind: 'cancelled' })
  caller.abort()
  expect(fetcher.mock.lastCall?.[1]?.signal?.aborted).toBe(true)
  release(new Response('{}'))
  await cancelled
  expect(session.getSnapshot().status).toBe('verified')
})

it('keeps authorization CSRF outside Query data while supplying the current native form', async () => {
  const { session, fetcher } = server()
  await session.resolveIdentity()
  fetcher.mockImplementation((input) => {
    if (input === '/api/auth/authorize/preview?request_id=opaque-281')
      return Promise.resolve(
        response(getFixture(authorizationFixtures, 'preview')),
      )
    if (input === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
    throw new Error('Unexpected request')
  })
  const options = session.authorizationOptions('opaque-281')
  const data = await session.queryClient.fetchQuery(options)
  expect(data).toEqual(getFixture(authorizationFixtures, 'preview').body)
  expect(session.queryClient.getQueryData(options.queryKey)).toEqual(data)
  expect(
    JSON.stringify(session.queryClient.getQueryCache().getAll()),
  ).not.toContain('fixture-csrf-token')
  expect(session.authorizationToken()).toBe('fixture-csrf-token')
  session.retire()
  expect(session.authorizationToken()).toBeNull()
})

it.each([
  ['preview', '/authorize?request_id=opaque-281'],
  ['preview_unavailable', '/history'],
] as const)(
  'checks a remembered Plugin request after sign-in when preview is %s',
  async (preview, destination) => {
    window.localStorage.clear()
    rememberAuthorization('opaque-281')
    const { session, fetcher } = server()
    fetcher.mockImplementation((input) => {
      if (input === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
      if (input === '/api/auth/login') return Promise.resolve(fixture('login'))
      if (input === '/api/me') return Promise.resolve(fixture('me'))
      if (input === '/api/auth/authorize/preview?request_id=opaque-281')
        return Promise.resolve(
          response(getFixture(authorizationFixtures, preview)),
        )
      throw new Error('Unexpected request')
    })
    await session.signIn({
      email: 'ledger@example.com',
      password: 'a long enough password',
    })
    expect(await session.destinationAfterSignIn(undefined)).toBe(destination)
    expect(pendingPluginContext()).toBe(
      preview === 'preview' ? '/authorize?request_id=opaque-281' : null,
    )
    window.localStorage.clear()
  },
)

it('re-resolves a pending Account after authorization eligibility changes', async () => {
  const { session, fetcher } = server()
  await session.resolveIdentity()
  session.queryClient.setQueryData(['personal', 'record'], 'private')
  fetcher.mockImplementation((input) => {
    if (input === '/api/auth/authorize/preview?request_id=opaque-281')
      return Promise.resolve(
        response(getFixture(authorizationFixtures, 'preview_pending')),
      )
    if (input === '/api/me') return Promise.resolve(fixture('me_pending'))
    throw new Error('Unexpected request')
  })
  await expect(
    session.queryClient.fetchQuery(session.authorizationOptions('opaque-281')),
  ).rejects.toBeDefined()
  await vi.waitFor(() => expect(session.getSnapshot().status).toBe('pending'))
  expect(session.getSnapshot().status).toBe('pending')
  expect(session.getSnapshot().user?.email).toBe('pending-shell@example.com')
  expect(
    session.queryClient.getQueryData(['personal', 'record']),
  ).toBeUndefined()
  expect(
    fetcher.mock.calls.filter(([path]) => path === '/api/me'),
  ).toHaveLength(2)
})

describe('public Account actions', () => {
  function actions(answers: Record<string, Fixture>, identity = 'me') {
    const bodies: Record<string, unknown> = {}
    const fetcher = vi.fn<typeof fetch>((input, init) => {
      const path = typeof input === 'string' ? input : ''
      if (path === '/api/auth/csrf') return Promise.resolve(fixture('csrf'))
      if (path === '/api/me') return Promise.resolve(fixture(identity))
      const answer = answers[path]
      if (!answer) throw new Error('Unexpected request ' + path)
      bodies[path] =
        typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
      return Promise.resolve(response(answer))
    })
    return {
      fetcher,
      bodies,
      session: createSession({ fetcher }),
    }
  }

  it('send exactly the submitted fields and return the server’s generic acknowledgement', async () => {
    const { session, bodies, fetcher } = actions({
      '/api/auth/register': getFixture(authorizationFixtures, 'register'),
      '/api/auth/email/verification': getFixture(
        resendFixtures,
        'verification_resend',
      ),
      '/api/auth/password/reset-request': getFixture(
        recoveryFixtures,
        'reset_request',
      ),
    })
    const registration = {
      display_name: 'New Operator',
      email: 'new@example.com',
      password: '  fifteen chars plus  ',
    }
    await expect(session.register(registration)).resolves.toMatch(
      /^If that address can be used/,
    )
    await expect(
      session.requestVerification('new@example.com'),
    ).resolves.toMatch(/verification link/)
    await expect(
      session.requestPasswordReset('new@example.com'),
    ).resolves.toMatch(/password reset link/)
    expect(bodies).toEqual({
      '/api/auth/register': registration,
      '/api/auth/email/verification': { email: 'new@example.com' },
      '/api/auth/password/reset-request': { email: 'new@example.com' },
    })
    for (const [path, init] of fetcher.mock.calls)
      if (path !== '/api/auth/csrf')
        expect(init).toMatchObject({
          method: 'POST',
          headers: { 'X-CSRF-Token': 'fixture-csrf-token' },
        })
  })

  it('end the Browser identity after a password reset or email change', async () => {
    for (const [path, act] of [
      [
        '/api/auth/password/reset',
        (session: Session) =>
          session.resetPassword('emailed-token', 'a new long password'),
      ],
      [
        '/api/auth/email/change-confirm',
        (session: Session) => session.confirmEmailChange('emailed-token'),
      ],
    ] as const) {
      const { session } = actions({
        [path]: { status: 204, body: null },
      })
      await session.resolveIdentity()
      session.queryClient.setQueryData(['personal', 'record'], 'private')
      const before = session.getSnapshot().generation
      await act(session)
      expect(session.getSnapshot()).toMatchObject({
        status: 'anonymous',
        user: null,
      })
      expect(session.getSnapshot().generation).toBeGreaterThan(before)
      expect(
        session.queryClient.getQueryData(['personal', 'record']),
      ).toBeUndefined()
    }
  })

  it('keep the identity and report an unusable link when redemption is refused', async () => {
    const { session } = actions({
      '/api/auth/password/reset': getFixture(
        recoveryFixtures,
        'reset_invalid_action',
      ),
    })
    await session.resolveIdentity()
    await expect(
      session.resetPassword('used-token', 'a new long password'),
    ).rejects.toMatchObject({ kind: 'invalid', code: 'invalid_action' })
    expect(session.getSnapshot().status).toBe('verified')
  })

  it('keeps the new identity when activation completes in a retired generation', async () => {
    const reply = response(getFixture(authorizationFixtures, 'verify'))
    const session = createSession({
      fetcher: (path) =>
        Promise.resolve(path === '/api/auth/csrf' ? fixture('csrf') : reply),
    })
    // Switch generations between decoding a successful response and
    // committing its effects, with no timing dependency.
    vi.spyOn(reply, 'ok', 'get').mockImplementation(() => {
      queueMicrotask(() => session.retire())
      return true
    })
    await expect(
      session.verifyEmail('emailed-token', 'a new long password'),
    ).rejects.toMatchObject({ kind: 'cancelled' })
    expect(session.getSnapshot().status).toBe('unknown')
  })

  it('retire pending data and require a fresh sign-in after activation', async () => {
    const { session, bodies } = actions(
      { '/api/auth/email/verify': getFixture(authorizationFixtures, 'verify') },
      'me_pending',
    )
    await session.resolveIdentity()
    expect(session.getSnapshot().status).toBe('pending')
    session.queryClient.setQueryData(['personal', 'record'], 'private')
    await session.verifyEmail('emailed-token', 'a new long password')
    expect(bodies).toEqual({
      '/api/auth/email/verify': {
        token: 'emailed-token',
        new_password: 'a new long password',
      },
    })
    expect(session.getSnapshot().status).toBe('anonymous')
    expect(
      session.queryClient.getQueryData(['personal', 'record']),
    ).toBeUndefined()
  })
})
