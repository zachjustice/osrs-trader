import { PolicyLinks } from '../../ui/PolicyLinks'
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
import { localTime } from './localTime'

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

function timestamp(ms: number | null) {
  if (ms === null) return 'Not yet used'
  return localTime(ms)
}

function accessIdentifier(createdAt: number, id: string) {
  return `created ${timestamp(createdAt)}, ID ending ${id.slice(-6)}`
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

// The submitting state owns its target: other rows stay locked until that
// request settles, and only that request can settle it, so its failure,
// retry and focus return to the row that was submitted.
type RevocationState =
  | { kind: 'idle'; success: string }
  | { kind: 'reviewing'; target: Revocation; failure: string }
  | { kind: 'submitting'; target: Revocation }

function useRevocation(done: string) {
  const [state, setState] = useState<RevocationState>({
    kind: 'idle',
    success: '',
  })
  const submitting = useRef<Revocation | null>(null)
  const restoreFocus = useRef<string | null>(null)
  function review(target: Revocation) {
    if (submitting.current) return
    restoreFocus.current = null
    setState({ kind: 'reviewing', target, failure: '' })
  }
  function cancel(target: Revocation) {
    if (submitting.current) return
    restoreFocus.current = target.id
    setState({ kind: 'idle', success: '' })
  }
  function confirm(target: Revocation) {
    if (submitting.current) return
    submitting.current = target
    setState({ kind: 'submitting', target })
    const settle = (next: RevocationState) => {
      if (submitting.current !== target) return
      submitting.current = null
      setState(next)
    }
    target.revoke().then(
      () => settle({ kind: 'idle', success: done }),
      (error: unknown) =>
        settle({ kind: 'reviewing', target, failure: safeMessage(error) }),
    )
  }
  function triggerRef(id: string) {
    return (node: HTMLButtonElement | null) => {
      if (node && restoreFocus.current === id) {
        node.focus()
        restoreFocus.current = null
      }
    }
  }
  return { state, review, cancel, confirm, triggerRef }
}

function RevocationRow({
  id,
  revocation,
  children,
}: {
  id: string
  revocation: ReturnType<typeof useRevocation>
  children: (lock: {
    ref: (node: HTMLButtonElement | null) => void
    disabled: boolean
  }) => React.ReactNode
}) {
  const { state } = revocation
  if (state.kind !== 'idle' && state.target.id === id)
    return (
      <RevocationConfirmation
        value={state.target}
        pending={state.kind === 'submitting'}
        failure={state.kind === 'reviewing' ? state.failure : ''}
        focusRef={focusConfirmation}
        onCancel={() => revocation.cancel(state.target)}
        onConfirm={() => revocation.confirm(state.target)}
      />
    )
  return children({
    ref: revocation.triggerRef(id),
    disabled: state.kind === 'submitting',
  })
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
  onSignedOut,
}: {
  session: AccountSession
  hash: string
  onSignedOut: () => void
}) {
  const [manuallyOpen, setManuallyOpen] = useState(false)
  const revocation = useRevocation('Session revoked.')
  const open = manuallyOpen || hash === 'sessions'
  const sessions = useQuery({ ...session.sessionsOptions(), enabled: open })
  function retry() {
    sessions.refetch().catch(() => {})
  }
  function choose(value: ManagedSession, trigger: HTMLButtonElement) {
    const label = value.current
      ? 'This browser'
      : value.kind === 'browser'
        ? 'Other browser'
        : 'Plugin session'
    const target =
      value.kind === 'plugin' ? `${value.label} Plugin session` : label
    const identifier = accessIdentifier(value.created_at_ms, value.id)
    revocation.review({
      id: value.id,
      target: `Revoke ${target}, ${identifier}?`,
      confirmation: `Revoke ${target}, ${identifier} confirmation`,
      action: `Revoke ${target}, ${identifier}`,
      consequence: value.current
        ? 'This signs you out of QFA on this Browser.'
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
          {revocation.state.kind === 'idle' && revocation.state.success ? (
            <Notice tone="success" focusOnMount>
              {revocation.state.success}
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
                          {timestamp(value.last_seen_at_ms)}
                        </time>
                      </p>
                    </div>
                    <RevocationRow id={value.id} revocation={revocation}>
                      {(lock) => (
                        <Button
                          {...lock}
                          variant="secondary"
                          onClick={(event) =>
                            choose(value, event.currentTarget)
                          }
                        >
                          Revoke {label}, {identifier}
                        </Button>
                      )}
                    </RevocationRow>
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
          `QFA could not confirm sign-out. Some sessions may still be active. ${safeMessage(error)}`,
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
}: {
  session: AccountSession
  hash: string
}) {
  const [manuallyOpen, setManuallyOpen] = useState(false)
  const revocation = useRevocation('Device disconnected.')
  const open = manuallyOpen || hash === 'devices'
  const devices = useQuery({ ...session.devicesOptions(), enabled: open })
  function retry() {
    devices.refetch().catch(() => {})
  }
  function choose(value: LinkedDevice, trigger: HTMLButtonElement) {
    const identifier = accessIdentifier(value.created_at_ms, value.id)
    revocation.review({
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
          {revocation.state.kind === 'idle' && revocation.state.success ? (
            <Notice tone="success" focusOnMount>
              {revocation.state.success}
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
                      Device {accessIdentifier(value.created_at_ms, value.id)}
                    </p>
                    <p className="field-help">
                      Last used{' '}
                      <time
                        dateTime={new Date(
                          value.last_seen_at_ms ?? value.created_at_ms,
                        ).toISOString()}
                      >
                        {timestamp(value.last_seen_at_ms)}
                      </time>
                      {value.revoked_at_ms !== null && (
                        <>
                          . Disconnected{' '}
                          <time
                            dateTime={new Date(
                              value.revoked_at_ms,
                            ).toISOString()}
                          >
                            {timestamp(value.revoked_at_ms)}
                          </time>
                        </>
                      )}
                    </p>
                  </div>
                  {value.revoked_at_ms === null && (
                    <RevocationRow id={value.id} revocation={revocation}>
                      {(lock) => (
                        <Button
                          {...lock}
                          variant="secondary"
                          onClick={(event) =>
                            choose(value, event.currentTarget)
                          }
                        >
                          Disconnect {value.name},{' '}
                          {accessIdentifier(value.created_at_ms, value.id)}
                        </Button>
                      )}
                    </RevocationRow>
                  )}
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

function CharacterMembership({ character }: { character: AccountCharacter }) {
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
            {timestamp(observedAt)}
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
      summary: `${label}: ${allowance.limit} recommendations per week. The week starts when you first ask for advice on your free character. Only buy offers based on a recommendation count.`,
      resetsAt: null,
    }
  return {
    summary: `${label}: ${allowance.uses} of ${allowance.limit} recommendations used this week.`,
    resetsAt: allowance.window_end_ms,
  }
}

// The Account's one allowance, shared by its Characters. Characters and the
// billing destination both show it from the same read.
function FreeAllowance({ session }: { session: AccountSession }) {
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
              {timestamp(text.resetsAt)}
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
  verified,
  pendingAccount,
}: {
  session: AccountSession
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
          <FreeAllowance session={session} />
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
              No Characters are linked yet. In RuneLite, connect the QFA Plugin
              to this Account, then log in to an ordinary world with the
              Character you want to use. The first Character you log in with is
              linked automatically.
            </p>
          ) : (
            <>
              <p className="field-help">
                {characters.data.slots_assigned} of{' '}
                {characters.data.slot_capacity} Character{' '}
                {characters.data.slot_capacity === 1 ? 'slot' : 'slots'} in use.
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
                      <CharacterMembership character={value} />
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
                            {timestamp(value.reassignment_deadline_ms)}
                          </time>
                        </p>
                      )}
                      <p className="field-help">
                        Linked{' '}
                        <time
                          dateTime={new Date(value.linked_at_ms).toISOString()}
                        >
                          {timestamp(value.linked_at_ms)}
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

// A pristine field follows the Account's current name, so a same-Account
// refresh never leaves an old name ready to be saved back. An edit records the
// name it started from; when a refresh changes that name, saving waits until
// the user keeps the draft or takes the updated name.
type NameDraft =
  | { status: 'pristine' }
  | { status: 'editing'; value: string; baseline: string }

function DisplayNameForm({
  session,
  displayName,
}: {
  session: AccountSession
  displayName: string
}) {
  const [draft, setDraft] = useState<NameDraft>({ status: 'pristine' })
  const [success, setSuccess] = useState('')
  const { formRef, pending, failure, attempt, submit, fail } = useSubmission()
  const name = draft.status === 'editing' ? draft.value : displayName
  const stale = draft.status === 'editing' && draft.baseline !== displayName
  return (
    <form
      ref={formRef}
      className="account-form"
      aria-label="Account profile update form"
      noValidate
      onSubmit={(event) => {
        event.preventDefault()
        setSuccess('')
        if (stale) {
          fail('Keep your draft or use the updated name before saving.')
          return
        }
        if (!name.trim()) {
          fail('Enter a display name.')
          return
        }
        submit(async (signal) => {
          await session.updateDisplayName(name, signal)
          setDraft({ status: 'pristine' })
          setSuccess('Display name saved.')
        })
      }}
    >
      <Failure failure={failure} attempt={attempt} />
      {success && <Notice tone="success">{success}</Notice>}
      {stale && (
        <>
          <Notice>
            Your display name changed to “{displayName}” since you started
            editing.
          </Notice>
          <div className="page-actions">
            <Button
              variant="secondary"
              disabled={pending}
              onClick={() => setDraft({ ...draft, baseline: displayName })}
            >
              Keep my draft
            </Button>
            <Button
              variant="secondary"
              disabled={pending}
              onClick={() => setDraft({ status: 'pristine' })}
            >
              Use updated name
            </Button>
          </div>
        </>
      )}
      <Field
        label="Display name"
        name="display-name"
        autoComplete="nickname"
        value={name}
        onChange={(event) => {
          setDraft({
            status: 'editing',
            value: event.target.value,
            baseline: draft.status === 'editing' ? draft.baseline : displayName,
          })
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
  const user = identity.user
  if (!user) return null
  return (
    <Page title="Account" eyebrow="YOUR QFA ACCOUNT">
      <p className="page-intro">Manage your identity and access.</p>
      {identity.status === 'pending' && (
        <>
          <Notice>
            Verify your email to open Analytics. You can still update your name,
            email address and password here.
          </Notice>
          <ResendVerification session={session} email={user.email} />
        </>
      )}
      <div className="account-sections">
        <Characters
          session={session}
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
        <BrowserSessions
          session={session}
          hash={hash}
          onSignedOut={onSignedOut}
        />
        <LinkedDevices session={session} hash={hash} />
        <section
          id="billing"
          className="account-section"
          aria-labelledby="billing-title"
        >
          <h2 id="billing-title">Plan and billing</h2>
          {identity.status === 'verified' ? (
            <FreeAllowance session={session} />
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
            <a href="/#account-requests">How Account requests work</a> ·{' '}
            <PolicyLinks />
          </p>
        </section>
      </div>
    </Page>
  )
}
