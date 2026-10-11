import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { createAppRouter } from './router'
import { SessionProvider } from './runtime'
import { createSession } from '../infrastructure/session'
import { getFixture, response, sessionFixtures } from '../../tests/fixtures'

it('routes anonymous Accounts to sign-in and refuses unsafe return destinations', async () => {
  const fetcher = vi.fn<typeof fetch>(() =>
    Promise.resolve(response(getFixture(sessionFixtures, 'me_anonymous'))),
  )
  const session = createSession({ fetcher })
  const router = createAppRouter(session, {
    history: createMemoryHistory({ initialEntries: ['/history'] }),
  })
  render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </SessionProvider>,
  )
  await screen.findByRole('heading', { name: 'Sign in' })
  expect(router.state.location.pathname).toBe('/login')
  await router.navigate({
    to: '/login',
    search: { return_to: '//attacker.example' },
  })
  expect(router.state.location.search.return_to).toBeUndefined()
})

it('retires the back/forward cached document and removes lifecycle listeners when unmounted', async () => {
  const session = createSession({
    fetcher: () => Promise.resolve(response(getFixture(sessionFixtures, 'me'))),
  })
  const router = createAppRouter(session, {
    history: createMemoryHistory({ initialEntries: ['/account'] }),
  })
  const mounted = render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </SessionProvider>,
  )
  await screen.findByRole('heading', { name: 'Account' })
  const first = session.capture()
  await act(() =>
    window.dispatchEvent(
      new PageTransitionEvent('pagehide', { persisted: true }),
    ),
  )
  expect(first.signal.aborted).toBe(true)
  expect(session.getSnapshot().user).toBeNull()
  expect(session.queryClient.getQueryCache().getAll()).toHaveLength(0)
  mounted.unmount()
  const retired = session.getSnapshot().generation
  await act(() =>
    window.dispatchEvent(
      new PageTransitionEvent('pagehide', { persisted: true }),
    ),
  )
  expect(session.getSnapshot().generation).toBe(retired)
})
