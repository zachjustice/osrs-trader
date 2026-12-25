import { useRef, useState, useSyncExternalStore } from 'react'
import { z } from 'zod'
import type { AccountSession } from '../../infrastructure/session'
import {
  emailedToken,
  spendEmailedToken,
  pendingPluginContext,
  returnSearch,
} from '../../infrastructure/navigation'
import { ActionLink, Button } from '../../ui/Button'
import { Field } from '../../ui/Field'
import { Notice } from '../../ui/Notice'
import { Page } from '../../ui/Page'
import { safeMessage } from '../../infrastructure/api'
import { EmailedPasswordForm, useEmailedPassword } from './EmailedPasswordForm'
import {
  emailSchema,
  isUnusableLink,
  needsPassword,
  useSubmission,
} from './submission'

type Verification =
  | { step: 'missing' | 'checking' | 'password' | 'accepted' | 'unusable' }
  | { step: 'failed'; message: string }

export function VerifyEmail({ session }: { session: AccountSession }) {
  const identity = useSyncExternalStore(session.subscribe, session.getSnapshot)
  const [token] = useState(() => emailedToken('/verify-email'))
  const [opened, setState] = useState<Verification>({
    step: token ? 'checking' : 'missing',
  })
  const choice = useEmailedPassword()
  const state: Verification = choice.outcome ? { step: choice.outcome } : opened
  const started = useRef(false)

  function verify() {
    if (!token || started.current) return
    // React can attach the ref twice. A single-use link gets one request,
    // even if the first response is still in flight.
    started.current = true
    setState({ step: 'checking' })
    session.verifyEmail(token).then(
      () => {
        spendEmailedToken()
        setState({ step: 'accepted' })
      },
      (error: unknown) => {
        if (isUnusableLink(error)) {
          spendEmailedToken()
          setState({ step: 'unusable' })
        } else if (needsPassword(error)) {
          setState({ step: 'password' })
        } else {
          setState({ step: 'failed', message: safeMessage(error) })
        }
      },
    )
  }
  const [authorization] = useState(pendingPluginContext)
  const connecting =
    authorization?.startsWith('/authorize?') ||
    authorization?.startsWith('/characters/confirm?') ||
    false
  if (state.step === 'accepted') {
    return (
      <Page title="Email verified" eyebrow="ACCOUNT VERIFICATION">
        <Notice tone="success" focusOnMount>
          Your account is active.
        </Notice>
        <p className="page-intro">
          {continuation(authorization, choice.outcome === 'accepted')}
        </p>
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
      {state.step === 'checking' ? (
        <p
          ref={(node) => {
            if (node) verify()
          }}
          role="status"
        >
          Verifying your email…
        </p>
      ) : state.step === 'password' && token ? (
        <>
          <Notice focusOnMount>
            Choose a password to activate your account. It replaces any password
            entered at signup.
          </Notice>
          <EmailedPasswordForm
            submission={choice}
            redeem={(password, signal) =>
              session.verifyEmail(token, password, signal)
            }
            action="Activate account"
            busy="Activating…"
          />
        </>
      ) : state.step === 'failed' ? (
        <>
          <Notice tone="error" focusOnMount>
            {state.message}
          </Notice>
          <Button
            onClick={() => {
              started.current = false
              verify()
            }}
          >
            Try again
          </Button>
        </>
      ) : (
        <Notice tone={token ? 'error' : 'info'} focusOnMount={!!token}>
          {token
            ? 'This verification link can’t be used. It may have expired, been replaced by a newer link or already been used.'
            : 'Open the link in your email to activate your account. Links expire after 24 hours.'}
        </Notice>
      )}
      {(state.step === 'missing' || state.step === 'unusable') && (
        <ResendVerification session={session} />
      )}
      {state.step !== 'checking' && !identity.user && (
        <p className="form-followup">
          Already verified?{' '}
          <a href={'/login' + returnSearch(authorization)}>Sign in</a>
        </p>
      )}
    </Page>
  )
}

function continuation(authorization: string | null, chosen: boolean) {
  if (authorization?.startsWith('/billing?purchase_context='))
    return 'Sign in to continue your Character capacity purchase.'
  if (authorization?.startsWith('/characters/confirm?'))
    return 'Sign in to confirm the Character the RuneLite Plugin found.'
  if (authorization)
    return 'Sign in to review the RuneLite connection request you started.'
  return chosen
    ? 'Sign in with your email address and new password.'
    : 'Sign in with your email address and the password you chose at signup.'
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
      <>
        <Notice tone="success" focusOnMount>
          {sent}
        </Notice>
        {!own && (
          <p className="form-followup">
            Still no email? Check your spam folder or{' '}
            <a href="/register">sign up again</a>.
          </p>
        )}
      </>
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
      {!own && (
        <p className="field-help">
          Request a link from the browser you used to sign up. If you switched
          browsers or cleared cookies,{' '}
          <a className="text-action" href="/register">
            sign up again
          </a>
          .
        </p>
      )}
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
        Open the verification link sent to <strong>{email}</strong> to activate
        your account. Then sign in again.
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
