import { useState } from 'react'
import { z } from 'zod'
import type { AccountSession } from '../../infrastructure/session'
import { returnSearch } from '../../infrastructure/navigation'
import { ActionLink, Button } from '../../ui/Button'
import { Field } from '../../ui/Field'
import { Notice } from '../../ui/Notice'
import { Page } from '../../ui/Page'
import {
  emailSchema,
  newPasswordSchema,
  passwordRule,
  useSubmission,
} from './submission'

const registrationSchema = z.object({
  display_name: z
    .string()
    .refine(
      (value) => !/\p{Cc}/u.test(value),
      'Display name must not contain control characters.',
    )
    .trim()
    .min(1, 'Enter a display name.')
    .refine(
      (value) => [...value].length <= 80,
      'Use at most 80 characters for your display name.',
    ),
  email: emailSchema,
  password: newPasswordSchema,
})
type Errors = { display_name?: string; email?: string; password?: string }

export function Register({
  session,
  returnTo,
  connecting,
}: {
  session: AccountSession
  returnTo: string | undefined
  connecting: boolean
}) {
  const [displayName, setDisplayName] = useState('')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [errors, setErrors] = useState<Errors>({})
  const {
    formRef,
    pending,
    failure,
    attempt,
    submit,
    invalid,
    outcome: sent,
  } = useSubmission<string>()
  const signIn = '/login' + returnSearch(returnTo)

  if (sent !== undefined)
    return (
      <Page
        title="Check your email"
        eyebrow={connecting ? 'CONNECT RUNELITE' : 'NEW ACCOUNT'}
      >
        <Notice tone="success" focusOnMount>
          {sent}
        </Notice>
        <p className="page-intro">
          Open the verification link in this browser to set your password, then
          sign in.
          {connecting &&
            ' Your RuneLite connection request will be waiting for your approval.'}
        </p>
        <div className="page-actions">
          <ActionLink href={signIn}>Go to sign in</ActionLink>
          <a href="/verify-email" className="text-action">
            Need a new link?
          </a>
        </div>
      </Page>
    )
  const summary =
    failure ||
    [errors.display_name, errors.email, errors.password]
      .filter(Boolean)
      .join(' ')
  return (
    <Page
      title="Create your Account"
      eyebrow={connecting ? 'CONNECT RUNELITE' : 'NEW ACCOUNT'}
    >
      <p className="page-intro">
        {connecting
          ? 'Create an Account to connect RuneLite. You will verify your email, then approve the connection.'
          : 'Your Account keeps your completed Flips and the RuneLite installations you connect.'}
      </p>
      <form
        ref={formRef}
        aria-label="Create your Account"
        noValidate
        className="form-panel"
        aria-busy={pending}
        onSubmit={(event) => {
          event.preventDefault()
          const result = registrationSchema.safeParse({
            display_name: displayName,
            email: email.trim(),
            password,
          })
          if (!result.success) {
            const fields = z.flattenError(result.error).fieldErrors
            setErrors({
              ...(fields.display_name?.[0]
                ? { display_name: fields.display_name[0] }
                : {}),
              ...(fields.email?.[0] ? { email: fields.email[0] } : {}),
              ...(fields.password?.[0] ? { password: fields.password[0] } : {}),
            })
            invalid()
            return
          }
          setErrors({})
          submit(async (signal) => {
            try {
              return await session.register(result.data, signal)
            } finally {
              if (!signal.aborted) setPassword('')
            }
          })
        }}
      >
        {summary && (
          <Notice key={attempt} tone="error" focusOnMount>
            {summary}
          </Notice>
        )}
        <Field
          label="Display name"
          name="display_name"
          autoComplete="nickname"
          required
          value={displayName}
          onChange={(event) => setDisplayName(event.target.value)}
          error={errors.display_name}
          readOnly={pending}
        />
        <Field
          label="Email address"
          type="email"
          name="email"
          autoComplete="email"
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
          autoComplete="new-password"
          required
          help={
            passwordRule +
            ' This password is for pending access. You’ll choose your Account password when you verify your email.'
          }
          value={password}
          onChange={(event) => setPassword(event.target.value)}
          error={errors.password}
          readOnly={pending}
        />
        <p className="field-help">
          By creating an Account, you agree to the{' '}
          <a href="/terms" target="_blank" rel="noopener noreferrer">
            Terms of Service
          </a>
          . Read the{' '}
          <a href="/privacy" target="_blank" rel="noopener noreferrer">
            Privacy Notice
          </a>{' '}
          to learn how we use your trades to improve recommendations.
        </p>
        <Button type="submit" pending={pending}>
          {pending ? 'Creating Account…' : 'Create Account'}
        </Button>
      </form>
      <p className="form-followup">
        Already have an Account? <a href={signIn}>Sign in</a>
      </p>
    </Page>
  )
}
