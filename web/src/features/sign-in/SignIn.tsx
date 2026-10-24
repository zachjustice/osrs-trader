import { useCallback, useRef, useState } from 'react'
import { z } from 'zod'
import type { AccountSession } from '../../infrastructure/session'
import { ApiError, safeMessage } from '../../infrastructure/api'
import { Button } from '../../ui/Button'
import { Field } from '../../ui/Field'
import { Notice } from '../../ui/Notice'
import { Page } from '../../ui/Page'

const credentialsSchema = z.object({
  email: z
    .email('Enter a valid email address.')
    .max(254, 'Enter a valid email address.'),
  password: z.string().min(1, 'Enter your password.'),
})
export function SignIn({
  session,
  onSignedIn,
  returnContext = '',
  connecting = false,
}: {
  session: AccountSession
  onSignedIn: () => Promise<void> | void
  returnContext?: string
  connecting?: boolean
}) {
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [pending, setPending] = useState(false)
  const [errors, setErrors] = useState<{ email?: string; password?: string }>(
    {},
  )
  const [failure, setFailure] = useState('')
  const [attempt, setAttempt] = useState(0)
  const submitting = useRef(false)
  const lifetime = useRef<AbortController | null>(null)
  const formRef = useCallback((node: HTMLFormElement | null) => {
    if (!node) return
    const controller = new AbortController()
    lifetime.current = controller
    return () => {
      controller.abort()
    }
  }, [])

  async function submit() {
    const signal = lifetime.current?.signal
    if (submitting.current || !signal || signal.aborted) return
    setAttempt((value) => value + 1)
    setFailure('')
    const result = credentialsSchema.safeParse({
      email: email.trim(),
      password,
    })
    if (!result.success) {
      const fields = z.flattenError(result.error).fieldErrors
      setErrors({
        ...(fields.email?.[0] ? { email: fields.email[0] } : {}),
        ...(fields.password?.[0] ? { password: fields.password[0] } : {}),
      })
      return
    }
    setErrors({})
    submitting.current = true
    setPending(true)
    try {
      const user = await session.signIn(result.data, signal)
      if (!user) throw new ApiError('unauthorized')
      setPassword('')
      await onSignedIn()
    } catch (error) {
      if (
        !signal.aborted &&
        !(error instanceof ApiError && error.kind === 'cancelled')
      )
        setFailure(safeMessage(error))
    } finally {
      if (!signal.aborted) {
        setPassword('')
        setPending(false)
      }
      submitting.current = false
    }
  }
  return (
    <Page
      title="Sign in"
      eyebrow={connecting ? 'CONNECT RUNELITE' : 'YOUR FLIP ACCOUNT'}
    >
      <p className="page-intro">
        {connecting
          ? 'Sign in to review the RuneLite connection request you started. Nothing is connected until you approve it.'
          : 'Welcome back. Your Grand Exchange history starts here.'}
      </p>
      <form
        ref={formRef}
        aria-label="Sign in"
        noValidate
        onSubmit={(event) => {
          event.preventDefault()
          submit().catch(() =>
            setFailure('Sign-in could not be completed. Try again.'),
          )
        }}
        className="form-panel"
        aria-busy={pending}
      >
        {(failure || errors.email || errors.password) && (
          <Notice key={attempt} tone="error" focusOnMount>
            {failure ||
              [errors.email, errors.password].filter(Boolean).join(' ')}
          </Notice>
        )}
        <Field
          label="Email address"
          type="email"
          name="email"
          autoComplete="username"
          required
          value={email}
          onChange={(event) => setEmail(event.target.value)}
          error={errors.email}
          readOnly={pending}
        />
        <Field
          label="Password"
          type="password"
          name="password"
          autoComplete="current-password"
          required
          value={password}
          onChange={(event) => setPassword(event.target.value)}
          error={errors.password}
          readOnly={pending}
        />
        <p className="form-aside">
          <a href={'/forgot-password' + returnContext}>Forgot your password?</a>
        </p>
        <Button type="submit" pending={pending}>
          {pending ? 'Signing in…' : 'Sign in'}
        </Button>
        <p className="field-help">
          Passwords are cleared after each sign-in attempt.
        </p>
      </form>
      <p className="form-followup">
        New to flip? <a href={'/register' + returnContext}>Create an Account</a>
      </p>
      <p className="form-followup">
        Can’t sign in? <a href="/#help">Get help</a>
      </p>
    </Page>
  )
}
