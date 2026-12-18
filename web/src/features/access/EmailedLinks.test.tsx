import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, expect, it, vi } from 'vitest'
import { VerifyEmail } from './Verification'
import { ConfirmEmailChange, ForgotPassword, ResetPassword } from './Recovery'
import { createSession } from '../../infrastructure/session'
import { identitySchema } from '../../infrastructure/schemas'
import {
  rememberAuthorization,
  takeEmailedToken,
} from '../../infrastructure/navigation'
import {
  accountFixtures,
  authorizationFixtures,
  getFixture,
  recoveryFixtures,
  resendFixtures,
  response,
  sessionFixtures,
} from '../../../tests/fixtures'
import type { Fixture } from '../../../tests/fixtures'

const token = 'ZW1haWxlZC1saW5rLXRva2VuLWZvci1pc3N1ZS0yNzQtdGVzdHM'
function open(path: string, fragment = token) {
  window.history.replaceState(null, '', path + '#' + fragment)
  takeEmailedToken()
}
function server(answers: Record<string, Fixture>, identity = 'me_anonymous') {
  const sent: { path: string; body: unknown }[] = []
  const fetcher = vi.fn<typeof fetch>((input, init) => {
    const path = typeof input === 'string' ? input : ''
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/me') {
      if (identity === 'me_pending_verified') {
        const user = identitySchema.parse(
          getFixture(sessionFixtures, 'me_pending').body,
        ).user
        return Promise.resolve(
          response({
            status: 200,
            body: {
              auth_kind: 'browser',
              device_id: null,
              user: { ...user, status: 'active', email_verified: true },
            },
          }),
        )
      }
      return Promise.resolve(response(getFixture(sessionFixtures, identity)))
    }
    const answer = answers[path]
    if (!answer) throw new Error('Unexpected request ' + path)
    sent.push({
      path,
      body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined,
    })
    return Promise.resolve(response(answer))
  })
  return {
    sent,
    session: createSession({ fetcher }),
    become: (next: string) => {
      identity = next
    },
  }
}
beforeEach(() => window.localStorage.clear())

it('explains a reset request security failure without implying a signed-in session', async () => {
  const { session, sent } = server({
    '/api/auth/password/reset-request': getFixture(
      sessionFixtures,
      'csrf_rejected',
    ),
  })
  render(<ForgotPassword session={session} returnTo={undefined} />)
  const user = userEvent.setup()
  await user.type(screen.getByLabelText('Email address'), 'reset@example.com')
  await user.click(screen.getByRole('button', { name: 'Send reset link' }))
  expect((await screen.findByRole('alert')).textContent).toBe(
    'This request failed a security check. Reload the page and try again.',
  )
  expect(sent).toHaveLength(2)
  expect(screen.getByLabelText<HTMLInputElement>('Email address').value).toBe(
    'reset@example.com',
  )
  expect(
    screen
      .getByRole('button', { name: 'Send reset link' })
      .hasAttribute('disabled'),
  ).toBe(false)
})

it('replaces a sent reset request with its acknowledgement once', async () => {
  const { session, sent } = server({
    '/api/auth/password/reset-request': getFixture(
      recoveryFixtures,
      'reset_request',
    ),
  })
  render(<ForgotPassword session={session} returnTo={undefined} />)
  const user = userEvent.setup()
  await user.type(screen.getByLabelText('Email address'), 'reset@example.com')
  await user.click(screen.getByRole('button', { name: 'Send reset link' }))
  const acknowledgement = await screen.findByRole('status')
  expect(document.activeElement).toBe(acknowledgement)
  expect(screen.queryByRole('form', { name: 'Reset your password' })).toBeNull()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(sent).toEqual([
    {
      path: '/api/auth/password/reset-request',
      body: { email: 'reset@example.com' },
    },
  ])
})

it('verifies only when asked and resumes the pending Plugin request through sign-in', async () => {
  rememberAuthorization('opaque-274')
  open('/verify-email')
  const { sent, session } = server({
    '/api/auth/email/verify': getFixture(authorizationFixtures, 'verify'),
  })
  render(<VerifyEmail session={session} />)
  expect(window.location.hash).toBe('')
  expect(sent).toEqual([])
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Verify email' }))
  await screen.findByRole('heading', { name: 'Email verified' })
  expect(sent).toEqual([{ path: '/api/auth/email/verify', body: { token } }])
  expect(
    screen
      .getByRole('link', { name: 'Continue to sign in' })
      .getAttribute('href'),
  ).toBe('/login?return_to=%2Fauthorize%3Frequest_id%3Dopaque-274')
})

it('sends a signed-in Account straight back to the request it started', async () => {
  rememberAuthorization('opaque-274')
  open('/verify-email')
  const { session, become } = server(
    { '/api/auth/email/verify': getFixture(authorizationFixtures, 'verify') },
    'me_pending',
  )
  await session.resolveIdentity()
  render(<VerifyEmail session={session} />)
  become('me_pending_verified')
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Verify email' }))
  expect(
    (
      await screen.findByRole('link', {
        name: 'Continue to RuneLite connection',
      })
    ).getAttribute('href'),
  ).toBe('/authorize?request_id=opaque-274')
  expect(session.getSnapshot().status).toBe('verified')
})

it('sends a different signed-in Account through sign-in after redeeming a link', async () => {
  rememberAuthorization('opaque-274')
  open('/verify-email')
  const { session } = server(
    { '/api/auth/email/verify': getFixture(authorizationFixtures, 'verify') },
    'me',
  )
  await session.resolveIdentity()
  render(<VerifyEmail session={session} />)
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Verify email' }))
  expect(
    (
      await screen.findByRole('link', { name: 'Continue to sign in' })
    ).getAttribute('href'),
  ).toBe('/login?return_to=%2Fauthorize%3Frequest_id%3Dopaque-274')
  expect(session.getSnapshot().status).toBe('verified')
})

it('requires an address to resend when a signed-in Account opens an unusable link', async () => {
  open('/verify-email')
  const { sent, session } = server(
    {
      '/api/auth/email/verify': getFixture(
        recoveryFixtures,
        'reset_invalid_action',
      ),
      '/api/auth/email/verification': getFixture(
        resendFixtures,
        'verification_resend',
      ),
    },
    'me_pending',
  )
  await session.resolveIdentity()
  render(<VerifyEmail session={session} />)
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Verify email' }))
  await screen.findByRole('alert')
  expect(screen.getByLabelText('Email address')).toBeTruthy()
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Send a new verification link' }))
  expect(sent).toHaveLength(1)
  expect(screen.getAllByRole('alert').at(-1)?.textContent).toContain(
    'Enter a valid email address.',
  )
})

it('explains an unusable verification link and offers the generic resend', async () => {
  open('/verify-email')
  const { sent, session } = server({
    '/api/auth/email/verify': getFixture(
      recoveryFixtures,
      'reset_invalid_action',
    ),
    '/api/auth/email/verification': getFixture(
      resendFixtures,
      'verification_resend',
    ),
  })
  const user = userEvent.setup()
  render(<VerifyEmail session={session} />)
  await user.click(screen.getByRole('button', { name: 'Verify email' }))
  expect((await screen.findByRole('alert')).textContent).toContain(
    'can’t be used',
  )
  expect(screen.queryByRole('button', { name: 'Verify email' })).toBeNull()
  await user.type(screen.getByLabelText('Email address'), 'new@example.com')
  await user.click(
    screen.getByRole('button', { name: 'Send a new verification link' }),
  )
  expect((await screen.findByRole('status')).textContent).toMatch(
    /^If that address can be used/,
  )
  expect(sent.at(-1)).toEqual({
    path: '/api/auth/email/verification',
    body: { email: 'new@example.com' },
  })
})

it('reports a link without a usable credential without sending anything', () => {
  open('/reset-password', 'not a token')
  const { sent, session } = server({})
  render(<ResetPassword session={session} />)
  expect(screen.getByText(/Open the reset link from your email/)).toBeTruthy()
  expect(
    screen
      .getByRole('link', { name: 'Request a new reset link' })
      .getAttribute('href'),
  ).toBe('/forgot-password')
  expect(sent).toEqual([])
})

it('resets a password exactly as typed and ends the Browser identity', async () => {
  open('/reset-password')
  const { sent, session } = server(
    { '/api/auth/password/reset': getFixture(recoveryFixtures, 'reset') },
    'me',
  )
  await session.resolveIdentity()
  const user = userEvent.setup()
  render(<ResetPassword session={session} />)
  await user.type(screen.getByLabelText('New password'), 'too short')
  await user.click(screen.getByRole('button', { name: 'Change password' }))
  expect(document.activeElement).toBe(screen.getByRole('alert'))
  expect(sent).toEqual([])
  await user.clear(screen.getByLabelText('New password'))
  await user.type(
    screen.getByLabelText('New password'),
    '  spaces are kept too  ',
  )
  await user.click(screen.getByRole('button', { name: 'Change password' }))
  await screen.findByRole('heading', { name: 'Password changed' })
  expect(sent).toEqual([
    {
      path: '/api/auth/password/reset',
      body: { token, new_password: '  spaces are kept too  ' },
    },
  ])
  expect(session.getSnapshot().status).toBe('anonymous')
})

it('turns a refused reset link into a request for a new one', async () => {
  open('/reset-password')
  const { session } = server({
    '/api/auth/password/reset': getFixture(
      recoveryFixtures,
      'reset_invalid_action',
    ),
  })
  const user = userEvent.setup()
  render(<ResetPassword session={session} />)
  await user.type(
    screen.getByLabelText('New password'),
    'a password long enough',
  )
  await user.click(screen.getByRole('button', { name: 'Change password' }))
  expect((await screen.findByRole('alert')).textContent).toContain(
    'can’t be used',
  )
  expect(screen.queryByLabelText('New password')).toBeNull()
})

it('confirms an email change once and signs the browser out', async () => {
  open('/change-email/confirm')
  const { sent, session } = server(
    {
      '/api/auth/email/change-confirm': getFixture(
        accountFixtures,
        'email_change_confirmed',
      ),
    },
    'me',
  )
  await session.resolveIdentity()
  render(<ConfirmEmailChange session={session} />)
  expect(sent).toEqual([])
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Confirm new email' }))
  await screen.findByRole('heading', { name: 'Email address changed' })
  expect(sent).toEqual([
    { path: '/api/auth/email/change-confirm', body: { token } },
  ])
  expect(session.getSnapshot().status).toBe('anonymous')
})

it('explains a refused email change link and keeps the current identity', async () => {
  open('/change-email/confirm')
  const { session } = server(
    {
      '/api/auth/email/change-confirm': getFixture(
        accountFixtures,
        'email_change_invalid_action',
      ),
    },
    'me',
  )
  await session.resolveIdentity()
  render(<ConfirmEmailChange session={session} />)
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Confirm new email' }))
  expect((await screen.findByRole('alert')).textContent).toContain(
    'can’t be used',
  )
  expect(screen.getByRole('link', { name: 'Go to Account' })).toBeTruthy()
  expect(session.getSnapshot().status).toBe('verified')
})
