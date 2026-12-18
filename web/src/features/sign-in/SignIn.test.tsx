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
  expect(screen.queryByRole('button', { name: 'Continue' })).toBeNull()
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

function signedInServer() {
  return vi.fn<typeof fetch>((path) => {
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    return Promise.resolve(response(getFixture(sessionFixtures, 'login')))
  })
}
const logins = (fetcher: ReturnType<typeof signedInServer>) =>
  fetcher.mock.calls.filter(([path]) => path === '/api/auth/login').length

async function signIn() {
  const user = userEvent.setup()
  await user.type(screen.getByLabelText('Email address'), 'ledger@example.com')
  await user.type(screen.getByLabelText('Password', { exact: true }), 'secret')
  await user.click(screen.getByRole('button', { name: 'Sign in' }))
  return user
}

it('hands an authenticated session to navigation once', async () => {
  const fetcher = signedInServer()
  const completed = vi.fn()
  render(<SignIn session={createSession({ fetcher })} onSignedIn={completed} />)
  await signIn()
  await vi.waitFor(() => expect(completed).toHaveBeenCalledTimes(1))
  expect(logins(fetcher)).toBe(1)
  expect((await screen.findByRole('status')).textContent).toContain(
    'You’re signed in',
  )
  expect(screen.queryByRole('form', { name: 'Sign in' })).toBeNull()
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Continue' }))
  await vi.waitFor(() => expect(completed).toHaveBeenCalledTimes(2))
  expect(logins(fetcher)).toBe(1)
})

it('offers a continuation without resending credentials when navigation after sign-in is rejected', async () => {
  const fetcher = signedInServer()
  const session = createSession({ fetcher })
  const completed = vi
    .fn<() => Promise<void>>()
    .mockRejectedValueOnce(new Error('navigation failed'))
    .mockRejectedValueOnce(new Error('navigation failed again'))
    .mockResolvedValueOnce()
  render(<SignIn session={session} onSignedIn={completed} />)
  const user = await signIn()
  const notice = await screen.findByRole('alert')
  expect(notice.textContent).toContain('You’re signed in')
  expect(notice.textContent).not.toContain('Incorrect')
  expect(document.activeElement).toBe(notice)
  expect(session.getSnapshot().user).not.toBeNull()
  expect(screen.queryByLabelText('Password', { exact: true })).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Continue' }))
  await vi.waitFor(() => expect(completed).toHaveBeenCalledTimes(2))
  const repeated = await screen.findByRole('alert')
  expect(repeated).not.toBe(notice)
  expect(document.activeElement).toBe(repeated)
  await user.click(screen.getByRole('button', { name: 'Continue' }))
  await vi.waitFor(() => expect(completed).toHaveBeenCalledTimes(3))
  expect(logins(fetcher)).toBe(1)
})

it('settles nothing on a form unmounted during the navigation handoff', async () => {
  const fetcher = signedInServer()
  let reject: (error: Error) => void = () => {
    throw new Error('Handoff did not start')
  }
  const completed = vi.fn(
    () =>
      new Promise<void>((_, fail) => {
        reject = fail
      }),
  )
  const errors = vi.spyOn(console, 'error')
  const mounted = render(
    <SignIn session={createSession({ fetcher })} onSignedIn={completed} />,
  )
  await signIn()
  await vi.waitFor(() => expect(completed).toHaveBeenCalledTimes(1))
  expect(screen.getByRole('button', { name: /Signing in/ })).toBeTruthy()
  mounted.unmount()
  await act(async () => {
    reject(new Error('navigation failed'))
    await Promise.resolve()
  })
  expect(errors).not.toHaveBeenCalled()
  expect(logins(fetcher)).toBe(1)
  errors.mockRestore()
})
