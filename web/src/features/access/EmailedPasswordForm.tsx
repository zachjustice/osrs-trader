import { useState } from 'react'
import { z } from 'zod'
import type { AccountSession } from '../../infrastructure/session'
import {
  emailedToken,
  spendEmailedToken,
} from '../../infrastructure/navigation'
import { Button } from '../../ui/Button'
import { Field } from '../../ui/Field'
import { Notice } from '../../ui/Notice'
import {
  isUnusableLink,
  newPasswordSchema,
  passwordRule,
  useSubmission,
} from './submission'

export function useEmailedPassword(path: '/verify-email' | '/reset-password') {
  const [token] = useState(() => emailedToken(path))
  const submission = useSubmission<'unusable' | 'accepted'>()
  const state = submission.outcome ?? (token ? 'ready' : 'unusable')
  return { path, token, state, submission }
}

export function EmailedPasswordForm({
  action,
  session,
}: {
  action: ReturnType<typeof useEmailedPassword>
  session: AccountSession
}) {
  const { token, submission, path } = action
  const { formRef, pending, failure, attempt, submit, invalid } = submission
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const verify = path === '/verify-email'
  const busyLabel = verify ? 'Verifying…' : 'Changing password…'
  const buttonLabel = verify ? 'Verify email' : 'Change password'
  return (
    <form
      ref={formRef}
      aria-label={verify ? 'Verify your email' : 'Choose a new password'}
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
            if (verify) await session.verifyEmail(token, result.data, signal)
            else await session.resetPassword(token, result.data, signal)
            spendEmailedToken()
            return 'accepted'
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
        {pending ? busyLabel : buttonLabel}
      </Button>
    </form>
  )
}
