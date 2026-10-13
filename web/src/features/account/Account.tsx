import { useQuery } from '@tanstack/react-query'
import { useCallback, useRef, useState } from 'react'
import { z } from 'zod'
import { safeMessage } from '../../infrastructure/api'
import type { AccountSession } from '../../infrastructure/session'
import { Button } from '../../ui/Button'
import { Field } from '../../ui/Field'
import { Notice } from '../../ui/Notice'
import { Page } from '../../ui/Page'

type Preferences = Awaited<ReturnType<AccountSession['updateDisplayTimezone']>>
type AccountIdentity = ReturnType<AccountSession['getSnapshot']>

const emailSchema = z
  .email('Enter a valid email address.')
  .max(254, 'Enter a valid email address.')
const newPasswordSchema = z
  .string()
  .refine(
    (value) => [...value].length >= 15,
    'Use at least 15 characters for your password.',
  )
  .refine(
    (value) => [...value].length <= 128,
    'Use at most 128 characters for your password.',
  )
const passwordRule =
  'Use 15 to 128 characters. Spaces count and are kept exactly as typed.'

function useSubmission() {
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState('')
  const [attempt, setAttempt] = useState(0)
  const submitting = useRef(false)
  const lifetime = useRef<AbortController | null>(null)
  const formRef = useCallback((node: HTMLElement | null) => {
    if (!node) return
    const controller = new AbortController()
    lifetime.current = controller
    return () => controller.abort()
  }, [])
  function fail(message: string) {
    setAttempt((value) => value + 1)
    setFailure(message)
  }
  function submit(action: (signal: AbortSignal) => Promise<void>) {
    const signal = lifetime.current?.signal
    if (submitting.current || !signal || signal.aborted) return
    submitting.current = true
    setPending(true)
    setFailure('')
    const settle = () => {
      submitting.current = false
      if (!signal.aborted) setPending(false)
    }
    action(signal).then(settle, (error: unknown) => {
      settle()
      if (!signal.aborted) fail(safeMessage(error))
    })
  }
  return { pending, failure, attempt, formRef, submit, fail }
}

function InlineSection({
  id,
  title,
  children,
}: {
  id: string
  title: string
  children: React.ReactNode
}) {
  return (
    <section id={id} className="account-section">
      <h2 id={id + '-title'}>{title}</h2>
      <details>
        <summary>{title}</summary>
        {children}
      </details>
    </section>
  )
}

function Failure({ failure, attempt }: { failure: string; attempt: number }) {
  return failure ? (
    <Notice key={attempt} tone="error" focusOnMount>
      {failure}
    </Notice>
  ) : null
}

function DisplayNameForm({
  session,
  displayName,
}: {
  session: AccountSession
  displayName: string
}) {
  const [name, setName] = useState(displayName)
  const [success, setSuccess] = useState('')
  const { formRef, pending, failure, attempt, submit, fail } = useSubmission()
  return (
    <form
      ref={formRef}
      className="inline-form"
      aria-label="Account profile update form"
      noValidate
      onSubmit={(event) => {
        event.preventDefault()
        setSuccess('')
        if (!name.trim()) {
          fail('Enter a display name.')
          return
        }
        submit(async (signal) => {
          await session.updateDisplayName(name, signal)
          setSuccess('Display name saved.')
        })
      }}
    >
      <Failure failure={failure} attempt={attempt} />
      {success && <Notice tone="success">{success}</Notice>}
      <Field
        label="Display name"
        name="display-name"
        autoComplete="nickname"
        value={name}
        onChange={(event) => {
          setName(event.target.value)
          setSuccess('')
        }}
        readOnly={pending}
        required
      />
      <Button type="submit" pending={pending}>
        {pending ? 'Saving…' : 'Save display name'}
      </Button>
    </form>
  )
}

function EmailForm({
  session,
  email,
}: {
  session: AccountSession
  email: string
}) {
  const [nextEmail, setNextEmail] = useState(email)
  const [password, setPassword] = useState('')
  const [success, setSuccess] = useState('')
  const { formRef, pending, failure, attempt, submit, fail } = useSubmission()
  return (
    <form
      ref={formRef}
      className="inline-form"
      aria-label="Account email update form"
      noValidate
      onSubmit={(event) => {
        event.preventDefault()
        setSuccess('')
        const result = emailSchema.safeParse(nextEmail.trim())
        if (!result.success) {
          fail(
            z.flattenError(result.error).formErrors[0] ??
              'Enter a valid email address.',
          )
          return
        }
        if (!password) {
          fail('Enter your current password.')
          return
        }
        submit(async (signal) => {
          try {
            setSuccess(
              await session.requestEmailChange(result.data, password, signal),
            )
          } finally {
            setPassword('')
          }
        })
      }}
    >
      <Failure failure={failure} attempt={attempt} />
      {success && <Notice tone="success">{success}</Notice>}
      <Field
        label="Email address"
        type="email"
        name="email"
        autoComplete="email"
        value={nextEmail}
        onChange={(event) => {
          setNextEmail(event.target.value)
          setSuccess('')
        }}
        readOnly={pending}
        required
      />
      <Field
        label="Current password for email"
        type="password"
        name="current-password-email"
        autoComplete="current-password"
        value={password}
        onChange={(event) => {
          setPassword(event.target.value)
          setSuccess('')
        }}
        readOnly={pending}
        required
      />
      <Button type="submit" pending={pending}>
        {pending ? 'Requesting…' : 'Change email address'}
      </Button>
    </form>
  )
}

function PasswordForm({ session }: { session: AccountSession }) {
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const { formRef, pending, failure, attempt, submit, fail } = useSubmission()
  return (
    <form
      ref={formRef}
      className="inline-form"
      aria-label="Account password update form"
      noValidate
      onSubmit={(event) => {
        event.preventDefault()
        if (!currentPassword) {
          fail('Enter your current password.')
          return
        }
        const result = newPasswordSchema.safeParse(newPassword)
        if (!result.success) {
          fail(
            z.flattenError(result.error).formErrors[0] ??
              'Enter a new password.',
          )
          return
        }
        submit(async (signal) => {
          try {
            await session.changePassword(currentPassword, result.data, signal)
          } finally {
            setCurrentPassword('')
            setNewPassword('')
          }
        })
      }}
    >
      <Failure failure={failure} attempt={attempt} />
      <Field
        label="Current password"
        type="password"
        name="current-password"
        autoComplete="current-password"
        value={currentPassword}
        onChange={(event) => setCurrentPassword(event.target.value)}
        readOnly={pending}
        required
      />
      <Field
        label="New password"
        type="password"
        name="new-password"
        autoComplete="new-password"
        help={passwordRule}
        value={newPassword}
        onChange={(event) => setNewPassword(event.target.value)}
        readOnly={pending}
        required
      />
      <p className="form-aside">
        <a href="/forgot-password">Forgot your password?</a>
      </p>
      <Button type="submit" pending={pending}>
        {pending ? 'Changing…' : 'Change password'}
      </Button>
    </form>
  )
}

function TimezoneForm({
  session,
  preferences,
}: {
  session: AccountSession
  preferences: Preferences
}) {
  const [draft, setDraft] = useState({
    version: preferences.version,
    timezone: preferences.display.timezone,
  })
  const timezone =
    draft.version === preferences.version
      ? draft.timezone
      : preferences.display.timezone
  const [success, setSuccess] = useState('')
  const { formRef, pending, failure, attempt, submit, fail } = useSubmission()
  return (
    <form
      ref={formRef}
      className="inline-form"
      aria-label="Account timezone update form"
      noValidate
      onSubmit={(event) => {
        event.preventDefault()
        setSuccess('')
        if (!timezone.trim()) {
          fail('Enter an IANA timezone, such as America/New_York.')
          return
        }
        submit(async (signal) => {
          await session.updateDisplayTimezone(preferences, timezone, signal)
          setSuccess('Display timezone saved.')
        })
      }}
    >
      <Failure failure={failure} attempt={attempt} />
      {success && <Notice tone="success">{success}</Notice>}
      <Field
        label="Display timezone"
        name="timezone"
        autoComplete="off"
        help="Use an IANA timezone, such as America/New_York. Personal timestamps use this timezone."
        value={timezone}
        onChange={(event) => {
          setDraft({
            version: preferences.version,
            timezone: event.target.value,
          })
          setSuccess('')
        }}
        readOnly={pending}
        required
      />
      <Button type="submit" pending={pending}>
        {pending ? 'Saving…' : 'Save timezone'}
      </Button>
    </form>
  )
}

function ResendVerification({
  session,
  email,
}: {
  session: AccountSession
  email: string
}) {
  const [sent, setSent] = useState('')
  const { formRef, pending, failure, attempt, submit } = useSubmission()
  return sent ? (
    <Notice tone="success" focusOnMount>
      {sent}
    </Notice>
  ) : (
    <form
      ref={formRef}
      className="inline-form"
      aria-label="Account verification form"
      onSubmit={(event) => {
        event.preventDefault()
        submit(async (signal) => {
          setSent(await session.requestVerification(email, signal))
        })
      }}
    >
      <Failure failure={failure} attempt={attempt} />
      <Button type="submit" variant="secondary" pending={pending}>
        {pending ? 'Sending…' : 'Send a new verification link'}
      </Button>
    </form>
  )
}

export function Account({
  session,
  identity,
}: {
  session: AccountSession
  identity: AccountIdentity
}) {
  const preferences = useQuery({
    ...session.preferencesOptions(),
    enabled: identity.status === 'verified',
  })
  const user = identity.user
  if (!user) return null
  return (
    <Page title="Account" eyebrow="YOUR FLIP ACCOUNT">
      <p className="page-intro">
        Manage your identity and how personal timestamps are displayed.
      </p>
      {identity.status === 'pending' && (
        <>
          <Notice>
            Verify your email to open History and set a display timezone. You
            can still update your name, email address and password here.
          </Notice>
          <ResendVerification session={session} email={user.email} />
        </>
      )}
      <div className="account-sections">
        <InlineSection id="profile" title="Display name">
          <DisplayNameForm session={session} displayName={user.display_name} />
        </InlineSection>
        <InlineSection id="email" title="Email address">
          <EmailForm key={user.email} session={session} email={user.email} />
        </InlineSection>
        <InlineSection id="password" title="Password">
          <PasswordForm session={session} />
        </InlineSection>
        <InlineSection id="timezone" title="Display timezone">
          {identity.status !== 'verified' ? (
            <p className="field-help">
              Verify your email before changing the timezone used for personal
              timestamps.
            </p>
          ) : preferences.isPending ? (
            <p role="status">Loading display timezone…</p>
          ) : preferences.data ? (
            <>
              {preferences.isError && (
                <Notice tone="error">
                  Display timezone could not be refreshed.{' '}
                  {safeMessage(preferences.error)} Last received{' '}
                  {new Date(preferences.dataUpdatedAt).toLocaleTimeString()}.{' '}
                  <Button
                    variant="secondary"
                    onClick={() => {
                      preferences.refetch().catch(() => {})
                    }}
                  >
                    Retry
                  </Button>
                </Notice>
              )}
              <TimezoneForm session={session} preferences={preferences.data} />
            </>
          ) : preferences.isError ? (
            <Notice tone="error">
              {safeMessage(preferences.error)}{' '}
              <Button
                variant="secondary"
                onClick={() => {
                  preferences.refetch().catch(() => {})
                }}
              >
                Retry
              </Button>
            </Notice>
          ) : null}
        </InlineSection>
        <section id="membership" className="account-section">
          <h2 id="membership-title">Membership</h2>
          <p className="field-help">
            Membership controls are not available yet.
          </p>
          <div className="page-actions">
            <Button disabled>Manage billing</Button>
            <Button disabled variant="secondary">
              Cancel membership
            </Button>
            <span className="coming-later">Coming later</span>
          </div>
        </section>
        <section id="trading-controls" className="account-section">
          <h2 id="trading-controls-title">Trading controls</h2>
          <p className="field-help">
            Trading controls belong in the RuneLite Plugin.
          </p>
        </section>
      </div>
    </Page>
  )
}
