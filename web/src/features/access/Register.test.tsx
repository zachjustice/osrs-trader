import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { Register } from './Register'
import { createSession } from '../../infrastructure/session'
import {
  authorizationFixtures,
  getFixture,
  response,
  sessionFixtures,
} from '../../../tests/fixtures'

function server() {
  let release: (value: Response) => void = () => {
    throw new Error('Request did not start')
  }
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    return new Promise<Response>((resolve) => {
      release = resolve
    })
  })
  return {
    fetcher,
    session: createSession({ fetcher }),
    release: (value: Response) => release(value),
  }
}

it('checks every field before sending and focuses one announced summary', async () => {
  const { fetcher, session } = server()
  const user = userEvent.setup()
  render(<Register session={session} returnTo={undefined} connecting={false} />)
  await user.type(screen.getByLabelText('Email address'), 'not-an-address')
  await user.type(screen.getByLabelText('Password'), 'fourteen chars')
  await user.click(screen.getByRole('button', { name: 'Create Account' }))
  const summary = screen.getByRole('alert')
  expect(document.activeElement).toBe(summary)
  expect(summary.textContent).toContain('Enter a display name.')
  expect(summary.textContent).toContain('Enter a valid email address.')
  expect(summary.textContent).toContain('at least 15 characters')
  expect(screen.getByLabelText('Password').getAttribute('aria-invalid')).toBe(
    'true',
  )
  expect(fetcher).not.toHaveBeenCalled()
})

it('sends one registration, clears the password and continues to sign-in with the started journey', async () => {
  const { fetcher, session, release } = server()
  const user = userEvent.setup()
  render(
    <Register
      session={session}
      returnTo="/authorize?request_id=opaque-274"
      connecting
    />,
  )
  expect(screen.getByText('CONNECT RUNELITE')).toBeTruthy()
  await user.type(screen.getByLabelText('Display name'), 'New Operator')
  await user.type(screen.getByLabelText('Email address'), 'new@example.com')
  await user.type(screen.getByLabelText('Password'), 'a password long enough')
  await user.click(screen.getByRole('button', { name: 'Create Account' }))
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2))
  fireEvent.submit(screen.getByRole('form', { name: 'Create your Account' }))
  expect(fetcher).toHaveBeenCalledTimes(2)
  release(response(getFixture(authorizationFixtures, 'register')))
  await screen.findByRole('heading', { name: 'Check your email' })
  expect(screen.getByRole('status').textContent).toMatch(
    /^If that address can be used/,
  )
  expect(screen.queryByLabelText('Password')).toBeNull()
  expect(
    screen.getByRole('link', { name: 'Go to sign in' }).getAttribute('href'),
  ).toBe('/login?return_to=%2Fauthorize%3Frequest_id%3Dopaque-274')
})

it('keeps the form and clears only the password when the server refuses', async () => {
  const { session, release } = server()
  const user = userEvent.setup()
  render(<Register session={session} returnTo={undefined} connecting={false} />)
  await user.type(screen.getByLabelText('Display name'), 'New Operator')
  await user.type(screen.getByLabelText('Email address'), 'new@example.com')
  await user.type(screen.getByLabelText('Password'), 'a password long enough')
  await user.click(screen.getByRole('button', { name: 'Create Account' }))
  await vi.waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Creating Account…' }),
    ).toBeTruthy(),
  )
  release(
    new Response('{"code":"rate_limited","detail":"Too many attempts."}', {
      status: 429,
    }),
  )
  expect((await screen.findByRole('alert')).textContent).toBe(
    'Too many attempts. Wait a little, then try again.',
  )
  expect(document.activeElement).toBe(screen.getByRole('alert'))
  expect(screen.getByLabelText('Email address')).toHaveProperty(
    'value',
    'new@example.com',
  )
  expect(screen.getByLabelText('Password')).toHaveProperty('value', '')
})

it.each(['\tNew Operator', 'New Operator\t', 'New\u007fOperator'])(
  'identifies a control character in the raw display name %j',
  async (name) => {
    const { fetcher, session } = server()
    render(
      <Register session={session} returnTo={undefined} connecting={false} />,
    )
    fireEvent.change(screen.getByLabelText('Display name'), {
      target: { value: name },
    })
    await userEvent
      .setup()
      .click(screen.getByRole('button', { name: 'Create Account' }))
    expect(
      screen.getByLabelText('Display name').getAttribute('aria-invalid'),
    ).toBe('true')
    expect(screen.getByRole('alert').textContent).toContain(
      'control characters',
    )
    expect(fetcher).not.toHaveBeenCalled()
  },
)

it('submits a display name with 41 non-BMP characters', async () => {
  const { fetcher, session, release } = server()
  const name = '😀'.repeat(41)
  const user = userEvent.setup()
  render(<Register session={session} returnTo={undefined} connecting={false} />)
  const field = screen.getByLabelText('Display name')
  expect(field.hasAttribute('maxlength')).toBe(false)
  await user.type(field, name)
  await user.type(screen.getByLabelText('Email address'), 'new@example.com')
  await user.type(screen.getByLabelText('Password'), 'a password long enough')
  await user.click(screen.getByRole('button', { name: 'Create Account' }))
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2))
  const requestBody = fetcher.mock.calls[1]?.[1]?.body
  if (typeof requestBody !== 'string')
    throw new Error('Missing registration body')
  const parsed: unknown = JSON.parse(requestBody)
  expect(parsed).toMatchObject({ display_name: name })
  release(response(getFixture(authorizationFixtures, 'register')))
  await screen.findByRole('heading', { name: 'Check your email' })
})
