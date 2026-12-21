import { QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { z } from 'zod'
import { afterEach, expect, it, vi } from 'vitest'
import { Account } from './Account'
import { SessionProvider } from '../../app/runtime'
import { createSession } from '../../infrastructure/session'
import {
  accountFixtures,
  accountSessionsFixtures,
  billingFixtures,
  characterAssignmentFixtures,
  charactersFixtures,
  getFixture,
  response,
  sessionFixtures,
} from '../../../tests/fixtures'
import type { Fixture } from '../../../tests/fixtures'
import {
  charactersSchema,
  linkedDevicesSchema,
} from '../../infrastructure/schemas'

function inputValue(element: HTMLElement) {
  if (!(element instanceof HTMLInputElement))
    throw new Error('Expected an input element.')
  return element.value
}

afterEach(() => vi.unstubAllEnvs())

it('lets a pending Account confirm sign-out everywhere, keeps access on failure, and clears it on retry', async () => {
  let attempts = 0
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(
        response(getFixture(sessionFixtures, 'me_pending')),
      )
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/sessions')
      return Promise.resolve(
        response(getFixture(accountSessionsFixtures, 'sessions')),
      )
    if (path === '/api/me/sign-out-everywhere')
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
  const session = createSession({ fetcher })
  await session.resolveIdentity()
  const onSignedOut = vi.fn()
  const user = userEvent.setup()
  render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <Account
          session={session}
          identity={session.getSnapshot()}
          onSignedOut={onSignedOut}
        />
      </QueryClientProvider>
    </SessionProvider>,
  )

  await user.click(screen.getByText('Security', { selector: 'summary' }))
  await user.click(screen.getByRole('button', { name: 'Sign out everywhere' }))
  expect(fetcher).not.toHaveBeenCalledWith(
    '/api/me/sign-out-everywhere',
    expect.anything(),
  )
  const confirmation = screen.getByRole('form', {
    name: 'Confirm sign out everywhere',
  })
  expect(document.activeElement).toBe(confirmation)
  expect(confirmation.textContent).toContain('this browser')
  expect(confirmation.textContent).toContain('Plugin')
  expect(confirmation.textContent).toContain('password reset')
  expect(confirmation.textContent).toContain('email change')
  await user.click(within(confirmation).getByRole('button', { name: 'Cancel' }))
  expect(
    screen.queryByRole('form', { name: 'Confirm sign out everywhere' }),
  ).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Sign out everywhere' }))
  await user.click(
    screen.getByRole('button', { name: 'Confirm sign out everywhere' }),
  )
  await screen.findByRole('alert')
  expect(screen.getByRole('alert').textContent).toContain('could not confirm')
  expect(session.getSnapshot().status).toBe('pending')
  expect(onSignedOut).not.toHaveBeenCalled()
  await user.click(
    screen.getByRole('button', { name: 'Confirm sign out everywhere' }),
  )
  await vi.waitFor(() => expect(onSignedOut).toHaveBeenCalledOnce())
  expect(session.getSnapshot().status).toBe('anonymous')
})

it('changes identity inline and links to billing', async () => {
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/me/profile')
      return Promise.resolve(response(getFixture(sessionFixtures, 'login')))
    if (path === '/api/me/password') return Promise.resolve(new Response())
    throw new Error('Unexpected request')
  })
  const session = createSession({ fetcher })
  await session.resolveIdentity()
  const user = userEvent.setup()
  render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <Account session={session} identity={session.getSnapshot()} />
      </QueryClientProvider>
    </SessionProvider>,
  )

  await user.click(screen.getByText('Display name', { selector: 'summary' }))
  const name = screen.getByLabelText('Display name')
  await user.clear(name)
  await user.type(name, 'Renamed Operator')
  await user.click(screen.getByRole('button', { name: 'Save display name' }))
  expect(fetcher).toHaveBeenCalledWith(
    '/api/me/profile',
    expect.objectContaining({
      method: 'PUT',
      body: JSON.stringify({ display_name: 'Renamed Operator' }),
    }),
  )

  expect(
    screen.getByRole('link', { name: 'Manage billing' }).getAttribute('href'),
  ).toBe('/billing')
})

function renamedMe(displayName: string): Fixture {
  const me = getFixture(sessionFixtures, 'me')
  const body = z
    .object({ user: z.object({}).loose() })
    .loose()
    .parse(me.body)
  return {
    ...me,
    body: { ...body, user: { ...body.user, display_name: displayName } },
  }
}

it('follows a refreshed display name while pristine and keeps an intentional draft until the user chooses', async () => {
  let me = getFixture(sessionFixtures, 'me')
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me') return Promise.resolve(response(me))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/me/profile')
      return Promise.resolve(response(getFixture(sessionFixtures, 'login')))
    throw new Error('Unexpected request')
  })
  const session = createSession({ fetcher })
  await session.resolveIdentity()
  const generation = session.getSnapshot().generation
  const user = userEvent.setup()
  const view = (
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <Account session={session} identity={session.getSnapshot()} />
      </QueryClientProvider>
    </SessionProvider>
  )
  const { rerender } = render(view)
  const refresh = async (displayName: string) => {
    me = renamedMe(displayName)
    await act(() => session.resolveIdentity())
    expect(session.getSnapshot().generation).toBe(generation)
    rerender(
      <SessionProvider value={session}>
        <QueryClientProvider client={session.queryClient}>
          <Account session={session} identity={session.getSnapshot()} />
        </QueryClientProvider>
      </SessionProvider>,
    )
  }

  await user.click(screen.getByText('Display name', { selector: 'summary' }))
  const name = screen.getByLabelText('Display name')
  await refresh('Elsewhere Operator')
  expect(inputValue(name)).toBe('Elsewhere Operator')

  await user.clear(name)
  await user.type(name, 'My Draft')
  await refresh('Another Device Operator')
  expect(inputValue(name)).toBe('My Draft')
  const form = screen.getByLabelText('Account profile update form')
  expect(within(form).getByRole('status').textContent).toContain(
    'Another Device Operator',
  )
  await user.click(screen.getByRole('button', { name: 'Save display name' }))
  expect(within(form).getByRole('alert').textContent).toContain(
    'Keep your draft or use the updated name',
  )
  expect(fetcher).not.toHaveBeenCalledWith('/api/me/profile', expect.anything())

  await user.click(screen.getByRole('button', { name: 'Use updated name' }))
  expect(inputValue(name)).toBe('Another Device Operator')
  await refresh('Third Operator')
  expect(inputValue(name)).toBe('Third Operator')

  await user.type(name, ' Draft')
  await refresh('Fourth Operator')
  await user.click(screen.getByRole('button', { name: 'Keep my draft' }))
  expect(inputValue(name)).toBe('Third Operator Draft')
  expect(screen.queryByRole('button', { name: 'Keep my draft' })).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Save display name' }))
  await screen.findByText('Display name saved.')
  expect(fetcher).toHaveBeenCalledWith(
    '/api/me/profile',
    expect.objectContaining({
      body: JSON.stringify({ display_name: 'Third Operator Draft' }),
    }),
  )
})

it('lists named Browser, Plugin, and Linked-device access and confirms only its selected revocation', async () => {
  let sessions = getFixture(accountSessionsFixtures, 'sessions')
  let devices = getFixture(accountSessionsFixtures, 'devices')
  const fetcher = vi.fn<typeof fetch>((path, init) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/sessions') return Promise.resolve(response(sessions))
    if (path === '/api/devices') return Promise.resolve(response(devices))
    if (
      path === '/api/sessions/session-browser-other' &&
      init?.method === 'DELETE'
    ) {
      sessions = getFixture(
        accountSessionsFixtures,
        'sessions_after_session_revoke',
      )
      return Promise.resolve(
        response(getFixture(accountSessionsFixtures, 'session_revoked')),
      )
    }
    if (path === '/api/devices/device-laptop' && init?.method === 'DELETE') {
      devices = getFixture(
        accountSessionsFixtures,
        'devices_after_device_revoke',
      )
      sessions = getFixture(
        accountSessionsFixtures,
        'sessions_after_device_revoke',
      )
      return Promise.resolve(
        response(getFixture(accountSessionsFixtures, 'device_revoked')),
      )
    }
    throw new Error('Unexpected request')
  })
  const session = createSession({ fetcher })
  await session.resolveIdentity()
  const user = userEvent.setup()
  render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <Account session={session} identity={session.getSnapshot()} />
      </QueryClientProvider>
    </SessionProvider>,
  )

  await user.click(screen.getByText('Security', { selector: 'summary' }))
  await screen.findByText('This browser')
  expect(screen.getByText('Other browser')).toBeTruthy()
  expect(screen.getByText('Plugin session')).toBeTruthy()
  await user.click(
    screen.getByRole('button', { name: /Revoke Other browser, created/ }),
  )
  const sessionConfirmation = screen.getByLabelText(
    /Revoke Other browser, created .* confirmation/,
  )
  expect(document.activeElement).toBe(sessionConfirmation)
  expect(sessionConfirmation.textContent).toContain(
    'This ends access for that Browser session only.',
  )
  await user.click(
    within(sessionConfirmation).getByRole('button', {
      name: /Revoke Other browser, created/,
    }),
  )
  await vi.waitFor(() => expect(screen.queryByText('Other browser')).toBeNull())
  expect(document.activeElement).toBe(screen.getByText('Session revoked.'))
  expect(screen.getByText('This browser')).toBeTruthy()
  expect(screen.getByText('Plugin session')).toBeTruthy()

  await user.click(screen.getByText('Linked devices', { selector: 'summary' }))
  await screen.findAllByText('Laptop <img src=x onerror=alert(1)>')
  await user.click(
    screen.getByRole('button', {
      name: /Disconnect Laptop <img src=x onerror=alert\(1\)>, created/,
    }),
  )
  const deviceConfirmation = screen.getByLabelText(
    /Disconnect Laptop <img src=x onerror=alert\(1\)>, created .* confirmation/,
  )
  expect(document.activeElement).toBe(deviceConfirmation)
  expect(deviceConfirmation.textContent).toContain(
    'Reconnect this installation from RuneLite when you are ready.',
  )
  await user.click(
    within(deviceConfirmation).getByRole('button', {
      name: /Disconnect Laptop <img src=x onerror=alert\(1\)>, created/,
    }),
  )
  await screen.findByText(/Disconnected/)
  expect(document.activeElement).toBe(screen.getByText('Device disconnected.'))
  expect(screen.getByText('This browser')).toBeTruthy()
})

it.each([
  {
    hash: 'sessions',
    action: /Revoke Other browser, created/,
  },
  {
    hash: 'devices',
    action: /Disconnect Laptop <img src=x onerror=alert\(1\)>, created/,
  },
])(
  'focuses the $hash revocation error after a failed request',
  async ({ hash, action }) => {
    const fetcher = vi.fn<typeof fetch>((path, init) => {
      if (path === '/api/me')
        return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
      if (path === '/api/auth/csrf')
        return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
      if (path === '/api/sessions')
        return Promise.resolve(
          response(getFixture(accountSessionsFixtures, 'sessions')),
        )
      if (path === '/api/devices')
        return Promise.resolve(
          response(getFixture(accountSessionsFixtures, 'devices')),
        )
      if (
        path === '/api/sessions/session-browser-other' &&
        init?.method === 'DELETE'
      )
        return Promise.resolve(
          response(getFixture(accountSessionsFixtures, 'session_gone')),
        )
      if (path === '/api/devices/device-laptop' && init?.method === 'DELETE')
        return Promise.resolve(
          response(getFixture(accountSessionsFixtures, 'device_gone')),
        )
      throw new Error('Unexpected request')
    })
    const session = createSession({ fetcher })
    await session.resolveIdentity()
    const user = userEvent.setup()
    render(
      <SessionProvider value={session}>
        <QueryClientProvider client={session.queryClient}>
          <Account
            session={session}
            identity={session.getSnapshot()}
            hash={hash}
          />
        </QueryClientProvider>
      </SessionProvider>,
    )

    await user.click(await screen.findByRole('button', { name: action }))
    const confirmation = screen.getByRole('form', { name: /confirmation/ })
    expect(document.activeElement).toBe(confirmation)
    await user.click(within(confirmation).getByRole('button', { name: action }))
    const error = await within(confirmation).findByRole('alert')
    expect(error.textContent).toContain('Something went wrong. Try again.')
    expect(document.activeElement).toBe(error)
  },
)

it.each([
  {
    hash: 'sessions',
    target: /Revoke Other browser, created/,
    other: /Revoke Plugin session, created/,
    path: '/api/sessions/session-browser-other',
    refused: getFixture(accountSessionsFixtures, 'session_gone'),
    done: getFixture(accountSessionsFixtures, 'session_revoked'),
    success: 'Session revoked.',
  },
  {
    hash: 'devices',
    target: /Disconnect Laptop <img src=x onerror=alert\(1\)>, created/,
    other: /Disconnect Desktop, created/,
    path: '/api/devices/device-laptop',
    refused: getFixture(accountSessionsFixtures, 'device_gone'),
    done: getFixture(accountSessionsFixtures, 'device_revoked'),
    success: 'Device disconnected.',
  },
])(
  'keeps a deferred $hash revocation and its retry bound to the submitted row',
  async ({ hash, target, other, path, refused, done, success }) => {
    const laptop = getFixture(accountSessionsFixtures, 'devices')
    const listed = linkedDevicesSchema.parse(laptop.body).devices
    const devices = {
      ...laptop,
      body: {
        devices: [
          ...listed,
          ...listed.map((device) => ({
            ...device,
            id: 'device-desktop',
            name: 'Desktop',
          })),
        ],
      },
    }
    const deletes: string[] = []
    const replies: ((reply: Fixture) => void)[] = []
    const fetcher = vi.fn<typeof fetch>((path, init) => {
      if (path === '/api/me')
        return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
      if (path === '/api/auth/csrf')
        return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
      if (path === '/api/sessions')
        return Promise.resolve(
          response(getFixture(accountSessionsFixtures, 'sessions')),
        )
      if (path === '/api/devices') return Promise.resolve(response(devices))
      if (init?.method === 'DELETE' && typeof path === 'string') {
        deletes.push(path)
        return new Promise((resolve) =>
          replies.push((reply) => resolve(response(reply))),
        )
      }
      throw new Error('Unexpected request')
    })
    const session = createSession({ fetcher })
    await session.resolveIdentity()
    const user = userEvent.setup()
    render(
      <SessionProvider value={session}>
        <QueryClientProvider client={session.queryClient}>
          <Account
            session={session}
            identity={session.getSnapshot()}
            hash={hash}
          />
        </QueryClientProvider>
      </SessionProvider>,
    )

    await user.click(await screen.findByRole('button', { name: target }))
    const confirmation = screen.getByRole('form', { name: /confirmation/ })
    if (!(confirmation instanceof HTMLFormElement))
      throw new Error('Expected a confirmation form.')
    act(() => {
      confirmation.requestSubmit()
      confirmation.requestSubmit()
    })
    await vi.waitFor(() => expect(deletes).toEqual([path]))

    const otherRow = screen.getByRole('button', { name: other })
    expect(otherRow).toHaveProperty('disabled', true)
    await user.click(otherRow)
    expect(screen.getAllByRole('form', { name: /confirmation/ })).toEqual([
      confirmation,
    ])

    act(() => replies.shift()?.(refused))
    const error = await within(confirmation).findByRole('alert')
    expect(error.textContent).toContain('Something went wrong. Try again.')
    expect(document.activeElement).toBe(error)
    expect(screen.getAllByRole('alert')).toEqual([error])
    expect(screen.getByRole('button', { name: other })).toHaveProperty(
      'disabled',
      false,
    )

    await user.click(within(confirmation).getByRole('button', { name: target }))
    await vi.waitFor(() => expect(deletes).toEqual([path, path]))
    act(() => replies.shift()?.(done))
    const notice = await screen.findByText(success)
    expect(document.activeElement).toBe(notice)
    expect(screen.queryByRole('form', { name: /confirmation/ })).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
  },
)

it('distinguishes duplicate access rows, restores keyboard focus after cancellation', async () => {
  const sessions = {
    status: 200,
    body: {
      sessions: [
        {
          id: 'browser-alpha-abcdef',
          kind: 'browser',
          device_id: null,
          label: 'Browser',
          created_at_ms: 1_800_000_000_000,
          last_seen_at_ms: 1_800_000_600_000,
          expires_at_ms: 1_802_592_000_000,
          current: false,
        },
        {
          id: 'browser-beta-ghijkl',
          kind: 'browser',
          device_id: null,
          label: 'Browser',
          created_at_ms: 1_800_003_600_000,
          last_seen_at_ms: 1_800_004_200_000,
          expires_at_ms: 1_802_595_600_000,
          current: false,
        },
        {
          id: 'plugin-alpha-mnopqr',
          kind: 'plugin',
          device_id: 'device-alpha',
          label: 'Shared RuneLite',
          created_at_ms: 1_800_007_200_000,
          last_seen_at_ms: null,
          expires_at_ms: 1_802_599_200_000,
          current: false,
        },
        {
          id: 'plugin-beta-stuvwx',
          kind: 'plugin',
          device_id: 'device-beta',
          label: 'Shared RuneLite',
          created_at_ms: 1_800_010_800_000,
          last_seen_at_ms: null,
          expires_at_ms: 1_802_602_800_000,
          current: false,
        },
      ],
    },
  }
  const devices = {
    status: 200,
    body: {
      devices: [
        {
          id: 'device-alpha-abcdef',
          name: 'Shared RuneLite',
          created_at_ms: 1_800_000_000_000,
          last_seen_at_ms: 1_800_000_600_000,
          revoked_at_ms: null,
        },
        {
          id: 'device-beta-ghijkl',
          name: 'Shared RuneLite',
          created_at_ms: 1_800_003_600_000,
          last_seen_at_ms: 1_800_004_200_000,
          revoked_at_ms: 1_800_004_800_000,
        },
      ],
    },
  }
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/sessions') return Promise.resolve(response(sessions))
    if (path === '/api/devices') return Promise.resolve(response(devices))
    throw new Error('Unexpected request')
  })
  const session = createSession({ fetcher })
  await session.resolveIdentity()
  const user = userEvent.setup()
  render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <Account
          session={session}
          identity={session.getSnapshot()}
          hash="sessions"
        />
      </QueryClientProvider>
    </SessionProvider>,
  )

  const browserRows = within(
    await screen.findByRole('list', { name: 'Browser and Plugin sessions' }),
  ).getAllByRole('listitem')
  const firstBrowser = browserRows[0]
  if (!firstBrowser) throw new Error('Missing first Browser session.')
  expect(within(firstBrowser).getByRole('time').textContent).toBe(
    new Date('2027-01-15T08:10:00Z').toLocaleString(undefined, {
      dateStyle: 'medium',
      timeStyle: 'short',
    }),
  )
  const otherBrowsers = screen.getAllByRole('button', {
    name: /Revoke Other browser, created/,
  })
  expect(otherBrowsers).toHaveLength(2)
  expect(otherBrowsers[0]?.textContent).not.toBe(otherBrowsers[1]?.textContent)
  const plugins = screen.getAllByRole('button', {
    name: /Revoke Plugin session, created/,
  })
  expect(plugins).toHaveLength(2)
  otherBrowsers[0]?.focus()
  await user.keyboard('{Enter}')
  const browserConfirmation = screen.getByRole('form', {
    name: /Revoke Other browser, created/,
  })
  expect(document.activeElement).toBe(browserConfirmation)
  within(browserConfirmation).getByRole('button', { name: 'Cancel' }).focus()
  await user.keyboard('{Enter}')
  expect(document.activeElement?.textContent).toBe(
    otherBrowsers[0]?.textContent,
  )

  await user.click(screen.getByText('Linked devices', { selector: 'summary' }))
  const device = await screen.findByRole('button', {
    name: /Disconnect Shared RuneLite, created .*abcdef/,
  })
  device.focus()
  await user.keyboard('{Enter}')
  const deviceConfirmation = screen.getByRole('form', {
    name: /Disconnect Shared RuneLite, created .*abcdef/,
  })
  expect(document.activeElement).toBe(deviceConfirmation)
  within(deviceConfirmation).getByRole('button', { name: 'Cancel' }).focus()
  await user.keyboard('{Enter}')
  expect(document.activeElement?.textContent).toBe(device.textContent)
  const deviceList = screen.getByRole('list', { name: 'Linked devices' })
  const revokedDevice = within(deviceList).getAllByRole('listitem')[1]
  if (!revokedDevice) throw new Error('Missing revoked device.')
  expect(revokedDevice.textContent).toContain('ghijkl')
  expect(revokedDevice.textContent).toContain('Last used')
  expect(revokedDevice.textContent).toContain('Disconnected')
  expect(within(revokedDevice).getAllByRole('time')[0]?.textContent).toBe(
    new Date('2027-01-15T09:10:00Z').toLocaleString(undefined, {
      dateStyle: 'medium',
      timeStyle: 'short',
    }),
  )
})

it('shows a pending Account browser-zone timestamps without reading preferences', async () => {
  vi.stubEnv('TZ', 'America/New_York')
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(
        response(getFixture(sessionFixtures, 'me_pending')),
      )
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/sessions')
      return Promise.resolve(
        response(getFixture(accountSessionsFixtures, 'sessions')),
      )
    if (path === '/api/devices')
      return Promise.resolve(
        response(getFixture(accountSessionsFixtures, 'devices')),
      )
    throw new Error('Unexpected request')
  })
  const session = createSession({ fetcher })
  await session.resolveIdentity()
  const user = userEvent.setup()
  render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <Account
          session={session}
          identity={session.getSnapshot()}
          hash="sessions"
        />
      </QueryClientProvider>
    </SessionProvider>,
  )
  const browserRows = within(
    await screen.findByRole('list', { name: 'Browser and Plugin sessions' }),
  ).getAllByRole('listitem')
  const firstBrowser = browserRows[0]
  if (!firstBrowser) throw new Error('Missing first Browser session.')
  expect(within(firstBrowser).getByRole('time').textContent).toBe(
    'Jan 15, 2027, 6:10 AM',
  )
  await user.click(screen.getByText('Linked devices', { selector: 'summary' }))
  const pendingDevice = within(
    await screen.findByRole('list', { name: 'Linked devices' }),
  ).getByRole('listitem')
  expect(pendingDevice.textContent).toContain(
    'Device created Jan 15, 2027, 4:00 AM, ID ending laptop',
  )
  expect(pendingDevice.textContent).toContain('Last used Not yet used')
  expect(fetcher).not.toHaveBeenCalledWith('/api/preferences')
  expect(fetcher).not.toHaveBeenCalledWith(
    '/api/preferences',
    expect.anything(),
  )
  expect(document.body.textContent).not.toContain('Times shown')
})

it('clears submitted passwords and superseded success notices without discarding other form values', async () => {
  let emailAttempt = 0
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/me/profile')
      return Promise.resolve(
        response(getFixture(accountFixtures, 'profile_updated')),
      )
    if (path === '/api/me/email')
      return Promise.resolve(
        response(
          getFixture(
            accountFixtures,
            ++emailAttempt === 1 ? 'email_requested' : 'email_wrong_password',
          ),
        ),
      )
    if (path === '/api/me/password')
      return Promise.resolve(
        response(getFixture(accountFixtures, 'password_wrong_current')),
      )
    throw new Error('Unexpected request')
  })
  const session = createSession({ fetcher })
  await session.resolveIdentity()
  const user = userEvent.setup()
  render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <Account session={session} identity={session.getSnapshot()} />
      </QueryClientProvider>
    </SessionProvider>,
  )

  await user.click(screen.getByText('Display name', { selector: 'summary' }))
  const name = screen.getByLabelText('Display name')
  await user.clear(name)
  await user.type(name, 'Renamed Operator')
  await user.click(screen.getByRole('button', { name: 'Save display name' }))
  await screen.findByText('Display name saved.')
  await user.type(name, ' II')
  expect(screen.queryByText('Display name saved.')).toBeNull()
  await user.clear(name)
  await user.type(name, '   ')
  await user.click(screen.getByRole('button', { name: 'Save display name' }))
  await within(screen.getByLabelText('Account profile update form')).findByRole(
    'alert',
  )
  expect(screen.queryByText('Display name saved.')).toBeNull()

  await user.click(screen.getByText('Email address', { selector: 'summary' }))
  const email = screen.getByLabelText('Email address')
  const emailPassword = screen.getByLabelText('Current password for email')
  await user.clear(email)
  await user.type(email, 'new@example.com')
  await user.type(emailPassword, 'current password')
  await user.click(screen.getByRole('button', { name: 'Change email address' }))
  await screen.findByText(/confirmation link has been sent/)
  expect(inputValue(emailPassword)).toBe('')
  await user.clear(email)
  await user.type(email, 'rejected@example.com')
  expect(screen.queryByText(/confirmation link has been sent/)).toBeNull()
  await user.type(emailPassword, 'wrong password')
  await user.click(screen.getByRole('button', { name: 'Change email address' }))
  await within(screen.getByLabelText('Account email update form')).findByRole(
    'alert',
  )
  expect(inputValue(email)).toBe('rejected@example.com')
  expect(inputValue(emailPassword)).toBe('')
  expect(screen.queryByText(/confirmation link has been sent/)).toBeNull()

  await user.click(screen.getByText('Password', { selector: 'summary' }))
  expect(
    screen
      .getByRole('link', { name: 'Forgot your password?' })
      .getAttribute('href'),
  ).toBe('/forgot-password')
  const currentPassword = screen.getByLabelText('Current password')
  const newPassword = screen.getByLabelText('New password')
  await user.type(currentPassword, 'wrong password')
  await user.type(newPassword, 'a password long enough')
  await user.click(screen.getByRole('button', { name: 'Change password' }))
  await within(
    screen.getByLabelText('Account password update form'),
  ).findByRole('alert')
  expect(inputValue(currentPassword)).toBe('')
  expect(inputValue(newPassword)).toBe('')
})

function renderCharacters(
  characters: () => Response,
  me: 'me' | 'me_pending' = 'me',
  billing:
    'one_use' | 'paid_two_uses' | 'paid_unopened' | 'unopened' = 'one_use',
) {
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, me)))
    if (path === '/api/characters') return Promise.resolve(characters())
    if (path === '/api/billing')
      return Promise.resolve(response(getFixture(billingFixtures, billing)))
    throw new Error('Unexpected request')
  })
  const session = createSession({ fetcher })
  return {
    fetcher,
    session,
    async show() {
      await session.resolveIdentity()
      render(
        <SessionProvider value={session}>
          <QueryClientProvider client={session.queryClient}>
            <Account session={session} identity={session.getSnapshot()} />
          </QueryClientProvider>
        </SessionProvider>,
      )
    },
  }
}

it('lists every Character with its status, last-known membership and slot use', async () => {
  const view = renderCharacters(() =>
    response(getFixture(charactersFixtures, 'listed')),
  )
  await view.show()

  const list = await screen.findByRole('list', { name: 'Characters' })
  const [primary, inactive] = within(list).getAllByRole('listitem')
  if (!primary || !inactive) throw new Error('Expected two Characters.')
  expect(
    within(primary).getByRole('heading', { name: 'Zezima (Primary)' }),
  ).toBeTruthy()
  expect(primary.textContent).toContain('Active, using the free Character slot')
  expect(primary.textContent).toContain('Membership (last known): Member')
  expect(primary.textContent).toContain('observed')
  expect(
    within(inactive).getByRole('heading', { name: 'Unnamed character' }),
  ).toBeTruthy()
  expect(inactive.textContent).toContain(
    'Inactive, every Character slot is in use',
  )
  expect(inactive.textContent).toContain(
    'Membership (last known): Unknown. Not observed yet',
  )
  expect(inactive.textContent).not.toContain('(Primary)')
  expect(
    await screen.findAllByText(
      /Free tier: 1 of 100 recommendations used this week./,
    ),
  ).toHaveLength(2)
  expect(screen.getByText(/1 of 1 Character slot in use/)).toBeTruthy()
})

it('shows the Free allowance and its reset in Characters and billing', async () => {
  const view = renderCharacters(() =>
    response(getFixture(charactersFixtures, 'listed')),
  )
  await view.show()

  const characters = await screen.findByRole('region', { name: 'Characters' })
  const billing = screen.getByRole('region', { name: 'Plan and billing' })
  for (const section of [characters, billing]) {
    const shown = await within(section).findByText(
      /Free tier: 1 of 100 recommendations used this week\. Resets/,
    )
    expect(shown.querySelector('time')?.getAttribute('dateTime')).toBe(
      new Date(1787877802000).toISOString(),
    )
  }
})

it('shows the free-slot allowance in Characters and billing on a paid plan', async () => {
  const view = renderCharacters(
    () => response(getFixture(charactersFixtures, 'listed')),
    'me',
    'paid_two_uses',
  )
  await view.show()

  const characters = await screen.findByRole('region', { name: 'Characters' })
  const billing = screen.getByRole('region', { name: 'Plan and billing' })
  for (const section of [characters, billing]) {
    const shown = await within(section).findByText(
      /Paid plan\. Free slot: 2 of 100 recommendations used this week\. Resets/,
    )
    expect(shown.querySelector('time')?.getAttribute('dateTime')).toBe(
      new Date(1787877802000).toISOString(),
    )
    expect(shown.textContent).not.toContain('unlimited')
  }
})

it('explains the free-slot advice that opens an unopened paid Usage window', async () => {
  const view = renderCharacters(
    () => response(getFixture(charactersFixtures, 'listed')),
    'me',
    'paid_unopened',
  )
  await view.show()

  const billing = screen.getByRole('region', { name: 'Plan and billing' })
  const shown = await within(billing).findByText(
    'Paid plan. Free slot: 100 recommendations per week. The week starts when you first ask for advice on your free character. Only buy offers based on a recommendation count.',
  )
  expect(shown.textContent).toBe(
    'Paid plan. Free slot: 100 recommendations per week. The week starts when you first ask for advice on your free character. Only buy offers based on a recommendation count.',
  )
  expect(shown.querySelector('time')).toBeNull()
})

it('shows a slot reassignment deadline only when the Character has one', async () => {
  const listed = getFixture(charactersFixtures, 'listed')
  const body = z
    .looseObject({ characters: z.array(z.record(z.string(), z.unknown())) })
    .parse(listed.body)
  const characters = body.characters.map((value, index) =>
    index === 0
      ? {
          ...value,
          access_decision: {
            state: 'paid',
            reason: null,
            reassignment_deadline_ms: 1_800_086_400_000,
          },
          allowance: null,
          reassignment_deadline_ms: 1_800_086_400_000,
          slot_kind: 'purchased',
        }
      : value,
  )
  const view = renderCharacters(() =>
    response({ ...listed, body: { ...body, characters } }),
  )
  await view.show()

  const list = await screen.findByRole('list', { name: 'Characters' })
  const [first, second] = within(list).getAllByRole('listitem')
  expect(first?.textContent).toContain('Its slot can be reassigned after')
  expect(second?.textContent).not.toContain('can be reassigned')
})

it('shows Character times in the browser zone across a date boundary and a daylight-saving change', async () => {
  vi.stubEnv('TZ', 'America/New_York')
  const listed = getFixture(charactersFixtures, 'listed')
  const body = z
    .looseObject({ characters: z.array(z.record(z.string(), z.unknown())) })
    .parse(listed.body)
  const characters = body.characters.map((value, index) =>
    index === 0
      ? {
          ...value,
          access_decision: {
            state: 'paid',
            reason: null,
            reassignment_deadline_ms: Date.parse('2027-01-16T03:30:00Z'),
          },
          allowance: null,
          slot_kind: 'purchased',
          // 03:30Z is still the previous evening in New York.
          reassignment_deadline_ms: Date.parse('2027-01-16T03:30:00Z'),
          // One minute before and at the March 2027 spring-forward instant.
          linked_at_ms: Date.parse('2027-03-14T06:59:00Z'),
          membership_observed_at_ms: Date.parse('2027-03-14T07:00:00Z'),
        }
      : value,
  )
  const view = renderCharacters(() =>
    response({ ...listed, body: { ...body, characters } }),
  )
  await view.show()

  const list = await screen.findByRole('list', { name: 'Characters' })
  const [first] = within(list).getAllByRole('listitem')
  if (!first) throw new Error('Expected a Character.')
  expect(first.textContent).toContain(
    'Its slot can be reassigned after Jan 15, 2027, 10:30 PM',
  )
  expect(first.textContent).toContain('Linked Mar 14, 2027, 1:59 AM')
  expect(first.textContent).toContain('observed Mar 14, 2027, 3:00 AM')
  const characterSection = screen.getByRole('region', { name: 'Characters' })
  expect(
    (
      await within(characterSection).findByText(
        /Free tier: 1 of 100 recommendations used this week\. Resets/,
      )
    ).textContent,
  ).toContain('Resets Aug 21, 2026, 8:43 PM.')
  expect(characterSection.textContent).not.toContain('Times shown')
  expect(view.fetcher).not.toHaveBeenCalledWith(
    '/api/preferences',
    expect.anything(),
  )
})

it.each(['no_capacity', 'cooldown'] as const)(
  'shows a blocking purchased slot deadline for an Inactive Character with %s access',
  async (access) => {
    const listed = getFixture(charactersFixtures, 'listed')
    const body = z
      .looseObject({ characters: z.array(z.record(z.string(), z.unknown())) })
      .parse(listed.body)
    const characters = body.characters.map((value, index) =>
      index === 1
        ? {
            ...value,
            access,
            access_decision: {
              state: 'inactive',
              reason: access,
              reassignment_deadline_ms: 1_800_086_400_000,
            },
            reassignment_deadline_ms: 1_800_086_400_000,
          }
        : value,
    )
    const view = renderCharacters(() =>
      response({ ...listed, body: { ...body, characters } }),
    )
    await view.show()

    const list = await screen.findByRole('list', { name: 'Characters' })
    const [, inactive] = within(list).getAllByRole('listitem')
    expect(inactive?.textContent).toContain(
      'A purchased slot can be reassigned after',
    )
  },
)

it('tells an Account with no Characters how to connect through RuneLite', async () => {
  const view = renderCharacters(() =>
    response(getFixture(charactersFixtures, 'empty')),
  )
  await view.show()

  await screen.findByText(/No Characters are linked yet/)
  expect(screen.getByText(/In RuneLite, connect the flip Plugin/)).toBeTruthy()
  expect(screen.queryByRole('list', { name: 'Characters' })).toBeNull()
})

it('reports a failed Characters read and recovers on Retry', async () => {
  let attempts = 0
  const view = renderCharacters(() =>
    ++attempts === 1
      ? response({
          status: 403,
          body: { code: 'forbidden', detail: 'Not allowed.' },
        })
      : response(getFixture(charactersFixtures, 'listed')),
  )
  await view.show()

  const alert = await screen.findByRole('alert')
  expect(alert.textContent).toContain('Characters could not be refreshed.')
  await userEvent.click(within(alert).getByRole('button', { name: 'Retry' }))
  await screen.findByRole('list', { name: 'Characters' })
  expect(screen.queryByText(/could not be refreshed/)).toBeNull()
})

it('keeps the last Characters on screen, labelled stale, when a refresh fails', async () => {
  let attempts = 0
  const view = renderCharacters(() =>
    ++attempts === 1
      ? response(getFixture(charactersFixtures, 'listed'))
      : response({
          status: 403,
          body: { code: 'forbidden', detail: 'Not allowed.' },
        }),
  )
  await view.show()
  await screen.findByRole('list', { name: 'Characters' })

  await view.session.queryClient.refetchQueries({
    queryKey: ['personal'],
    type: 'active',
  })
  const alert = await screen.findByRole('alert')
  expect(alert.textContent).toContain('Last received')
  expect(screen.getByRole('list', { name: 'Characters' })).toBeTruthy()
})

it('does not request Characters for an Account that is not verified yet', async () => {
  const view = renderCharacters(
    () => response(getFixture(charactersFixtures, 'listed')),
    'me_pending',
  )
  await view.show()

  await screen.findByText(/Verify your email to see the Characters/)
  expect(view.fetcher).not.toHaveBeenCalledWith(
    '/api/characters',
    expect.anything(),
  )
})

// The Account's server for Character actions: the Characters list answers
// from lists in order, the last repeating (listed by default), and each
// change route answers its server-produced fixture.
function renderCharacterActions(
  answers: Record<string, string>,
  lists: Fixture[] = [getFixture(charactersFixtures, 'listed')],
) {
  let committed = false
  const fetcher = vi.fn<typeof fetch>((path, init) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/billing')
      return Promise.resolve(response(getFixture(billingFixtures, 'one_use')))
    const list =
      path === '/api/characters' &&
      (lists.length > 1 ? lists.shift() : lists[0])
    if (list) return Promise.resolve(response(list))
    const key = `${init?.method ?? 'GET'} ${typeof path === 'string' ? path : ''}`
    const name = answers[key]
    if (name) {
      committed = true
      return Promise.resolve(
        response(getFixture(characterAssignmentFixtures, name)),
      )
    }
    throw new Error('Unexpected request ' + key)
  })
  const session = createSession({ fetcher })
  return {
    fetcher,
    committed: () => committed,
    listReads: () =>
      fetcher.mock.calls.filter(([path]) => path === '/api/characters').length,
    async show() {
      await session.resolveIdentity()
      render(
        <SessionProvider value={session}>
          <QueryClientProvider client={session.queryClient}>
            <Account session={session} identity={session.getSnapshot()} />
          </QueryClientProvider>
        </SessionProvider>,
      )
      return screen.findByRole('list', { name: 'Characters' })
    },
  }
}

function sentBody(
  fetcher: ReturnType<typeof vi.fn<typeof fetch>>,
  path: string,
) {
  const call = fetcher.mock.calls.find(([called]) => called === path)
  return call?.[1]?.body
}

it('previews a free replacement before sending it, then sends the explicit choice and refreshes the list', async () => {
  const view = renderCharacterActions({
    'PUT /api/characters/character-alt/assignment': 'free-replaced',
  })
  const user = userEvent.setup()
  const list = await view.show()
  const [, inactive] = within(list).getAllByRole('listitem')
  if (!inactive) throw new Error('Expected two Characters.')

  await user.click(
    within(inactive).getByRole('button', {
      name: 'Replace Zezima with Unnamed character',
    }),
  )
  const preview = screen.getByRole('form', {
    name: 'Replace Zezima with Unnamed character confirmation',
  })
  expect(document.activeElement).toBe(preview)
  expect(preview.textContent).toContain(
    'Replace Zezima with Unnamed character on the free slot?',
  )
  expect(preview.textContent).toContain(
    'Zezima becomes Inactive and keeps its link and trade history.',
  )
  expect(preview.textContent).toContain('no cooldown')
  expect(view.committed()).toBe(false)
  const reads = view.listReads()

  await user.click(
    within(preview).getByRole('button', { name: 'Replace Zezima' }),
  )
  expect((await screen.findByRole('status')).textContent).toBe(
    'Unnamed character is active on the free slot, and Zezima is Inactive.',
  )
  expect(
    sentBody(view.fetcher, '/api/characters/character-alt/assignment'),
  ).toBe('{"choice":"free_replace","replaces":"character-main"}')
  expect(view.listReads()).toBeGreaterThan(reads)
  expect(screen.queryByRole('form', { name: /confirmation$/ })).toBeNull()
})

it('keeps the preview open with the failure when the change is refused, and restores focus on Cancel', async () => {
  const view = renderCharacterActions({
    'PUT /api/characters/character-alt/assignment': 'no-capacity',
  })
  const user = userEvent.setup()
  const list = await view.show()
  const [, inactive] = within(list).getAllByRole('listitem')
  if (!inactive) throw new Error('Expected two Characters.')
  const trigger = within(inactive).getByRole('button', {
    name: 'Replace Zezima with Unnamed character',
  })

  await user.click(trigger)
  const preview = screen.getByRole('form', {
    name: 'Replace Zezima with Unnamed character confirmation',
  })
  await user.click(
    within(preview).getByRole('button', { name: 'Replace Zezima' }),
  )
  expect((await within(preview).findByRole('alert')).textContent).toContain(
    'Every Character slot is in use now.',
  )
  expect(
    within(preview).getByRole('button', { name: 'Replace Zezima' }),
  ).toHaveProperty('disabled', false)

  await user.click(within(preview).getByRole('button', { name: 'Cancel' }))
  expect(document.activeElement?.textContent).toBe(
    'Replace Zezima with Unnamed character',
  )
})

it('reads the Characters again when a change is refused, so the rows offer what the server now allows', async () => {
  // This page last saw the free slot open; another tab has since put Zezima
  // back on it.
  const listed = getFixture(charactersFixtures, 'listed')
  const body = charactersSchema.parse(listed.body)
  const stale = {
    ...listed,
    body: {
      ...body,
      characters: body.characters.map((character) => ({
        ...character,
        access_decision: {
          state: 'inactive',
          reason: 'unassigned',
          reassignment_deadline_ms: null,
        },
        access: 'unassigned',
        allowance: null,
        slot_kind: null,
      })),
      slots: body.slots.map((slot) => ({
        ...slot,
        character_id: null,
        holder_label: null,
      })),
      slots_assigned: 0,
    },
  }
  const view = renderCharacterActions(
    { 'PUT /api/characters/character-alt/assignment': 'no-capacity' },
    [stale, listed],
  )
  const user = userEvent.setup()
  const list = await view.show()
  const [, inactive] = within(list).getAllByRole('listitem')
  if (!inactive) throw new Error('Expected two Characters.')
  expect(
    within(inactive).queryByRole('button', { name: /^Replace / }),
  ).toBeNull()

  await user.click(
    within(inactive).getByRole('button', {
      name: 'Assign Unnamed character a slot',
    }),
  )
  const preview = screen.getByRole('form', {
    name: 'Assign Unnamed character a slot confirmation',
  })
  await user.click(
    within(preview).getByRole('button', { name: 'Assign Unnamed character' }),
  )
  expect((await within(preview).findByRole('alert')).textContent).toContain(
    'Every Character slot is in use now.',
  )
  await user.click(within(preview).getByRole('button', { name: 'Cancel' }))

  const [, refreshed] = within(
    screen.getByRole('list', { name: 'Characters' }),
  ).getAllByRole('listitem')
  if (!refreshed) throw new Error('Expected two Characters.')
  expect(
    within(refreshed).getByRole('button', {
      name: 'Replace Zezima with Unnamed character',
    }),
  ).toBeTruthy()
  expect(
    within(refreshed).queryByRole('button', {
      name: 'Assign Unnamed character a slot',
    }),
  ).toBeNull()
  expect(view.listReads()).toBe(2)
})

it('asks for a fresh review when the free slot changed before the replacement committed', async () => {
  const view = renderCharacterActions({
    'PUT /api/characters/character-alt/assignment': 'free-slot-changed',
  })
  const user = userEvent.setup()
  const list = await view.show()
  const [, inactive] = within(list).getAllByRole('listitem')
  if (!inactive) throw new Error('Expected two Characters.')
  await user.click(
    within(inactive).getByRole('button', {
      name: 'Replace Zezima with Unnamed character',
    }),
  )
  const preview = screen.getByRole('form', {
    name: 'Replace Zezima with Unnamed character confirmation',
  })
  await user.click(
    within(preview).getByRole('button', { name: 'Replace Zezima' }),
  )
  expect((await within(preview).findByRole('alert')).textContent).toContain(
    'The free slot changed since you reviewed it.',
  )
})

it('chooses the Primary character and releases a Character, each after its preview', async () => {
  const view = renderCharacterActions({
    'PUT /api/me/primary-character': 'primary',
    'DELETE /api/characters/character-main/assignment': 'released',
  })
  const user = userEvent.setup()
  const list = await view.show()
  const [main, inactive] = within(list).getAllByRole('listitem')
  if (!main || !inactive) throw new Error('Expected two Characters.')
  expect(within(main).queryByRole('button', { name: /Primary$/ })).toBeNull()

  await user.click(
    within(inactive).getByRole('button', {
      name: 'Make Unnamed character Primary',
    }),
  )
  const primary = screen.getByRole('form', {
    name: 'Make Unnamed character Primary confirmation',
  })
  expect(primary.textContent).toContain('Zezima stops being Primary.')
  expect(primary.textContent).toContain('No Character slot changes')
  await user.click(
    within(primary).getByRole('button', {
      name: 'Make Unnamed character Primary',
    }),
  )
  expect((await screen.findByRole('status')).textContent).toBe(
    'Unnamed character is your Primary character and is still Inactive.',
  )
  expect(sentBody(view.fetcher, '/api/me/primary-character')).toBe(
    '{"character_id":"character-alt"}',
  )

  await user.click(within(main).getByRole('button', { name: 'Release Zezima' }))
  const release = screen.getByRole('form', {
    name: 'Release Zezima confirmation',
  })
  expect(release.textContent).toContain('its free slot opens')
  expect(release.textContent).toContain('will not assign it again')
  await user.click(
    within(release).getByRole('button', { name: 'Release Zezima' }),
  )
  expect((await screen.findByRole('status')).textContent).toBe(
    'Zezima was released and is Inactive.',
  )
  const released = view.fetcher.mock.calls.find(
    ([path]) => path === '/api/characters/character-main/assignment',
  )
  expect(released?.[1]?.method).toBe('DELETE')
  expect(released?.[1]?.body ?? null).toBeNull()
})
