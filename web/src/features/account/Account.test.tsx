import { QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { Account } from './Account'
import { SessionProvider } from '../../app/runtime'
import { createSession } from '../../infrastructure/session'
import {
  getFixture,
  preferencesFixtures,
  response,
  sessionFixtures,
} from '../../../tests/fixtures'

it('changes identity inline and saves only the display timezone from the full preference document', async () => {
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/preferences')
      return Promise.resolve(
        response(getFixture(preferencesFixtures, 'preferences')),
      )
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

  await screen.findByLabelText('Display timezone')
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

  await user.click(
    screen.getByText('Display timezone', { selector: 'summary' }),
  )
  await user.clear(screen.getByLabelText('Display timezone'))
  await user.type(screen.getByLabelText('Display timezone'), 'Europe/London')
  await user.click(screen.getByRole('button', { name: 'Save timezone' }))
  const saved = fetcher.mock.calls.find(
    ([path, init]) => path === '/api/preferences' && init?.method === 'PUT',
  )?.[1]
  expect(saved).toMatchObject({
    body: JSON.stringify({
      default_horizon_minutes: 240,
      members: true,
      blacklist_ids: [4151],
      min_profit_per_slot: 1000,
      min_net_margin: 0.01,
      display: { theme: 'system', timezone: 'Europe/London' },
      notifications: { fills: true, sound: false },
      version: 3,
    }),
  })
  expect(
    screen
      .getByRole('button', { name: 'Manage billing' })
      .hasAttribute('disabled'),
  ).toBe(true)
  expect(
    screen
      .getByRole('button', { name: 'Cancel membership' })
      .hasAttribute('disabled'),
  ).toBe(true)
})
