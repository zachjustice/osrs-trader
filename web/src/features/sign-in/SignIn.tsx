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
type Errors = { email?: string; password?: string }
// Credentials are checked (`authenticating`), then the signed-in Account is
// handed to navigation (`handoff`). The terminal `signed-in` and failed
// `stalled` presentations keep the session and offer only the continuation.
type Phase =
  | { step: 'editing'; errors: Errors; failure?: string }
  | { step: 'authenticating' }
  | { step: 'handoff'; continuation: boolean }
  | { step: 'signed-in' }
  | { step: 'stalled' }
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
  const [phase, setPhase] = useState<Phase>({ step: 'editing', errors: {} })
  const [attempt, setAttempt] = useState(0)
  const submitting = useRef(false)
  const lifetime = useRef<AbortController | null>(null)
  const formRef = useCallback((node: HTMLElement | null) => {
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
    const result = credentialsSchema.safeParse({
      email: email.trim(),
      password,
    })
    if (!result.success) {
      const fields = z.flattenError(result.error).fieldErrors
      setPhase({
        step: 'editing',
        errors: {
          ...(fields.email?.[0] ? { email: fields.email[0] } : {}),
          ...(fields.password?.[0] ? { password: fields.password[0] } : {}),
        },
      })
      return
    }
    submitting.current = true
    setPhase({ step: 'authenticating' })
    let authenticated = false
    try {
      const user = await session.signIn(result.data, signal)
      if (!user) throw new ApiError('unauthorized')
      authenticated = true
    } catch (error) {
      if (!signal.aborted)
        setPhase(
          error instanceof ApiError && error.kind === 'cancelled'
            ? { step: 'editing', errors: {} }
            : { step: 'editing', errors: {}, failure: safeMessage(error) },
        )
    } finally {
      if (!signal.aborted) setPassword('')
      submitting.current = false
    }
    if (authenticated) await handOff(signal)
  }

  // The Account is signed in from here on; a failed navigation is retried
  // without the credentials, which have already been cleared.
  async function handOff(signal: AbortSignal) {
    if (submitting.current || signal.aborted) return
    submitting.current = true
    setPhase((current) => ({
      step: 'handoff',
      continuation: current.step === 'stalled' || current.step === 'signed-in',
    }))
    try {
      await onSignedIn()
      if (!signal.aborted) setPhase({ step: 'signed-in' })
    } catch {
      if (!signal.aborted) {
        setAttempt((value) => value + 1)
        setPhase({ step: 'stalled' })
      }
    } finally {
      submitting.current = false
    }
  }

  const pending = phase.step === 'authenticating' || phase.step === 'handoff'
  const errors = phase.step === 'editing' ? phase.errors : {}
  const failure = phase.step === 'editing' ? (phase.failure ?? '') : ''
  const continuation =
    phase.step === 'stalled' ||
    phase.step === 'signed-in' ||
    (phase.step === 'handoff' && phase.continuation)
  if (continuation)
    return (
      <Page
        title="Sign in"
        eyebrow={connecting ? 'CONNECT RUNELITE' : 'YOUR FLIP ACCOUNT'}
      >
        <div ref={formRef} className="form-panel">
          <Notice
            key={attempt}
            tone={phase.step === 'stalled' ? 'error' : 'success'}
            focusOnMount
          >
            {phase.step === 'stalled'
              ? 'You’re signed in, but the next page couldn’t be opened. Continue to try again.'
              : 'You’re signed in. Continue if the next page does not open automatically.'}
          </Notice>
          <Button
            pending={pending}
            onClick={() => {
              const signal = lifetime.current?.signal
              if (signal)
                handOff(signal).catch(() => setPhase({ step: 'stalled' }))
            }}
          >
            {pending ? 'Continuing…' : 'Continue'}
          </Button>
        </div>
      </Page>
    )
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
            setPhase({
              step: 'editing',
              errors: {},
              failure: 'Sign-in could not be completed. Try again.',
            }),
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
