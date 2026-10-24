import { useQuery } from '@tanstack/react-query'
import { useCallback, useRef, useState } from 'react'
import { z } from 'zod'
import { ApiError, safeMessage } from '../../infrastructure/api'
import type { AccountSession } from '../../infrastructure/session'
import { Button } from '../../ui/Button'
import { Field } from '../../ui/Field'
import { Notice } from '../../ui/Notice'
import { Page } from '../../ui/Page'
import { characterActions } from './characterActions'
import type { CharacterAction } from './characterActions'

type Preferences = Awaited<ReturnType<AccountSession['updateDisplayTimezone']>>
type AccountIdentity = ReturnType<AccountSession['getSnapshot']>
type ManagedSession = Awaited<
  ReturnType<
    NonNullable<ReturnType<AccountSession['sessionsOptions']>['queryFn']>
  >
>['sessions'][number]
type LinkedDevice = Awaited<
  ReturnType<
    NonNullable<ReturnType<AccountSession['devicesOptions']>['queryFn']>
  >
>['devices'][number]

type Billing = Awaited<
  ReturnType<
    NonNullable<ReturnType<AccountSession['billingOptions']>['queryFn']>
  >
>

type AccountCharacter = Awaited<
  ReturnType<
    NonNullable<ReturnType<AccountSession['charactersOptions']>['queryFn']>
  >
>['characters'][number]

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
  initiallyOpen = false,
  onToggle,
}: {
  id: string
  title: string
  children: React.ReactNode
  initiallyOpen?: boolean
  onToggle?: (open: boolean) => void
}) {
  return (
    <section id={id} className="account-section">
      <h2 id={id + '-title'}>{title}</h2>
      <details
        open={initiallyOpen}
        onToggle={(event) => {
          const open = event.currentTarget.open
          if (open !== initiallyOpen) onToggle?.(open)
        }}
      >
        <summary>{title}</summary>
        {children}
      </details>
    </section>
  )
}

function timestamp(ms: number | null, timezone?: string) {
  if (ms === null) return 'Not yet used'
  return new Intl.DateTimeFormat(undefined, {
    dateStyle: 'medium',
    timeStyle: 'short',
    timeZone: timezone,
  }).format(new Date(ms))
}

function accessIdentifier(createdAt: number, id: string, timezone?: string) {
  return `created ${timestamp(createdAt, timezone)}, ID ending ${id.slice(-6)}`
}

type Revocation = {
  id: string
  target: string
  confirmation: string
  action: string
  consequence: string
  revoke: () => Promise<void>
}

function focusConfirmation(node: HTMLFormElement | null) {
  node?.focus()
}

function RevocationConfirmation({
  value,
  pending,
  failure,
  focusRef,
  onCancel,
  onConfirm,
}: {
  value: Revocation
  pending: boolean
  failure: string
  focusRef: (node: HTMLFormElement | null) => void
  onCancel: () => void
  onConfirm: () => void
}) {
  return (
    <form
      ref={focusRef}
      className="account-form"
      aria-label={value.confirmation}
      tabIndex={-1}
      onSubmit={(event) => {
        event.preventDefault()
        onConfirm()
      }}
    >
      {failure && (
        <Notice tone="error" focusOnMount>
          {failure}
        </Notice>
      )}
      <p>
        <strong>{value.target}</strong>
      </p>
      <p className="field-help">{value.consequence}</p>
      <div className="page-actions">
        <Button type="submit" pending={pending}>
          {pending ? 'Updating…' : value.action}
        </Button>
        <Button
          type="button"
          variant="secondary"
          onClick={onCancel}
          disabled={pending}
        >
          Cancel
        </Button>
      </div>
    </form>
  )
}

function ReadFailure({
  label,
  error,
  receivedAt,
  retry,
}: {
  label: string
  error: unknown
  receivedAt?: number
  retry: () => void
}) {
  return (
    <Notice tone="error">
      {label} could not be refreshed. {safeMessage(error)}{' '}
      {receivedAt ? (
        <>Last received {new Date(receivedAt).toLocaleTimeString()}. </>
      ) : null}
      <Button variant="secondary" onClick={retry}>
        Retry
      </Button>
    </Notice>
  )
}

function BrowserSessions({
  session,
  hash,
  timezone,
  pendingAccount,
  onSignedOut,
}: {
  session: AccountSession
  hash: string
  timezone: string | undefined
  pendingAccount: boolean
  onSignedOut: () => void
}) {
  const [manuallyOpen, setManuallyOpen] = useState(false)
  const [selected, setSelected] = useState<Revocation | null>(null)
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState('')
  const [success, setSuccess] = useState('')
  const restoreFocus = useRef<string | null>(null)
  const open = manuallyOpen || hash === 'sessions'
  const sessions = useQuery({ ...session.sessionsOptions(), enabled: open })
  const timezoneNote = timezone
    ? `Times shown in ${timezone}.`
    : pendingAccount
      ? 'Times shown in your browser timezone until your email is verified.'
      : 'Times shown in your browser timezone.'
  function retry() {
    sessions.refetch().catch(() => {})
  }
  function confirm() {
    if (!selected || pending) return
    setPending(true)
    setFailure('')
    selected.revoke().then(
      () => {
        setPending(false)
        setSelected(null)
        setSuccess('Session revoked.')
      },
      (error: unknown) => {
        setPending(false)
        setFailure(safeMessage(error))
      },
    )
  }
  function choose(value: ManagedSession, trigger: HTMLButtonElement) {
    const label = value.current
      ? 'This browser'
      : value.kind === 'browser'
        ? 'Other browser'
        : 'Plugin session'
    const target =
      value.kind === 'plugin' ? `${value.label} Plugin session` : label
    const identifier = accessIdentifier(value.created_at_ms, value.id, timezone)
    restoreFocus.current = null
    setFailure('')
    setSuccess('')
    setSelected({
      id: value.id,
      target: `Revoke ${target}, ${identifier}?`,
      confirmation: `Revoke ${target}, ${identifier} confirmation`,
      action: `Revoke ${target}, ${identifier}`,
      consequence: value.current
        ? 'This signs you out of flip on this Browser.'
        : value.kind === 'plugin'
          ? 'This ends access for this Plugin session only. Its Linked device stays connected.'
          : 'This ends access for that Browser session only.',
      revoke: () => session.revokeSession(value.id, value.current),
    })
    trigger.focus()
  }
  return (
    <InlineSection
      id="sessions"
      title="Security"
      initiallyOpen={open}
      onToggle={setManuallyOpen}
    >
      <p className="field-help">Manage Browser and Plugin sessions.</p>
      {!open ? null : sessions.isPending ? (
        <p className="account-form" role="status">
          Loading Browser and Plugin sessions…
        </p>
      ) : sessions.data ? (
        <>
          {sessions.isError && (
            <ReadFailure
              label="Browser and Plugin sessions"
              error={sessions.error}
              receivedAt={sessions.dataUpdatedAt}
              retry={retry}
            />
          )}
          <p className="field-help">{timezoneNote}</p>
          {success ? (
            <Notice tone="success" focusOnMount>
              {success}
            </Notice>
          ) : null}
          {sessions.data.sessions.length === 0 ? (
            <p className="account-form">
              No active Browser or Plugin sessions.
            </p>
          ) : (
            <ul
              className="access-list"
              aria-label="Browser and Plugin sessions"
            >
              {sessions.data.sessions.map((value) => {
                const label = value.current
                  ? 'This browser'
                  : value.kind === 'browser'
                    ? 'Other browser'
                    : 'Plugin session'
                const identifier = accessIdentifier(
                  value.created_at_ms,
                  value.id,
                  timezone,
                )
                return (
                  <li key={value.id} className="access-item">
                    <div>
                      <h3>{label}</h3>
                      {value.kind === 'plugin' && <p>{value.label}</p>}
                      <p className="field-help">Session {identifier}</p>
                      <p className="field-help">
                        Last used{' '}
                        <time
                          dateTime={new Date(
                            value.last_seen_at_ms ?? value.created_at_ms,
                          ).toISOString()}
                        >
                          {timestamp(value.last_seen_at_ms, timezone)}
                        </time>
                      </p>
                    </div>
                    {selected?.id === value.id ? (
                      <RevocationConfirmation
                        value={selected}
                        pending={pending}
                        failure={failure}
                        focusRef={focusConfirmation}
                        onCancel={() => {
                          restoreFocus.current = value.id
                          setSelected(null)
                          setFailure('')
                        }}
                        onConfirm={confirm}
                      />
                    ) : (
                      <Button
                        ref={(node) => {
                          if (node && restoreFocus.current === value.id) {
                            node.focus()
                            restoreFocus.current = null
                          }
                        }}
                        variant="secondary"
                        onClick={(event) => choose(value, event.currentTarget)}
                      >
                        Revoke {label}, {identifier}
                      </Button>
                    )}
                  </li>
                )
              })}
            </ul>
          )}
        </>
      ) : sessions.isError ? (
        <ReadFailure
          label="Browser and Plugin sessions"
          error={sessions.error}
          retry={retry}
        />
      ) : null}
      <SignOutEverywhere session={session} onSignedOut={onSignedOut} />
    </InlineSection>
  )
}

function SignOutEverywhere({
  session,
  onSignedOut,
}: {
  session: AccountSession
  onSignedOut: () => void
}) {
  const [confirming, setConfirming] = useState(false)
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState('')
  const submitting = useRef(false)
  const trigger = useRef<HTMLButtonElement | null>(null)
  function confirm() {
    if (submitting.current) return
    submitting.current = true
    setPending(true)
    setFailure('')
    session.signOutEverywhere().then(
      () => onSignedOut(),
      (error: unknown) => {
        submitting.current = false
        setPending(false)
        setFailure(
          `Flip could not confirm sign-out. Some sessions may still be active. ${safeMessage(error)}`,
        )
      },
    )
  }
  return (
    <div className="account-form">
      <p className="field-help">
        End access across your Account when you no longer trust a signed-in
        browser or Plugin.
      </p>
      {confirming ? (
        <form
          aria-label="Confirm sign out everywhere"
          tabIndex={-1}
          ref={focusConfirmation}
          onSubmit={(event) => {
            event.preventDefault()
            confirm()
          }}
        >
          {failure && (
            <Notice tone="error" focusOnMount>
              {failure}
            </Notice>
          )}
          <p>
            Sign out every Browser and Plugin session, including this browser?
          </p>
          <p className="field-help">
            Plugin refresh access and interrupted refresh recovery, unused
            RuneLite connection approvals, and unused verification, password
            reset, and email change links will stop working. Your Linked devices
            and history stay saved.
          </p>
          <div className="page-actions">
            <Button type="submit" pending={pending}>
              {pending ? 'Signing out…' : 'Confirm sign out everywhere'}
            </Button>
            <Button
              variant="secondary"
              disabled={pending}
              onClick={() => {
                setConfirming(false)
                setFailure('')
                trigger.current?.focus()
              }}
            >
              Cancel
            </Button>
          </div>
        </form>
      ) : (
        <Button
          ref={trigger}
          variant="secondary"
          onClick={() => setConfirming(true)}
        >
          Sign out everywhere
        </Button>
      )}
    </div>
  )
}

function LinkedDevices({
  session,
  hash,
  timezone,
  pendingAccount,
}: {
  session: AccountSession
  hash: string
  timezone: string | undefined
  pendingAccount: boolean
}) {
  const [manuallyOpen, setManuallyOpen] = useState(false)
  const [selected, setSelected] = useState<Revocation | null>(null)
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState('')
  const [success, setSuccess] = useState('')
  const restoreFocus = useRef<string | null>(null)
  const open = manuallyOpen || hash === 'devices'
  const devices = useQuery({ ...session.devicesOptions(), enabled: open })
  const timezoneNote = timezone
    ? `Times shown in ${timezone}.`
    : pendingAccount
      ? 'Times shown in your browser timezone until your email is verified.'
      : 'Times shown in your browser timezone.'
  function retry() {
    devices.refetch().catch(() => {})
  }
  function confirm() {
    if (!selected || pending) return
    setPending(true)
    setFailure('')
    selected.revoke().then(
      () => {
        setPending(false)
        setSelected(null)
        setSuccess('Device disconnected.')
      },
      (error: unknown) => {
        setPending(false)
        setFailure(safeMessage(error))
      },
    )
  }
  function choose(value: LinkedDevice, trigger: HTMLButtonElement) {
    const identifier = accessIdentifier(value.created_at_ms, value.id, timezone)
    restoreFocus.current = null
    setFailure('')
    setSuccess('')
    setSelected({
      id: value.id,
      target: `Disconnect ${value.name}, ${identifier}?`,
      confirmation: `Disconnect ${value.name}, ${identifier} confirmation`,
      action: `Disconnect ${value.name}, ${identifier}`,
      consequence:
        'This ends its active Plugin access and keeps its recorded history. Reconnect this installation from RuneLite when you are ready.',
      revoke: () => session.revokeDevice(value.id),
    })
    trigger.focus()
  }
  return (
    <InlineSection
      id="devices"
      title="Linked devices"
      initiallyOpen={open}
      onToggle={setManuallyOpen}
    >
      {!open ? null : devices.isPending ? (
        <p className="account-form" role="status">
          Loading Linked devices…
        </p>
      ) : devices.data ? (
        <>
          {devices.isError && (
            <ReadFailure
              label="Linked devices"
              error={devices.error}
              receivedAt={devices.dataUpdatedAt}
              retry={retry}
            />
          )}
          <p className="field-help">{timezoneNote}</p>
          {success ? (
            <Notice tone="success" focusOnMount>
              {success}
            </Notice>
          ) : null}
          {devices.data.devices.length === 0 ? (
            <p className="account-form">No Linked RuneLite devices yet.</p>
          ) : (
            <ul className="access-list" aria-label="Linked devices">
              {devices.data.devices.map((value) => (
                <li key={value.id} className="access-item">
                  <div>
                    <h3>{value.name}</h3>
                    <p className="field-help">
                      Device{' '}
                      {accessIdentifier(
                        value.created_at_ms,
                        value.id,
                        timezone,
                      )}
                    </p>
                    <p className="field-help">
                      Last used{' '}
                      <time
                        dateTime={new Date(
                          value.last_seen_at_ms ?? value.created_at_ms,
                        ).toISOString()}
                      >
                        {timestamp(value.last_seen_at_ms, timezone)}
                      </time>
                      {value.revoked_at_ms !== null && (
                        <>
                          . Disconnected{' '}
                          <time
                            dateTime={new Date(
                              value.revoked_at_ms,
                            ).toISOString()}
                          >
                            {timestamp(value.revoked_at_ms, timezone)}
                          </time>
                        </>
                      )}
                    </p>
                  </div>
                  {value.revoked_at_ms === null && selected?.id === value.id ? (
                    <RevocationConfirmation
                      value={selected}
                      pending={pending}
                      failure={failure}
                      focusRef={focusConfirmation}
                      onCancel={() => {
                        restoreFocus.current = value.id
                        setSelected(null)
                        setFailure('')
                      }}
                      onConfirm={confirm}
                    />
                  ) : value.revoked_at_ms === null ? (
                    <Button
                      ref={(node) => {
                        if (node && restoreFocus.current === value.id) {
                          node.focus()
                          restoreFocus.current = null
                        }
                      }}
                      variant="secondary"
                      onClick={(event) => choose(value, event.currentTarget)}
                    >
                      Disconnect {value.name},{' '}
                      {accessIdentifier(
                        value.created_at_ms,
                        value.id,
                        timezone,
                      )}
                    </Button>
                  ) : null}
                </li>
              ))}
            </ul>
          )}
        </>
      ) : devices.isError ? (
        <ReadFailure
          label="Linked devices"
          error={devices.error}
          retry={retry}
        />
      ) : null}
    </InlineSection>
  )
}

const membershipLabels: Record<AccountCharacter['membership'], string> = {
  member: 'Member',
  f2p: 'Free-to-play',
  unknown: 'Unknown',
}

function CharacterMembership({
  character,
  timezone,
}: {
  character: AccountCharacter
  timezone: string | undefined
}) {
  const observedAt = character.membership_observed_at_ms
  return (
    <p className="field-help">
      Membership (last known): {membershipLabels[character.membership]}
      {observedAt === null ? (
        <>. Not observed yet</>
      ) : (
        <>
          , observed{' '}
          <time dateTime={new Date(observedAt).toISOString()}>
            {timestamp(observedAt, timezone)}
          </time>
        </>
      )}
    </p>
  )
}

function characterStatus(character: AccountCharacter) {
  if (character.access === 'active')
    return `Active, using the ${character.slot_kind ?? 'assigned'} Character slot`
  if (character.access === 'unassigned')
    return 'Inactive, not assigned to a Character slot'
  if (character.access === 'cooldown')
    return 'Inactive, waiting for a purchased Character slot cooldown'
  return 'Inactive, every Character slot is in use'
}

// Capacity is read again when a change commits, so the list on screen can
// be out of date by the time a choice is sent.
function characterFailure(error: unknown) {
  if (error instanceof ApiError && error.code === 'no_capacity')
    return 'Every Character slot is in use now. Release a Character or replace the one on the free slot first.'
  if (error instanceof ApiError && error.code === 'free_slot_changed')
    return 'The free slot changed since you reviewed it. Review the replacement again.'
  if (error instanceof ApiError && error.code === 'slot_changed')
    return 'The purchased slot changed since you reviewed it. Review the reassignment again.'
  if (error instanceof ApiError && error.code === 'slot_unavailable')
    return 'This purchased slot is unavailable. Reload your Characters to review its capacity.'
  if (error instanceof ApiError && error.code === 'reassignment_cooldown')
    return 'This purchased slot is in its reassignment cooldown. Reload your Characters to see its deadline.'
  if (error instanceof ApiError && error.code === 'not_found')
    return 'This Character is no longer available. Reload the page to see your Characters.'
  return safeMessage(error)
}

function allowanceText(billing: Billing) {
  const allowance = billing.allowance
  if (!allowance)
    return { summary: 'Free-slot allowance is unavailable.', resetsAt: null }
  const label = billing.plan === 'paid' ? 'Paid plan. Free slot' : 'Free tier'
  if (allowance.window_end_ms === null)
    return {
      summary: `${label}: ${allowance.limit} acted-on ideas per Usage window. Your next advice request from the Character on the free slot starts a 24-hour window.`,
      resetsAt: null,
    }
  return {
    summary: `${label}: ${allowance.uses} of ${allowance.limit} acted-on ideas used.`,
    resetsAt: allowance.window_end_ms,
  }
}

// The Account's one allowance, shared by its Characters. Characters and the
// billing destination both show it from the same read.
function FreeAllowance({
  session,
  timezone,
}: {
  session: AccountSession
  timezone: string | undefined
}) {
  const billing = useQuery(session.billingOptions())
  function retry() {
    billing.refetch().catch(() => {})
  }
  if (billing.isPending)
    return (
      <p className="field-help" role="status">
        Loading your allowance…
      </p>
    )
  if (!billing.data)
    return (
      <ReadFailure label="Your allowance" error={billing.error} retry={retry} />
    )
  const text = allowanceText(billing.data)
  return (
    <>
      {billing.isError && (
        <ReadFailure
          label="Your allowance"
          error={billing.error}
          receivedAt={billing.dataUpdatedAt}
          retry={retry}
        />
      )}
      <p className="field-help">
        {text.summary}
        {text.resetsAt !== null && (
          <>
            {' '}
            Resets{' '}
            <time dateTime={new Date(text.resetsAt).toISOString()}>
              {timestamp(text.resetsAt, timezone)}
            </time>
            .
          </>
        )}
      </p>
    </>
  )
}

function Characters({
  session,
  timezone,
  verified,
  pendingAccount,
}: {
  session: AccountSession
  timezone: string | undefined
  verified: boolean
  pendingAccount: boolean
}) {
  const characters = useQuery({
    ...session.charactersOptions(),
    enabled: verified,
  })
  const [selected, setSelected] = useState<Revocation | null>(null)
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState('')
  const [success, setSuccess] = useState('')
  const restoreFocus = useRef<string | null>(null)
  function change(value: AccountCharacter, action: CharacterAction) {
    const id = value.character_id
    switch (action.kind) {
      case 'release':
        return session.releaseCharacter(id)
      case 'primary':
        return session.choosePrimaryCharacter(id)
      case 'assign':
        return session.assignCharacter(id, { choice: 'assign' })
      case 'free_replace':
        return session.assignCharacter(id, {
          choice: 'free_replace',
          replaces: action.replaces,
        })
      case 'reassign':
        return session.assignCharacter(id, {
          choice: 'reassign',
          slot_id: action.slot_id,
          ...(action.replaces ? { replaces: action.replaces } : {}),
        })
    }
  }
  function choose(
    value: AccountCharacter,
    action: CharacterAction,
    nowMs: number,
  ) {
    const preview =
      action.kind === 'reassign' && characters.data
        ? (characterActions(
            characters.data.characters,
            value,
            characters.data.slots,
            characters.data.reassignment_cooldown_ms,
            nowMs,
          ).find(
            (candidate) =>
              candidate.kind === 'reassign' &&
              candidate.slot_id === action.slot_id,
          ) ?? action)
        : action
    restoreFocus.current = null
    setFailure('')
    setSuccess('')
    setSelected({
      id: `${value.character_id}:${preview.kind}:${preview.kind === 'reassign' ? preview.slot_id : ''}`,
      target: preview.question,
      confirmation: `${preview.label} confirmation`,
      action: preview.submit,
      consequence: preview.effect,
      revoke: () =>
        change(value, preview).then(() => {
          setSuccess(preview.done)
        }),
    })
  }
  function confirm() {
    if (!selected || pending) return
    setPending(true)
    setFailure('')
    selected.revoke().then(
      () => {
        setPending(false)
        setSelected(null)
      },
      (error: unknown) => {
        setPending(false)
        setFailure(characterFailure(error))
      },
    )
  }
  const timezoneNote = timezone
    ? `Times shown in ${timezone}.`
    : 'Times shown in your browser timezone.'
  function retry() {
    characters.refetch().catch(() => {})
  }
  return (
    <section
      id="characters"
      className="account-section"
      aria-labelledby="characters-title"
    >
      <h2 id="characters-title">Characters</h2>
      {!verified ? (
        <p className="field-help">
          {pendingAccount
            ? 'Verify your email to see the Characters linked to this Account.'
            : 'Characters are not available.'}
        </p>
      ) : characters.isPending ? (
        <p className="field-help" role="status">
          Loading Characters…
        </p>
      ) : characters.data ? (
        <>
          <FreeAllowance session={session} timezone={timezone} />
          {characters.isError && (
            <ReadFailure
              label="Characters"
              error={characters.error}
              receivedAt={characters.dataUpdatedAt}
              retry={retry}
            />
          )}
          {characters.data.characters.length === 0 ? (
            <p className="account-form">
              No Characters are linked yet. In RuneLite, connect the flip Plugin
              to this Account, then log in to an ordinary world with the
              Character you want to use. The first Character you log in with is
              linked automatically.
            </p>
          ) : (
            <>
              <p className="field-help">
                {characters.data.slots_assigned} of{' '}
                {characters.data.slot_capacity} Character{' '}
                {characters.data.slot_capacity === 1 ? 'slot' : 'slots'} in use.{' '}
                {timezoneNote}
              </p>
              {success ? (
                <Notice tone="success" focusOnMount>
                  {success}
                </Notice>
              ) : null}
              <ul className="access-list" aria-label="Characters">
                {characters.data.characters.map((value) => (
                  <li key={value.character_id} className="access-item">
                    <div>
                      <h3>
                        {value.display_label}
                        {value.is_primary ? ' (Primary)' : ''}
                      </h3>
                      <p>{characterStatus(value)}</p>
                      <CharacterMembership
                        character={value}
                        timezone={timezone}
                      />
                      {value.reassignment_deadline_ms !== null && (
                        <p className="field-help">
                          {value.access === 'active'
                            ? 'Its slot can be reassigned after '
                            : 'A purchased slot can be reassigned after '}
                          <time
                            dateTime={new Date(
                              value.reassignment_deadline_ms,
                            ).toISOString()}
                          >
                            {timestamp(
                              value.reassignment_deadline_ms,
                              timezone,
                            )}
                          </time>
                        </p>
                      )}
                      <p className="field-help">
                        Linked{' '}
                        <time
                          dateTime={new Date(value.linked_at_ms).toISOString()}
                        >
                          {timestamp(value.linked_at_ms, timezone)}
                        </time>
                      </p>
                    </div>
                    {selected?.id.startsWith(value.character_id + ':') ? (
                      <RevocationConfirmation
                        value={selected}
                        pending={pending}
                        failure={failure}
                        focusRef={focusConfirmation}
                        onCancel={() => {
                          restoreFocus.current = selected.id
                          setSelected(null)
                          setFailure('')
                        }}
                        onConfirm={confirm}
                      />
                    ) : (
                      <div className="page-actions">
                        {characterActions(
                          characters.data.characters,
                          value,
                          characters.data.slots,
                          characters.data.reassignment_cooldown_ms,
                          characters.dataUpdatedAt,
                        ).map((action) => (
                          <Button
                            key={
                              action.kind === 'reassign'
                                ? action.slot_id
                                : action.kind
                            }
                            ref={(node) => {
                              const id = `${value.character_id}:${action.kind}:${action.kind === 'reassign' ? action.slot_id : ''}`
                              if (node && restoreFocus.current === id) {
                                node.focus()
                                restoreFocus.current = null
                              }
                            }}
                            variant="secondary"
                            disabled={pending}
                            onClick={() => choose(value, action, Date.now())}
                          >
                            {action.label}
                          </Button>
                        ))}
                      </div>
                    )}
                  </li>
                ))}
              </ul>
            </>
          )}
        </>
      ) : characters.isError ? (
        <ReadFailure
          label="Characters"
          error={characters.error}
          retry={retry}
        />
      ) : null}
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
      className="account-form"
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
      className="account-form"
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
      className="account-form"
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
      className="account-form"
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
      className="account-form"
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
  hash = '',
  onSignedOut = () => {},
}: {
  session: AccountSession
  identity: AccountIdentity
  hash?: string
  onSignedOut?: () => void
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
        Manage your identity, access, and how personal timestamps are displayed.
      </p>
      {identity.status === 'pending' && (
        <>
          <Notice>
            Verify your email to open Analytics and set a display timezone. You
            can still update your name, email address and password here.
          </Notice>
          <ResendVerification session={session} email={user.email} />
        </>
      )}
      <div className="account-sections">
        <Characters
          session={session}
          timezone={preferences.data?.display.timezone}
          verified={identity.status === 'verified'}
          pendingAccount={identity.status === 'pending'}
        />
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
        <BrowserSessions
          session={session}
          hash={hash}
          timezone={preferences.data?.display.timezone}
          pendingAccount={identity.status === 'pending'}
          onSignedOut={onSignedOut}
        />
        <LinkedDevices
          session={session}
          hash={hash}
          timezone={preferences.data?.display.timezone}
          pendingAccount={identity.status === 'pending'}
        />
        <section
          id="billing"
          className="account-section"
          aria-labelledby="billing-title"
        >
          <h2 id="billing-title">Plan and billing</h2>
          {identity.status === 'verified' ? (
            <FreeAllowance
              session={session}
              timezone={preferences.data?.display.timezone}
            />
          ) : (
            <p className="field-help">
              Verify your email to see your plan and allowance.
            </p>
          )}
          <div className="page-actions">
            <a className="button button-primary" href="/billing">
              Manage billing
            </a>
          </div>
        </section>
        <section id="trading-controls" className="account-section">
          <h2 id="trading-controls-title">Trading controls</h2>
          <p className="field-help">
            Trading controls belong in the RuneLite Plugin.
          </p>
        </section>
        <section
          id="account-requests"
          className="account-section"
          aria-labelledby="account-requests-title"
        >
          <h2 id="account-requests-title">Deletion and data requests</h2>
          <p className="field-help">
            Email{' '}
            <a href="mailto:contact@zachjustice.dev">contact@zachjustice.dev</a>{' '}
            from {user.email}. Requests are handled by hand and may need you to
            confirm that you own this Account. Never send your password or a
            link from one of our emails.
          </p>
          <p className="field-help">
            <a href="/#account-requests">How Account requests work</a>
          </p>
        </section>
      </div>
    </Page>
  )
}
