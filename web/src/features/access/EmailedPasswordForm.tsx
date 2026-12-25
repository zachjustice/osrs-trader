import { useState } from 'react'
import { z } from 'zod'
import { spendEmailedToken } from '../../infrastructure/navigation'
import { Button } from '../../ui/Button'
import { Field } from '../../ui/Field'
import { Notice } from '../../ui/Notice'
import {
  isUnusableLink,
  newPasswordSchema,
  passwordRule,
  useSubmission,
} from './submission'

export function useEmailedPassword() {
  return useSubmission<'unusable' | 'accepted'>()
}

export function EmailedPasswordForm({
  submission,
  redeem,
  action,
  busy,
}: {
  submission: ReturnType<typeof useEmailedPassword>
  redeem: (password: string, signal: AbortSignal) => Promise<void>
  action: string
  busy: string
}) {
  const { formRef, pending, failure, attempt, submit, invalid } = submission
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  return (
    <form
      ref={formRef}
      aria-label="Choose a new password"
      noValidate
      className="form-panel"
      aria-busy={pending}
      onSubmit={(event) => {
        event.preventDefault()
        const result = newPasswordSchema.safeParse(password)
        if (!result.success) {
          setError(z.flattenError(result.error).formErrors[0] ?? '')
          invalid()
          return
        }
        setError('')
        submit(async (signal) => {
          try {
            await redeem(result.data, signal)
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
        {pending ? busy : action}
      </Button>
    </form>
  )
}
