import { useQuery } from '@tanstack/react-query'
import { useCallback, useRef, useState } from 'react'
import type { AccountSession } from '../../infrastructure/session'
import { ApiError, safeMessage } from '../../infrastructure/api'
import { ActionLink, Button } from '../../ui/Button'
import { Notice } from '../../ui/Notice'
import { Page } from '../../ui/Page'
import {
  confirmedGuidance,
  connectionChoices,
  connectionEffect,
  paidChoice,
  paidSlotName,
  reviewedChoice,
  selectFreeReplacement,
  selectPaidSlot,
} from './preview'
import type { ConnectionSelection } from './preview'

type Connection = NonNullable<
  Awaited<
    ReturnType<
      NonNullable<
        ReturnType<AccountSession['characterConnectionOptions']>['queryFn']
      >
    >
  >
>

const membershipLabels: Record<Connection['membership'], string> = {
  member: 'Member',
  f2p: 'Free-to-play',
  unknown: 'Unknown',
}

const restart =
  'In RuneLite, log in to the Character again to start a new confirmation.'

export function ConfirmCharacter({
  session,
  handle,
}: {
  session: AccountSession
  handle: string | null
}) {
  if (!handle)
    return (
      <Page title="Confirmation unavailable">
        <Notice>{restart}</Notice>
      </Page>
    )
  return <Confirmation key={handle} session={session} handle={handle} />
}

function isSettled(code: string) {
  return code === 'connection_unavailable' || code === 'connection_conflict'
}

function Confirmation({
  session,
  handle,
}: {
  session: AccountSession
  handle: string
}) {
  const query = useQuery(session.characterConnectionOptions(handle))
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState('')
  const [attempt, setAttempt] = useState(0)
  // Set when a confirmation finds the connection expired or already linked:
  // that answer outranks the earlier, still-cached preview.
  const [settledCode, setSettledCode] = useState('')
  const [selection, setSelection] = useState<ConnectionSelection>({
    choice: 'outcome',
  })
  const [previewAtMs, setPreviewAtMs] = useState(0)
  const submitting = useRef(false)
  const lifetime = useRef<AbortController | null>(null)
  const formRef = useCallback((node: HTMLFormElement | null) => {
    if (!node) return
    const controller = new AbortController()
    lifetime.current = controller
    return () => controller.abort()
  }, [])
  const refetch = () => {
    query.refetch().catch(() => {})
  }
  const readCode = query.error instanceof ApiError ? query.error.code : ''
  const code = settledCode || (isSettled(readCode) ? readCode : '')

  if (!code && query.isPending)
    return (
      <Page title="Confirm a Character" eyebrow="RUNELITE CHARACTER">
        <Notice>Loading Character details…</Notice>
      </Page>
    )
  if (code === 'connection_conflict')
    return (
      <Page title="Character already linked" eyebrow="RUNELITE CHARACTER">
        <Notice>This Character is already linked to your Account.</Notice>
        <div className="page-actions">
          <ActionLink href="/account#characters">
            View your Characters
          </ActionLink>
        </div>
      </Page>
    )
  if (code || !query.data)
    return (
      <Page title="Confirmation unavailable" eyebrow="RUNELITE CHARACTER">
        <Notice tone="error">
          {code
            ? 'This Character confirmation has expired or was started for another Account. ' +
              restart
            : 'Character details could not be loaded. ' +
              safeMessage(query.error)}
        </Notice>
        {!code && <Button onClick={refetch}>Try again</Button>}
      </Page>
    )

  const connection = query.data
  const previewTime = previewAtMs || query.dataUpdatedAt
  const choices = connectionChoices(connection, previewTime)
  const chosen = reviewedChoice(connection, selection, previewTime)
  // Retire a mismatched review when the refreshed preview arrives. The original
  // holder returning later must not restore the selection.
  if (
    (selection.choice === 'free_replace' || selection.choice === 'paid') &&
    chosen === 'outcome'
  ) {
    setSelection({ choice: 'invalidated' })
  }
  const reviewLost = selection.choice === 'invalidated'
  const holder = connection.free_slot_character
  const paidSlot = chosen.startsWith('paid:')
    ? connection.slots.find((slot) => slot.slot_id === chosen.slice(5))
    : undefined
  if (connection.character) {
    const active = connection.character.access === 'active'
    const current = !query.isFetching && !query.isError
    const checkedAt = new Date(query.dataUpdatedAt)
    return (
      <Page title="Character confirmed" eyebrow="RUNELITE CHARACTER">
        <Notice tone="success" focusOnMount>
          {connection.character.display_label} is linked to your Account
          {current ? (active ? ' and active.' : ' and Inactive.') : '.'}
        </Notice>
        <dl className="decision-list">
          <div>
            <dt>Confirmation result</dt>
            <dd>
              {connection.outcome === 'assigned'
                ? 'Took a Character slot'
                : 'Linked as Inactive'}
            </dd>
          </div>
          <div>
            <dt>{current ? 'Access now' : 'Last known access'}</dt>
            <dd>{active ? 'Active' : 'Inactive'}</dd>
          </div>
          <div>
            <dt>Last checked</dt>
            <dd>
              <time dateTime={checkedAt.toISOString()}>
                {checkedAt.toLocaleString()}
              </time>
            </dd>
          </div>
        </dl>
        {query.isFetching ? (
          <p className="page-intro" role="status">
            Checking current access…
          </p>
        ) : query.isError ? (
          <Notice tone="error">
            Character access could not be refreshed. {safeMessage(query.error)}{' '}
            <Button variant="secondary" onClick={refetch}>
              Retry
            </Button>
          </Notice>
        ) : (
          <p className="page-intro">
            {confirmedGuidance(connection.character.access, connection)}
          </p>
        )}
        <div className="page-actions">
          <ActionLink href="/account#characters">
            View your Characters
          </ActionLink>
        </div>
      </Page>
    )
  }

  return (
    <Page title="Confirm a Character" eyebrow="RUNELITE CHARACTER">
      {query.isError && (
        <Notice tone="error">
          Character details could not be refreshed. {safeMessage(query.error)}{' '}
          Last received {new Date(query.dataUpdatedAt).toLocaleTimeString()}.{' '}
          <Button variant="secondary" onClick={refetch}>
            Retry
          </Button>
        </Notice>
      )}
      <p className="page-intro">
        The flip Plugin found a Character that is not linked to your Account.
        Confirm it to keep its trades and history under this Account.
      </p>
      <dl className="decision-list">
        <div>
          <dt>Character</dt>
          <dd>{connection.display_label}</dd>
        </div>
        <div>
          <dt>Membership when detected</dt>
          <dd>{membershipLabels[connection.membership]}</dd>
        </div>
        <div>
          <dt>What happens</dt>
          <dd aria-live="polite">
            {connectionEffect(connection, chosen, previewTime)}
          </dd>
        </div>
      </dl>
      <Notice>
        Nothing changes until you confirm. The preview shows which Character
        loses a slot and when any cooldown ends. Your Primary character stays as
        it is.
      </Notice>
      <form
        ref={formRef}
        aria-label="Confirm this Character"
        aria-busy={pending}
        onSubmit={(event) => {
          event.preventDefault()
          const signal = lifetime.current?.signal
          if (submitting.current || !signal || signal.aborted) return
          submitting.current = true
          setPending(true)
          setFailure('')
          session
            .confirmCharacterConnection(
              handle,
              signal,
              chosen === 'free_replace' && holder
                ? { choice: 'free_replace', replaces: holder.character_id }
                : paidSlot
                  ? {
                      choice: 'reassign',
                      slot_id: paidSlot.slot_id,
                      ...(paidSlot.character_id
                        ? { replaces: paidSlot.character_id }
                        : {}),
                    }
                  : undefined,
            )
            .then(
              () => {
                submitting.current = false
              },
              (error: unknown) => {
                submitting.current = false
                if (signal.aborted) return
                setPending(false)
                // A connection that expired or was linked meanwhile is shown as
                // it now stands rather than as a failed button.
                if (error instanceof ApiError && isSettled(error.code)) {
                  setSettledCode(error.code)
                  return
                }
                setAttempt((value) => value + 1)
                // Another Character took the free slot since this preview:
                // show who holds it now and let the choice be made again.
                if (
                  error instanceof ApiError &&
                  (error.code === 'free_slot_changed' ||
                    error.code === 'slot_changed' ||
                    error.code === 'slot_unavailable' ||
                    error.code === 'reassignment_cooldown')
                ) {
                  setSelection({ choice: 'outcome' })
                  refetch()
                  setFailure(
                    error.code === 'free_slot_changed'
                      ? 'The free slot changed since you reviewed it. Review the replacement again.'
                      : 'The purchased slot changed since you reviewed it. Review the choice and its cooldown again.',
                  )
                  return
                }
                setFailure(safeMessage(error))
              },
            )
        }}
      >
        {failure && (
          <Notice key={attempt} tone="error" focusOnMount>
            {failure}
          </Notice>
        )}
        {reviewLost && !failure && (
          <Notice tone="error">
            The slot you reviewed changed. Review the choice again.
          </Notice>
        )}
        {choices.length > 1 && (
          <fieldset className="choice-list" disabled={pending}>
            <legend>Character slot</legend>
            <label>
              <input
                type="radio"
                name="capacity"
                checked={chosen === 'outcome'}
                onChange={() => setSelection({ choice: 'outcome' })}
              />{' '}
              {connection.outcome === 'assigned'
                ? 'Take an open Character slot'
                : holder
                  ? `Link it as Inactive, and keep ${holder.display_label} on the free slot`
                  : 'Link it as Inactive'}
            </label>
            {holder && connection.outcome === 'inactive' && (
              <label>
                <input
                  type="radio"
                  name="capacity"
                  checked={chosen === 'free_replace'}
                  onChange={() =>
                    setSelection(selectFreeReplacement(connection))
                  }
                />{' '}
                Replace {holder.display_label} on the free slot
              </label>
            )}
            {connection.slots
              .filter(
                (slot) =>
                  slot.kind === 'purchased' && slot.last_character_id !== null,
              )
              .map((slot) => {
                const option = paidChoice(slot.slot_id)
                const deadline = slot.cooldown_ends_at_ms
                const blocked = deadline !== null && deadline > previewTime
                return (
                  <label key={slot.slot_id}>
                    <input
                      type="radio"
                      name="capacity"
                      checked={chosen === option}
                      disabled={blocked}
                      onChange={() => {
                        setPreviewAtMs(Date.now())
                        setSelection(selectPaidSlot(connection, slot.slot_id))
                      }}
                    />{' '}
                    Reassign {paidSlotName(connection, slot.slot_id)}
                    {blocked &&
                      deadline !== null &&
                      ` (available after ${new Date(deadline).toLocaleString()})`}
                  </label>
                )
              })}
          </fieldset>
        )}
        <div className="page-actions">
          <Button
            type="submit"
            pending={pending}
            disabled={query.isFetching || query.isError}
          >
            {pending
              ? 'Confirming…'
              : chosen === 'free_replace' && holder
                ? `Confirm and replace ${holder.display_label}`
                : paidSlot
                  ? `Confirm and reassign ${paidSlotName(connection, paidSlot.slot_id)}`
                  : 'Confirm Character'}
          </Button>
          <a href="/account#characters" className="text-action">
            Not now
          </a>
        </div>
      </form>
    </Page>
  )
}
