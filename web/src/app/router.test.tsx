import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { createAppRouter } from './router'
import { SessionProvider } from './runtime'
import { createSession } from '../infrastructure/session'
import {
  accountSessionsFixtures,
  getFixture,
  response,
  sessionFixtures,
} from '../../tests/fixtures'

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

it('sends a signed-out Plugin billing link through sign-in and keeps it as the return', async () => {
  const session = createSession({
    fetcher: () =>
      Promise.resolve(response(getFixture(sessionFixtures, 'me_anonymous'))),
  })
  const router = createAppRouter(session, {
    history: createMemoryHistory({
      initialEntries: ['/billing?purchase_context=plugin-context-344'],
    }),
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
  expect(router.state.location.search.return_to).toBe(
    '/billing?purchase_context=plugin-context-344',
  )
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

it('keeps a failed sign-out retryable without reviving the Account view', async () => {
  let logouts = 0
  const fetcher = vi.fn<typeof fetch>((input) => {
    if (input === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (input === '/api/auth/logout')
      return Promise.resolve(
        ++logouts === 1
          ? new Response(
              JSON.stringify({ code: 'internal_error', detail: 'unavailable' }),
              { status: 500 },
            )
          : response(getFixture(sessionFixtures, 'logout')),
      )
    return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
  })
  const session = createSession({ fetcher })
  const loadDocument = vi.fn<(path: string) => void>()
  const router = createAppRouter(session, {
    history: createMemoryHistory({ initialEntries: ['/account'] }),
    loadDocument,
  })
  render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </SessionProvider>,
  )
  await screen.findByRole('heading', { name: 'Account' })
  const user = userEvent.setup()
  const nav = screen.getByRole('navigation', { name: 'Main navigation' })
  await user.click(within(nav).getByRole('button', { name: 'Sign out' }))
  const retry = await screen.findByRole('button', { name: 'Retry sign-out' })
  screen.getByText(/could not confirm sign-out/)
  await act(async () => {
    window.dispatchEvent(new Event('focus'))
    await router.invalidate()
  })
  expect(within(nav).queryByRole('link', { name: 'Account' })).toBeNull()
  expect(screen.queryByRole('heading', { name: 'Account' })).toBeNull()
  expect(screen.getByRole('button', { name: 'Retry sign-out' })).toBe(retry)
  expect(loadDocument).not.toHaveBeenCalled()
  await user.click(retry)
  await vi.waitFor(() => expect(loadDocument).toHaveBeenCalledWith('/login'))
  screen.getByText('Signing out…')
})

async function renderHome(fixture: 'me' | 'me_anonymous') {
  const session = createSession({
    fetcher: () =>
      Promise.resolve(response(getFixture(sessionFixtures, fixture))),
  })
  const router = createAppRouter(session, {
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </SessionProvider>,
  )
  await screen.findByRole('heading', { level: 1, name: /good flip/ })
  return router
}

it('shows signed-out visitors Home with install, membership and help anchors and a sign-in link', async () => {
  await renderHome('me_anonymous')
  const nav = screen.getByRole('navigation', { name: 'Main navigation' })
  expect(
    within(nav).getByRole('link', { name: 'Install' }).getAttribute('href'),
  ).toBe('/#install')
  expect(
    within(nav).getByRole('link', { name: 'Membership' }).getAttribute('href'),
  ).toBe('/#pricing')
  expect(
    within(nav).getByRole('link', { name: 'Help' }).getAttribute('href'),
  ).toBe('/#help')
  expect(within(nav).getByRole('link', { name: 'Sign in' })).toBeTruthy()
  for (const id of ['install', 'pricing', 'help'])
    expect(document.getElementById(id)).toBeTruthy()
  expect(
    screen
      .getByRole('link', { name: 'See membership pricing' })
      .getAttribute('href'),
  ).toBe('#pricing')
})

it('keeps focus and scroll position for query-only and hash-only navigation', async () => {
  const scroll = vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  const router = await renderHome('me_anonymous')
  await act(async () => {})
  const focus = screen.getByRole('link', { name: 'See membership pricing' })
  focus.focus()
  scroll.mockClear()

  await act(() => router.navigate({ to: '/', search: { example: '1' } }))
  expect(document.activeElement).toBe(focus)
  expect(scroll).not.toHaveBeenCalledWith(0, 0)

  await act(() => router.navigate({ to: '/', hash: 'pricing' }))
  expect(document.activeElement).toBe(focus)
  expect(scroll).not.toHaveBeenCalledWith(0, 0)
})

it('shows signed-in Account holders Home with History and Account, never the retired workspace', async () => {
  await renderHome('me')
  const nav = screen.getByRole('navigation', { name: 'Main navigation' })
  expect(within(nav).getByRole('link', { name: 'Analytics' })).toBeTruthy()
  expect(within(nav).getByRole('link', { name: 'Account' })).toBeTruthy()
  expect(within(nav).queryByRole('link', { name: 'Sign in' })).toBeNull()
  for (const retired of [
    'Workspace',
    'Quotes',
    'Offers',
    'Top earners',
    'Settings',
  ])
    expect(screen.queryByRole('link', { name: retired })).toBeNull()
})

it('offers a purchase path with the published starting price', async () => {
  await renderHome('me_anonymous')
  const pricing = document.getElementById('pricing')
  if (!pricing) throw new Error('missing membership section')
  const section = within(pricing)
  expect(section.getByText(/100 free recommendations per week/)).toBeTruthy()
  expect(
    section.getByText(/Unlimited.*\$1 a month or \$10 a year/),
  ).toBeTruthy()
  expect(
    section
      .getByRole('link', { name: 'Choose membership' })
      .getAttribute('href'),
  ).toBe('/billing')
})

it('does not offer an install link without a confirmed distribution', async () => {
  await renderHome('me_anonymous')
  const install = document.getElementById('install')
  if (!install) throw new Error('missing install section')
  expect(within(install).queryAllByRole('link')).toHaveLength(0)
  expect(install.textContent).toContain('not listed on the RuneLite Plugin Hub')
})

async function renderAt(path: string, fixture: 'me' | 'me_anonymous') {
  const session = createSession({
    fetcher: () =>
      Promise.resolve(response(getFixture(sessionFixtures, fixture))),
  })
  const router = createAppRouter(session, {
    history: createMemoryHistory({ initialEntries: [path] }),
  })
  render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </SessionProvider>,
  )
  await screen.findByRole('heading', { level: 1 })
  return router
}

it.each([
  ['me_anonymous', ['Home', 'Sign in']],
  ['me', ['Home', 'Analytics', 'Account']],
] as const)(
  'gives an unknown address useful destinations (%s)',
  async (fixture, links) => {
    await renderAt('/no-such-page', fixture)
    expect(screen.getByRole('heading', { level: 1 }).textContent).toBe(
      'Page not found',
    )
    const suggested = screen.getByRole('navigation', {
      name: 'Suggested pages',
    })
    expect(
      within(suggested)
        .getAllByRole('link')
        .map((link) => link.textContent),
    ).toEqual(links)
  },
)

it('explains retired reactivation links without sending anything', async () => {
  await renderAt('/reactivate', 'me_anonymous')
  expect(screen.getByRole('heading', { level: 1 }).textContent).toBe(
    'Reactivation links are no longer used',
  )
  expect(
    within(screen.getByRole('main'))
      .getByRole('link', { name: 'Sign in' })
      .getAttribute('href'),
  ).toBe('/login')
  expect(
    screen
      .getByRole('link', { name: 'Reset your password' })
      .getAttribute('href'),
  ).toBe('/forgot-password')
})

it.each([
  ['/account/identity', 'profile'],
  ['/account/profile', 'profile'],
  ['/account/password', 'password'],
  ['/account/email', 'email'],
  ['/account/sessions', 'sessions'],
  ['/account/devices', 'devices'],
] as const)(
  'moves old Account bookmark %s to its matching section',
  async (path, hash) => {
    const session = createSession({
      fetcher: () =>
        Promise.resolve(response(getFixture(sessionFixtures, 'me'))),
    })
    const router = createAppRouter(session, {
      history: createMemoryHistory({ initialEntries: [path] }),
    })
    render(
      <SessionProvider value={session}>
        <QueryClientProvider client={session.queryClient}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </SessionProvider>,
    )
    await screen.findByRole('heading', { name: 'Account' })
    expect(router.state.location.pathname).toBe('/account')
    expect(router.state.location.hash).toBe(hash)
  },
)

it.each([
  ['/account/sessions', 'sessions'],
  ['/account/devices', 'devices'],
] as const)(
  'opens the old %s disclosure after client navigation from a mounted Account',
  async (path, hash) => {
    const session = createSession({
      fetcher: () =>
        Promise.resolve(response(getFixture(sessionFixtures, 'me'))),
    })
    const router = createAppRouter(session, {
      history: createMemoryHistory({ initialEntries: ['/account'] }),
    })
    render(
      <SessionProvider value={session}>
        <QueryClientProvider client={session.queryClient}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </SessionProvider>,
    )
    await screen.findByRole('heading', { name: 'Account' })
    await act(() => router.navigate({ to: path }))
    await vi.waitFor(() =>
      expect(router.state.location).toMatchObject({
        pathname: '/account',
        hash,
      }),
    )
    const disclosure = document.querySelector('#' + hash + ' details')
    if (!disclosure) throw new Error('Missing redirected disclosure.')
    expect(disclosure.getAttribute('open')).toBe('')
  },
)

it('opens only the anchored access disclosure when moving between old bookmarks and Account', async () => {
  const user = userEvent.setup()
  const session = createSession({
    fetcher: (input) => {
      const fixture =
        input === '/api/sessions'
          ? getFixture(accountSessionsFixtures, 'sessions')
          : input === '/api/devices'
            ? getFixture(accountSessionsFixtures, 'devices')
            : getFixture(sessionFixtures, 'me')
      return Promise.resolve(response(fixture))
    },
  })
  const router = createAppRouter(session, {
    history: createMemoryHistory({ initialEntries: ['/account'] }),
  })
  render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </SessionProvider>,
  )
  await screen.findByRole('heading', { name: 'Account' })
  const sessions = document.querySelector('#sessions details')
  const devices = document.querySelector('#devices details')
  if (!sessions || !devices) throw new Error('Missing access disclosures.')
  expect(sessions.hasAttribute('open')).toBe(false)
  expect(devices.hasAttribute('open')).toBe(false)

  await act(() => router.navigate({ to: '/account/sessions' }))
  await screen.findByText('This browser')
  expect(sessions.hasAttribute('open')).toBe(true)
  expect(devices.hasAttribute('open')).toBe(false)

  await act(() => router.navigate({ to: '/account/devices' }))
  await screen.findByRole('heading', {
    name: 'Laptop <img src=x onerror=alert(1)>',
  })
  expect(sessions.hasAttribute('open')).toBe(false)
  expect(devices.hasAttribute('open')).toBe(true)

  await act(() => router.navigate({ to: '/account' }))
  expect(sessions.hasAttribute('open')).toBe(false)
  expect(devices.hasAttribute('open')).toBe(false)

  await user.click(screen.getByText('Security', { selector: 'summary' }))
  expect(sessions.hasAttribute('open')).toBe(true)
  await act(() => router.navigate({ to: '/account/devices' }))
  expect(sessions.hasAttribute('open')).toBe(true)
  await act(() => router.navigate({ to: '/account' }))
  expect(sessions.hasAttribute('open')).toBe(true)
  expect(devices.hasAttribute('open')).toBe(false)
})

it('keeps a Plugin request named by sign-in across registration', async () => {
  window.localStorage.clear()
  await renderAt(
    '/login?return_to=%2Fauthorize%3Frequest_id%3Dopaque-274',
    'me_anonymous',
  )
  expect(screen.getByText('CONNECT RUNELITE')).toBeTruthy()
  expect(
    screen
      .getByRole('link', { name: 'Create an Account' })
      .getAttribute('href'),
  ).toBe('/register?return_to=%2Fauthorize%3Frequest_id%3Dopaque-274')
  expect(window.localStorage.getItem('flip.authorizationRequests')).toContain(
    'opaque-274',
  )
  window.localStorage.clear()
})

it('drops an unsafe return from registration and recovery links', async () => {
  await renderAt('/register?return_to=%2F%2Fattacker.example', 'me_anonymous')
  expect(
    within(screen.getByRole('main'))
      .getByRole('link', { name: 'Sign in' })
      .getAttribute('href'),
  ).toBe('/login')
})

it.each(['/login', '/register'] as const)(
  'updates RuneLite instructions when only %s search changes',
  async (path) => {
    window.localStorage.clear()
    const router = await renderAt(
      path + '?return_to=%2Fhistory',
      'me_anonymous',
    )
    expect(
      screen.getByText(
        path === '/register' ? 'NEW ACCOUNT' : 'YOUR FLIP ACCOUNT',
        { exact: true },
      ),
    ).toBeTruthy()
    await act(() =>
      router.navigate({
        to: path,
        search: { return_to: '/authorize?request_id=opaque-274' },
      }),
    )
    expect(screen.getByText('CONNECT RUNELITE', { exact: true })).toBeTruthy()
    window.localStorage.clear()
    await act(() =>
      router.navigate({ to: path, search: { return_to: '/history' } }),
    )
    expect(screen.queryByText('CONNECT RUNELITE', { exact: true })).toBeNull()
    window.localStorage.clear()
  },
)
