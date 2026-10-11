import { act, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { SignIn } from './SignIn'
import { createSession } from '../../infrastructure/session'
import { getFixture, response, sessionFixtures } from '../../../tests/fixtures'

it('validates fields, prevents duplicate submissions and focuses a safe error while retaining the email', async () => {
  const user = userEvent.setup()
  let release: (value: Response) => void = () => {
    throw new Error('Request did not start')
  }
  const fetcher = vi.fn<typeof fetch>(async (path) => {
    if (path === '/api/auth/csrf')
      return response(getFixture(sessionFixtures, 'csrf'))
    return new Promise<Response>((resolve) => {
      release = resolve
    })
  })
  const session = createSession({ fetcher })
  const completed = vi.fn()
  render(<SignIn session={session} onSignedIn={completed} />)
  await user.click(screen.getByRole('button', { name: 'Sign in' }))
  expect(screen.getByRole('alert').textContent).toContain(
    'Enter a valid email address',
  )
  expect(document.activeElement).toBe(screen.getByRole('alert'))
  expect(fetcher).not.toHaveBeenCalled()
  await user.type(screen.getByLabelText('Email address'), 'ledger@example.com')
  await user.type(screen.getByLabelText('Password', { exact: true }), 'wrong')
  await user.click(screen.getByRole('button', { name: 'Sign in' }))
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2))
  fireEvent.submit(screen.getByRole('form', { name: 'Sign in' }))
  expect(fetcher).toHaveBeenCalledTimes(2)
  expect(screen.getByRole('button', { name: 'Signing in…' })).toHaveProperty(
    'disabled',
    true,
  )
  release(response(getFixture(sessionFixtures, 'login_invalid')))
  await screen.findByText('Incorrect email or password.')
  expect(document.activeElement).toBe(screen.getByRole('alert'))
  expect(screen.getByLabelText('Email address')).toHaveProperty(
    'value',
    'ledger@example.com',
  )
  expect(screen.getByLabelText('Password', { exact: true })).toHaveProperty(
    'value',
    '',
  )
  expect(completed).not.toHaveBeenCalled()
})

it('cancels an unmounted credential form and ignores its delayed response', async () => {
  let release: (value: Response) => void = () => {
    throw new Error('Request did not start')
  }
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    return new Promise<Response>((resolve) => {
      release = resolve
    })
  })
  const session = createSession({ fetcher })
  const completed = vi.fn()
  const mounted = render(<SignIn session={session} onSignedIn={completed} />)
  await userEvent
    .setup()
    .type(screen.getByLabelText('Email address'), 'ledger@example.com')
  await userEvent
    .setup()
    .type(screen.getByLabelText('Password', { exact: true }), 'password')
  fireEvent.submit(screen.getByRole('form', { name: 'Sign in' }))
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2))
  const signal = fetcher.mock.lastCall?.[1]?.signal
  mounted.unmount()
  expect(signal?.aborted).toBe(true)
  await act(async () => {
    release(response(getFixture(sessionFixtures, 'login')))
    await Promise.resolve()
  })
  expect(completed).not.toHaveBeenCalled()
})
