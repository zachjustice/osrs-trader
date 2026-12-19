import { useState, useSyncExternalStore } from 'react'
import { z } from 'zod'
import type { AccountSession } from '../../infrastructure/session'
import {
  emailedToken,
  pendingPluginContext,
  returnSearch,
  spendEmailedToken,
} from '../../infrastructure/navigation'
import { ActionLink, Button } from '../../ui/Button'
import { Field } from '../../ui/Field'
import { Notice } from '../../ui/Notice'
import { Page } from '../../ui/Page'
import {
  emailSchema,
  isUnusableLink,
  newPasswordSchema,
  passwordRule,
  useSubmission,
} from './submission'

// Verification is redeemed by an explicit action: opening the page alone
// spends nothing, and the credential never leaves memory.
export function VerifyEmail({ session }: { session: AccountSession }) {
  const identity = useSyncExternalStore(session.subscribe, session.getSnapshot)
  const [token] = useState(() => emailedToken('/verify-email'))
  const [authorization] = useState(pendingPluginContext)
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const { formRef, pending, failure, attempt, submit, invalid, outcome } =
    useSubmission<'unusable' | 'verified'>()
  const state = outcome ?? (token ? 'ready' : 'unusable')
  const connecting =
    authorization?.startsWith('/authorize?') ||
    authorization?.startsWith('/characters/confirm?') ||
    false
  if (state === 'verified') {
    return (
      <Page title="Email verified" eyebrow="ACCOUNT VERIFICATION">
        <Notice tone="success" focusOnMount>
          Your email is verified and your new password is set.
        </Notice>
        <p className="page-intro">{continuation(authorization)}</p>
        <div className="page-actions">
          <ActionLink
            href={'/login' + returnSearch(authorization)}
            referrerPolicy="no-referrer"
          >
            Continue to sign in
          </ActionLink>
        </div>
      </Page>
    )
  }
  return (
    <Page
      title="Verify your email"
      eyebrow={connecting ? 'CONNECT RUNELITE' : 'ACCOUNT VERIFICATION'}
    >
      {state === 'ready' ? (
        <>
          <p className="page-intro">
            Choose a password to activate your Account. This replaces the
            registration password and signs out all pending sessions.
          </p>
          <form
            ref={formRef}
            aria-label="Verify your email"
            noValidate
            className="form-panel"
            aria-busy={pending}
            onSubmit={(event) => {
              event.preventDefault()
              if (!token) return
              const result = newPasswordSchema.safeParse(password)
              if (!result.success) {
                setError(z.flattenError(result.error).formErrors[0] ?? '')
                invalid()
                return
              }
              setError('')
              submit(async (signal) => {
                try {
                  await session.verifyEmail(token, result.data, signal)
                  spendEmailedToken()
                  return 'verified'
                } catch (refusal) {
                  if (isUnusableLink(refusal)) {
                    spendEmailedToken()
                    return 'unusable'
                  }
                  throw refusal
                } finally {
                  if (!signal.aborted) setPassword('')
                }
              })
            }}
          >
            {(failure || error) && (
              <Notice key={attempt} tone="error" focusOnMount>
                {failure || error}
              </Notice>
            )}
            <Field
              label="New password"
              type="password"
              name="new_password"
              autoComplete="new-password"
              required
              help={passwordRule}
              value={password}
              onChange={(event) => setPassword(event.target.value)}
              error={error || undefined}
              readOnly={pending}
            />
            <Button type="submit" pending={pending}>
              {pending ? 'Verifying…' : 'Verify email'}
            </Button>
          </form>
        </>
      ) : (
        <Notice tone={token ? 'error' : 'info'} focusOnMount={!!token}>
          {token
            ? 'This verification link can’t be used. It may have expired, been replaced by a newer link or already been used.'
            : 'Open the verification link from your email in this browser. Links expire after 24 hours.'}
        </Notice>
      )}
      {state !== 'ready' && <ResendVerification session={session} />}
      {!identity.user && (
        <p className="form-followup">
          Already verified?{' '}
          <a href={'/login' + returnSearch(authorization)}>Sign in</a>
        </p>
      )}
    </Page>
  )
}

function continuation(authorization: string | null) {
  if (authorization?.startsWith('/billing?purchase_context='))
    return 'Sign in to continue your Character capacity purchase.'
  if (authorization?.startsWith('/characters/confirm?'))
    return 'Sign in to confirm the Character the RuneLite Plugin found.'
  if (authorization)
    return 'Sign in to review the RuneLite connection request you started.'
  return 'Sign in with your email address and new password.'
}

// The server answers every address alike, so the acknowledgement never says
// whether a message was sent.
export function ResendVerification({
  session,
  email: own,
}: {
  session: AccountSession
  email?: string | undefined
}) {
  const [email, setEmail] = useState('')
  const [error, setError] = useState('')
  const {
    formRef,
    pending,
    failure,
    attempt,
    submit,
    invalid,
    outcome: sent,
  } = useSubmission<string>()
  if (sent !== undefined)
    return (
      <Notice tone="success" focusOnMount>
        {sent}
      </Notice>
    )
  return (
    <form
      ref={formRef}
      aria-label="Send a new verification link"
      noValidate
      className="form-panel form-secondary"
      aria-busy={pending}
      onSubmit={(event) => {
        event.preventDefault()
        const result = emailSchema.safeParse(own ?? email.trim())
        if (!result.success) {
          setError(z.flattenError(result.error).formErrors[0] ?? '')
          invalid()
          return
        }
        setError('')
        submit((signal) => session.requestVerification(result.data, signal))
      }}
    >
      <h2>Need a new link?</h2>
      {(failure || error) && (
        <Notice key={attempt} tone="error" focusOnMount>
          {failure || error}
        </Notice>
      )}
      {own ? (
        <p className="field-help">
          A new link replaces earlier ones and is sent to {own}.
        </p>
      ) : (
        <Field
          label="Email address"
          type="email"
          name="email"
          autoComplete="email"
          required
          value={email}
          onChange={(event) => setEmail(event.target.value)}
          error={error || undefined}
          readOnly={pending}
        />
      )}
      <Button type="submit" variant="secondary" pending={pending}>
        {pending ? 'Sending…' : 'Send a new verification link'}
      </Button>
    </form>
  )
}

export function VerificationRequired({
  session,
  email,
  onCheck,
}: {
  session: AccountSession
  email: string
  onCheck: () => void
}) {
  return (
    <Page title="Verify your email" eyebrow="VERIFICATION REQUIRED">
      <Notice>
        Verify your email address before opening Analytics or connecting
        RuneLite. Account stays available while you wait.
      </Notice>
      <p className="page-intro">
        Open the verification link sent to <strong>{email}</strong> to set your
        password. Then sign in again.
      </p>
      <div className="page-actions">
        <Button onClick={onCheck}>I’ve verified my email</Button>
        <a href="/account" referrerPolicy="no-referrer" className="text-action">
          Go to Account
        </a>
      </div>
      <ResendVerification session={session} email={email} />
    </Page>
  )
}
