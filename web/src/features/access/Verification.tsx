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
import { emailSchema, isUnusableLink, useSubmission } from './submission'

// Verification is redeemed by an explicit action: opening the page alone
// spends nothing, and the credential never leaves memory.
export function VerifyEmail({ session }: { session: AccountSession }) {
  const identity = useSyncExternalStore(session.subscribe, session.getSnapshot)
  const [token] = useState(() => emailedToken('/verify-email'))
  const [state, setState] = useState<
    'ready' | 'unusable' | 'verified-self' | 'verified-other'
  >(token ? 'ready' : 'unusable')
  const [authorization] = useState(pendingPluginContext)
  const { formRef, pending, failure, attempt, submit } = useSubmission()
  const connecting =
    authorization?.startsWith('/authorize?') ||
    authorization?.startsWith('/characters/confirm?') ||
    false
  if (state === 'verified-self' || state === 'verified-other') {
    const next = continuation(state === 'verified-self', authorization)
    return (
      <Page title="Email verified" eyebrow="ACCOUNT VERIFICATION">
        <Notice tone="success" focusOnMount>
          Your email address is verified.
        </Notice>
        <p className="page-intro">{next.detail}</p>
        <div className="page-actions">
          <ActionLink href={next.href} referrerPolicy="no-referrer">
            {next.label}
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
            Confirm this address to activate your Account
            {connecting ? ' and continue connecting RuneLite.' : '.'}
          </p>
          <form
            ref={formRef}
            aria-label="Verify your email"
            className="form-panel"
            aria-busy={pending}
            onSubmit={(event) => {
              event.preventDefault()
              if (!token) return
              submit(async (signal) => {
                try {
                  const verifiedCurrentAccount = await session.verifyEmail(
                    token,
                    signal,
                  )
                  spendEmailedToken()
                  setState(
                    verifiedCurrentAccount ? 'verified-self' : 'verified-other',
                  )
                } catch (error) {
                  if (isUnusableLink(error)) {
                    spendEmailedToken()
                    setState('unusable')
                    return
                  }
                  throw error
                }
              })
            }}
          >
            {failure && (
              <Notice key={attempt} tone="error" focusOnMount>
                {failure}
              </Notice>
            )}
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

function continuation(signedIn: boolean, authorization: string | null) {
  if (signedIn && authorization?.startsWith('/billing?purchase_context='))
    return {
      href: authorization,
      label: 'Continue to purchase',
      detail: 'Review your Character capacity and price before paying.',
    }
  if (signedIn && authorization?.startsWith('/characters/confirm?'))
    return {
      href: authorization,
      label: 'Continue to Character confirmation',
      detail: 'Confirm the Character the RuneLite Plugin found.',
    }
  if (signedIn && authorization)
    return {
      href: authorization,
      label: 'Continue to RuneLite connection',
      detail: 'Review the RuneLite connection request you started.',
    }
  if (signedIn)
    return {
      href: '/history',
      label: 'Continue to Analytics',
      detail: 'Your completed Flips appear in Analytics.',
    }
  return {
    href: '/login' + returnSearch(authorization),
    label: 'Continue to sign in',
    detail: authorization?.startsWith('/billing?purchase_context=')
      ? 'Sign in to continue your Character capacity purchase.'
      : authorization?.startsWith('/characters/confirm?')
        ? 'Sign in to confirm the Character the RuneLite Plugin found.'
        : authorization
          ? 'Sign in to review the RuneLite connection request you started.'
          : 'Sign in with your email address and password.',
  }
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
  const [sent, setSent] = useState('')
  const { formRef, pending, failure, attempt, submit, invalid } =
    useSubmission()
  if (sent)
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
        submit(async (signal) => {
          setSent(await session.requestVerification(result.data, signal))
        })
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
        Open the verification link sent to <strong>{email}</strong>, then return
        here.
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
