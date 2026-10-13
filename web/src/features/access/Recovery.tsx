import { useState } from 'react'
import { z } from 'zod'
import type { AccountSession } from '../../infrastructure/session'
import {
  emailedToken,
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

// Every syntactically valid address receives the server's one generic
// answer, so the page reveals nothing about which addresses hold an Account.
export function ForgotPassword({
  session,
  returnTo,
}: {
  session: AccountSession
  returnTo: string | undefined
}) {
  const [email, setEmail] = useState('')
  const [error, setError] = useState('')
  const [sent, setSent] = useState('')
  const { formRef, pending, failure, attempt, submit, invalid } =
    useSubmission()
  const signIn = '/login' + returnSearch(returnTo)
  return (
    <Page title="Reset your password" eyebrow="ACCOUNT RECOVERY">
      {sent ? (
        <>
          <Notice tone="success" focusOnMount>
            {sent}
          </Notice>
          <p className="page-intro">
            Open the link in this browser to choose a new password.
          </p>
        </>
      ) : (
        <>
          <p className="page-intro">
            Enter your Account’s email address and flip will send a reset link
            if it can.
          </p>
          <form
            ref={formRef}
            aria-label="Reset your password"
            noValidate
            className="form-panel"
            aria-busy={pending}
            onSubmit={(event) => {
              event.preventDefault()
              const result = emailSchema.safeParse(email.trim())
              if (!result.success) {
                setError(z.flattenError(result.error).formErrors[0] ?? '')
                invalid()
                return
              }
              setError('')
              submit(async (signal) => {
                setSent(await session.requestPasswordReset(result.data, signal))
              })
            }}
          >
            {(failure || error) && (
              <Notice key={attempt} tone="error" focusOnMount>
                {failure || error}
              </Notice>
            )}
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
            <Button type="submit" pending={pending}>
              {pending ? 'Sending…' : 'Send reset link'}
            </Button>
          </form>
        </>
      )}
      <p className="form-followup">
        Remembered it? <a href={signIn}>Back to sign in</a>
      </p>
    </Page>
  )
}

export function ResetPassword({ session }: { session: AccountSession }) {
  const [token] = useState(() => emailedToken('/reset-password'))
  const [state, setState] = useState<'ready' | 'unusable' | 'changed'>(
    token ? 'ready' : 'unusable',
  )
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const { formRef, pending, failure, attempt, submit, invalid } =
    useSubmission()
  if (state === 'changed')
    return (
      <Page title="Password changed" eyebrow="ACCOUNT RECOVERY">
        <Notice tone="success" focusOnMount>
          Your password was changed and every Browser session was signed out.
        </Notice>
        <p className="page-intro">Sign in with your new password.</p>
        <div className="page-actions">
          <ActionLink href="/login">Sign in</ActionLink>
        </div>
      </Page>
    )
  if (state === 'unusable')
    return (
      <Page title="Choose a new password" eyebrow="ACCOUNT RECOVERY">
        <Notice tone={token ? 'error' : 'info'} focusOnMount={!!token}>
          {token
            ? 'This reset link can’t be used. It may have expired, been replaced by a newer link or already been used.'
            : 'Open the reset link from your email in this browser. Links expire after 30 minutes.'}
        </Notice>
        <div className="page-actions">
          <ActionLink href="/forgot-password">
            Request a new reset link
          </ActionLink>
          <a href="/login" className="text-action">
            Back to sign in
          </a>
        </div>
      </Page>
    )
  return (
    <Page title="Choose a new password" eyebrow="ACCOUNT RECOVERY">
      <p className="page-intro">
        Changing your password signs out every Browser session for your Account.
      </p>
      <form
        ref={formRef}
        aria-label="Choose a new password"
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
              await session.resetPassword(token, result.data, signal)
              spendEmailedToken()
              setState('changed')
            } catch (refusal) {
              if (isUnusableLink(refusal)) {
                spendEmailedToken()
                setState('unusable')
                return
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
          {pending ? 'Changing password…' : 'Change password'}
        </Button>
      </form>
    </Page>
  )
}

export function ConfirmEmailChange({ session }: { session: AccountSession }) {
  const [token] = useState(() => emailedToken('/change-email/confirm'))
  const [state, setState] = useState<'ready' | 'unusable' | 'changed'>(
    token ? 'ready' : 'unusable',
  )
  const { formRef, pending, failure, attempt, submit } = useSubmission()
  if (state === 'changed')
    return (
      <Page title="Email address changed" eyebrow="ACCOUNT EMAIL">
        <Notice tone="success" focusOnMount>
          Your email address was changed and every Browser session was signed
          out.
        </Notice>
        <p className="page-intro">Sign in with your new address to continue.</p>
        <div className="page-actions">
          <ActionLink href="/login">Sign in</ActionLink>
        </div>
      </Page>
    )
  return (
    <Page title="Confirm your new email" eyebrow="ACCOUNT EMAIL">
      {state === 'unusable' ? (
        <>
          <Notice tone={token ? 'error' : 'info'} focusOnMount={!!token}>
            {token
              ? 'This confirmation link can’t be used. It may have expired, been replaced by a newer request or already been used.'
              : 'Open the confirmation link from the email sent to your new address.'}
          </Notice>
          <p className="page-intro">
            Request a new confirmation link from Account. Your current address
            stays in place until a link is confirmed.
          </p>
          <div className="page-actions">
            <a href="/account" className="text-action">
              Go to Account
            </a>
          </div>
        </>
      ) : (
        <>
          <p className="page-intro">
            Confirming makes this your sign-in address and signs out every
            Browser session for your Account.
          </p>
          <form
            ref={formRef}
            aria-label="Confirm your new email"
            className="form-panel"
            aria-busy={pending}
            onSubmit={(event) => {
              event.preventDefault()
              if (!token) return
              submit(async (signal) => {
                try {
                  await session.confirmEmailChange(token, signal)
                  spendEmailedToken()
                  setState('changed')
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
              {pending ? 'Confirming…' : 'Confirm new email'}
            </Button>
          </form>
        </>
      )}
    </Page>
  )
}
