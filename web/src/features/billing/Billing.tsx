import { useQuery } from '@tanstack/react-query'
import { useCallback, useReducer, useRef, useState } from 'react'
import { ApiError, safeMessage } from '../../infrastructure/api'
import { forgetPluginContext } from '../../infrastructure/navigation'
import type { AccountSession } from '../../infrastructure/session'
import {
  increaseNotice,
  initialIncrease,
  isReviewing,
  nextAttempt,
  reduceIncrease,
  reviewedQuote,
} from './increase'

type Capacity = 1 | 3 | 5 | 7
type BillingInterval = 'monthly' | 'annual'
import {
  exceedsCapacity,
  initialReduction,
  isBusy,
  openReview,
  reduceReduction,
  reductionChoice,
} from './reduction'
import { Button } from '../../ui/Button'
import { Notice } from '../../ui/Notice'
import { Dialog } from '../../ui/Dialog'
import type { ReactNode } from 'react'
import { Page } from '../../ui/Page'

const capacities: Capacity[] = [1, 3, 5, 7]
const count = (capacity: number) =>
  `${capacity} ${capacity === 1 ? 'Character' : 'Characters'}`
const money = (cents: number) => '$' + (cents / 100).toFixed(2)

export function Billing({
  session,
  status,
  context,
  purchase,
  onContext,
  onCheckout,
}: {
  session: AccountSession
  status: 'anonymous' | 'pending' | 'verified'
  context: string | null
  purchase: string | null
  onContext: (handle: string) => void
  onCheckout: (url: string) => void
}) {
  if (purchase && status === 'verified')
    return <PurchaseReturn session={session} id={purchase} />
  if (context && status === 'verified')
    return (
      <ContextPurchase
        session={session}
        handle={context}
        onCheckout={onCheckout}
      />
    )
  if (context && status === 'pending')
    return (
      <Page title="Your membership" eyebrow="PLAN AND BILLING">
        <Notice>
          Verify your email to complete your purchase. Your choice will be here
          when you return.
        </Notice>
      </Page>
    )
  return (
    <BillingChoices
      session={session}
      status={status}
      context={context}
      onContext={onContext}
      onCheckout={onCheckout}
    />
  )
}

function PurchaseReturn({
  session,
  id,
}: {
  session: AccountSession
  id: string
}) {
  const purchase = useQuery(session.purchaseOptions(id))
  return (
    <Page title="Payment status" eyebrow="MEMBERSHIP">
      {purchase.isPending ? (
        <p role="status">Checking payment with Stripe…</p>
      ) : null}
      {purchase.isError ? (
        <Notice tone="error">
          {safeMessage(purchase.error)}{' '}
          <Button
            variant="secondary"
            onClick={() => {
              purchase.refetch().catch(() => {})
            }}
          >
            Retry
          </Button>
        </Notice>
      ) : null}
      {purchase.data?.status === 'pending' ? (
        <Notice>
          Payment pending. Your free access continues until Stripe confirms the
          charge.
        </Notice>
      ) : null}
      {purchase.data?.status === 'completed' ? (
        <Notice>
          Your payment is confirmed. {purchase.data.characters} Character slots
          are ready.
        </Notice>
      ) : null}
      {purchase.data?.status === 'failed' ? (
        <Notice tone="error">
          Payment failed. No paid Character slots were added.
        </Notice>
      ) : null}
      {purchase.data?.status === 'abandoned' ? (
        <Notice>
          Checkout closed before payment. No paid Character slots were added.
        </Notice>
      ) : null}
      {purchase.data && purchase.data.status !== 'pending' ? (
        <p className="page-actions">
          <a href="/billing">View plan and billing</a>
        </p>
      ) : null}
    </Page>
  )
}

function ContextPurchase({
  session,
  handle,
  onCheckout,
}: {
  session: AccountSession
  handle: string
  onCheckout: (url: string) => void
}) {
  const context = useQuery(session.billingContextOptions(handle))
  if (context.isPending)
    return (
      <Page title="Your membership">
        <p role="status">Restoring your purchase choice…</p>
      </Page>
    )
  if (context.isError || !context.data)
    return (
      <Page title="Purchase link unavailable">
        <Notice>
          This purchase link expired or cannot be used for this Account. Choose
          a new plan.
        </Notice>
        <a href="/billing">Choose capacity</a>
      </Page>
    )
  return (
    <BillingChoices
      key={handle}
      session={session}
      status="verified"
      context={handle}
      initialCharacters={context.data.characters}
      initialInterval={context.data.interval}
      {...(context.data.target_character_id
        ? { targetCharacterId: context.data.target_character_id }
        : {})}
      onContext={() => {}}
      onCheckout={onCheckout}
    />
  )
}

function BillingChoices({
  session,
  status,
  context,
  initialCharacters = 1,
  initialInterval = 'monthly',
  targetCharacterId,
  onContext,
  onCheckout,
}: {
  session: AccountSession
  status: 'anonymous' | 'pending' | 'verified'
  context: string | null
  initialCharacters?: Capacity
  initialInterval?: BillingInterval
  targetCharacterId?: string
  onContext: (handle: string) => void
  onCheckout: (url: string) => void
}) {
  const [completedCapacity, setCompletedCapacity] = useState<number | null>(
    null,
  )
  const [review, setReview] = useState(false)
  const [characters, setCharacters] = useState<Capacity>(initialCharacters)
  const [interval, setInterval] = useState<BillingInterval>(initialInterval)
  const [activeContext, setActiveContext] = useState(context)
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState('')
  const submitting = useRef(false)
  const key = useRef(crypto.randomUUID())
  const lifetime = useRef<AbortController | null>(null)
  const formRef = useCallback((node: HTMLFormElement | null) => {
    if (!node) return
    const controller = new AbortController()
    lifetime.current = controller
    return () => controller.abort()
  }, [])
  const account = useQuery({
    ...session.billingOptions(),
    enabled: status === 'verified',
  })
  const linked = useQuery({
    ...session.charactersOptions(),
    enabled: status === 'verified',
  })
  const preview = useQuery({
    ...session.billingPreviewOptions(characters, interval),
    enabled: status === 'verified' && account.data?.plan === 'free',
  })

  function changeCapacity(value: Capacity) {
    setCharacters(value)
    setActiveContext(null)
    key.current = crypto.randomUUID()
    setFailure('')
  }
  function changeInterval(value: BillingInterval) {
    setInterval(value)
    setActiveContext(null)
    key.current = crypto.randomUUID()
    setFailure('')
  }
  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const signal = lifetime.current?.signal
    if (submitting.current || !signal || signal.aborted) return
    if (status === 'verified' && !review) {
      setReview(true)
      return
    }
    submitting.current = true
    setPending(true)
    setFailure('')
    const operation =
      status === 'verified'
        ? session
            .startCheckout(
              activeContext
                ? { context: activeContext, mutationKey: key.current }
                : {
                    characters,
                    interval,
                    ...(targetCharacterId ? { targetCharacterId } : {}),
                    mutationKey: key.current,
                  },
            )
            .then((checkout) => {
              if (context) forgetPluginContext(context)
              // A retired form leaves its Checkout for the summary's pending
              // purchase instead of pulling a later page away.
              if (!signal.aborted) onCheckout(checkout.url)
            })
        : session
            .createBillingContext(characters, interval, targetCharacterId)
            .then((saved) => {
              if (!signal.aborted) onContext(saved.context)
            })
    operation.then(
      () => {
        submitting.current = false
        setPending(false)
      },
      (error: unknown) => {
        submitting.current = false
        setPending(false)
        setFailure(safeMessage(error))
      },
    )
  }
  const paid = account.data?.plan === 'paid'
  const offer =
    status === 'verified'
      ? preview.data
      : {
          characters,
          interval,
          amount_cents:
            (1 + (characters - 1) / 2) * (interval === 'annual' ? 1000 : 100),
        }
  const confirmedFree =
    account.isSuccess && !account.isFetching && account.data.plan === 'free'
  const grace = account.data?.renewal_grace
  // A second Subscription would bill twice; paying the overdue renewal is
  // what restores the plan.
  const showForm =
    status !== 'verified' ||
    (confirmedFree && !grace && !account.data?.pending_purchase_id)
  return (
    <Page title="Your plan" eyebrow="PLAN AND BILLING" wide>
      {completedCapacity !== null ? (
        <Dialog
          title={`You’ve enabled ${count(completedCapacity)}`}
          onClose={() => setCompletedCapacity(null)}
          dismissLabel="Done"
        >
          <p role="status">
            Payment confirmed. Your {count(completedCapacity)} are ready for
            unlimited buy advice.
          </p>
        </Dialog>
      ) : null}
      {status === 'pending' ? (
        <Notice>
          Verify your email to complete your purchase. Your choice will be here
          when you return.
        </Notice>
      ) : null}
      {status === 'anonymous' ? (
        <Notice>
          Choose a plan, then create an Account or sign in before paying.
        </Notice>
      ) : null}
      {status === 'verified' && account.isFetching ? (
        <p role="status">Loading your billing summary…</p>
      ) : null}
      {status === 'verified' && account.isError ? (
        <Notice tone="error">
          {account.data
            ? 'Billing summary is stale. Last received ' +
              new Date(account.dataUpdatedAt).toLocaleString() +
              '. '
            : ''}
          {safeMessage(account.error)}{' '}
          <Button
            variant="secondary"
            onClick={() => {
              account.refetch().catch(() => {})
            }}
          >
            Retry billing summary
          </Button>
        </Notice>
      ) : null}
      {grace ? (
        <RenewalGrace
          session={session}
          deadlineMs={grace.deadline_ms}
          expired={grace.expired}
          onCheckout={onCheckout}
        />
      ) : null}
      {account.data?.pending_increase_id ? (
        <Notice>
          Payment pending. Your {account.data.capacity} current slots stay
          available. The increase appears here after Stripe confirms it.
        </Notice>
      ) : account.data?.billing_notice?.kind === 'payment_failed' ? (
        <Notice tone="error">
          Payment failed. Your current slots remain available. Try again.
        </Notice>
      ) : null}
      {account.data?.pending_purchase_id ? (
        <Notice>
          Payment pending.{' '}
          <a
            href={
              '/billing?purchase=' +
              encodeURIComponent(account.data.pending_purchase_id)
            }
          >
            Check your purchase
          </a>
        </Notice>
      ) : null}
      {paid ? (
        <section className="account-section" aria-label="Current membership">
          <dl className="billing-facts">
            <div>
              <dt>Current plan</dt>
              <dd>
                {count(account.data?.capacity ?? 1)}
                <p>Unlimited buy advice</p>
              </dd>
            </div>
            <div>
              <dt>Recurring price</dt>
              <dd>
                {money(account.data?.amount_cents ?? 0)} /{' '}
                {account.data?.interval === 'annual' ? 'year' : 'month'}
                <p>{account.data?.interval} billing</p>
              </dd>
            </div>
            <div>
              <dt>
                {account.data?.future?.renew === false
                  ? 'Paid access ends'
                  : 'Next renewal'}
              </dt>
              <dd>
                {account.data?.period_end_ms
                  ? new Date(account.data.period_end_ms).toLocaleDateString()
                  : 'Not scheduled'}
                {linked.data ? (
                  <p>
                    {linked.data.slots_assigned} occupied ·{' '}
                    {Math.max(
                      0,
                      linked.data.slot_capacity - linked.data.slots_assigned,
                    )}{' '}
                    available
                  </p>
                ) : null}
              </dd>
            </div>
          </dl>
          {account.data?.restored ? (
            <p>
              Your overdue payment restored this plan. It covers{' '}
              {account.data.restored.characters.length > 0
                ? account.data.restored.characters
                    .map((character) => character.display_label)
                    .join(', ')
                : 'no Characters yet'}
              .
            </p>
          ) : null}
          {account.data?.future ? (
            <p>
              Next change{' '}
              {new Date(
                account.data.future.effective_at_ms,
              ).toLocaleDateString()}
              :{' '}
              {account.data.future.renew
                ? `${account.data.future.capacity} Character slots · ${account.data.future.interval}`
                : 'renewal stops; paid access ends. Your Primary Character moves to the free slot; other Characters become inactive'}
              {account.data.future.kept_characters.length > 0
                ? ` · Keeping ${account.data.future.kept_characters.map((character) => character.display_label).join(', ')}`
                : ''}
              .
            </p>
          ) : null}
          <h2 className="billing-settings-title">Plan settings</h2>
          {!grace ? (
            <BillingTask
              title="Character capacity"
              detail="Add now or reduce at renewal"
              initiallyOpen={context !== null}
            >
              {paid &&
              !grace &&
              account.data &&
              (account.data.capacity ?? 0) < 7 ? (
                <IncreasePacks
                  key={account.data.capacity ?? 0}
                  session={session}
                  capacity={account.data.capacity ?? 0}
                  {...(context
                    ? {
                        initialCharacters,
                        initialTargetCharacterId: targetCharacterId,
                      }
                    : {})}
                  interval={account.data.interval ?? 'monthly'}
                  future={account.data.future}
                  pendingIncrease={account.data.pending_increase_id ?? ''}
                  billingNotice={account.data.billing_notice?.kind ?? ''}
                  targets={(linked.data?.characters ?? [])
                    .filter((character) => character.slot_kind === null)
                    .map((character) => ({
                      id: character.character_id,
                      label: character.display_label,
                    }))}
                  onCompleted={setCompletedCapacity}
                  onChanged={() => {
                    account.refetch().catch(() => {})
                    linked.refetch().catch(() => {})
                  }}
                />
              ) : null}
              {!grace &&
              account.data &&
              capacities.some(
                (value) => value < (account.data.capacity ?? 0),
              ) ? (
                <details>
                  <summary>Reduce at renewal</summary>
                  <div className="billing-editor">
                    <ReductionControl
                      session={session}
                      capacity={account.data.capacity ?? 1}
                      scheduledCapacity={account.data.future?.capacity}
                      scheduledIDs={
                        account.data.future?.kept_characters.map(
                          (character) => character.character_id,
                        ) ?? []
                      }
                      targets={(linked.data?.characters ?? []).map(
                        (character) => ({
                          id: character.character_id,
                          label: character.display_label,
                        }),
                      )}
                      onChanged={() => {
                        account.refetch().catch(() => {})
                        linked.refetch().catch(() => {})
                        for (const value of capacities.filter(
                          (value) => value > (account.data?.capacity ?? 0),
                        )) {
                          session
                            .invalidateIncreasePreview(value)
                            .catch(() => {})
                        }
                      }}
                    />
                  </div>
                </details>
              ) : null}
            </BillingTask>
          ) : null}
          {!grace ? (
            <BillingTask
              title="Billing schedule"
              detail="Pay monthly or annually"
            >
              {' '}
              <IntervalControl
                session={session}
                current={account.data?.interval ?? 'monthly'}
                future={
                  account.data?.future?.interval ??
                  account.data?.interval ??
                  'monthly'
                }
                onChanged={() => {
                  account.refetch().catch(() => {})
                }}
              />
            </BillingTask>
          ) : null}
          <BillingTask
            title="Payment details & invoices"
            detail="Manage in Stripe"
          >
            <Portal session={session} onCheckout={onCheckout} />
          </BillingTask>
          <BillingTask
            title="Renewal"
            detail={
              account.data?.future?.renew === false
                ? 'Cancelled · resume anytime'
                : 'Automatic · cancel anytime'
            }
          >
            {' '}
            <RenewalControl
              session={session}
              renew={account.data?.future?.renew ?? true}
              onChanged={() => {
                account.refetch().catch(() => {})
              }}
            />
          </BillingTask>
        </section>
      ) : null}
      {linked.data?.characters.length === 0 ? (
        <Notice>
          To use your Character slots, open RuneLite on your desktop, log in to
          a Character and use the QFA Plugin’s Connect action.
        </Notice>
      ) : null}
      {confirmedFree && !grace ? (
        <section className="billing-free" aria-label="Current membership">
          <h2>Free tier</h2>
          <p>1 character · $0 · 100 recommendations per week</p>
          <p>Only buy offers based on a recommendation count.</p>
        </section>
      ) : null}
      {showForm ? (
        <form
          ref={formRef}
          onSubmit={submit}
          className="account-section grid gap-6"
          aria-label="Choose Character capacity"
        >
          <fieldset className="grid gap-3">
            <legend className="font-semibold">Character capacity</legend>
            <div className="billing-capacities">
              {capacities.map((capacity) => (
                <label key={capacity} className="billing-capacity">
                  <input
                    type="radio"
                    name="capacity"
                    checked={characters === capacity}
                    onChange={() => changeCapacity(capacity)}
                  />
                  <span>
                    {capacity} {capacity === 1 ? 'Character' : 'Characters'}
                  </span>
                </label>
              ))}
            </div>
          </fieldset>
          <fieldset className="grid gap-3">
            <legend className="font-semibold">Billing schedule</legend>
            <div className="flex flex-wrap gap-4">
              <label className="flex items-center gap-2">
                <input
                  type="radio"
                  name="interval"
                  checked={interval === 'monthly'}
                  onChange={() => changeInterval('monthly')}
                />
                Monthly
              </label>
              <label className="flex items-center gap-2">
                <input
                  type="radio"
                  name="interval"
                  checked={interval === 'annual'}
                  onChange={() => changeInterval('annual')}
                />
                Annual · pay for 10 months
              </label>
            </div>
          </fieldset>
          <section
            aria-live="polite"
            className="border-t border-slate-600 pt-4"
          >
            {status === 'verified' && preview.isPending ? (
              <p>Checking price…</p>
            ) : null}
            {status === 'verified' && preview.isError ? (
              <Notice tone="error">{safeMessage(preview.error)}</Notice>
            ) : null}
            {offer ? (
              <>
                <h2>
                  {offer.characters}{' '}
                  {offer.characters === 1 ? 'Character' : 'Characters'}
                </h2>
                <p className="text-xl font-semibold">
                  {money(offer.amount_cents)}{' '}
                  {offer.interval === 'monthly' ? 'each month' : 'each year'}
                </p>
                <p className="field-help">
                  First charge today in Stripe Checkout. Access starts after
                  payment confirmation. Empty purchased slots remain billed.
                </p>
              </>
            ) : null}
          </section>
          {failure ? <Notice tone="error">{failure}</Notice> : null}
          <div className="page-actions">
            <Button
              type="submit"
              pending={pending}
              disabled={
                !offer ||
                status === 'pending' ||
                (status === 'verified' && !confirmedFree)
              }
            >
              {status === 'anonymous'
                ? 'Continue to signup'
                : 'Review purchase'}
            </Button>
          </div>
          {review && offer ? (
            <Dialog
              title="Review purchase"
              pending={pending}
              onClose={() => setReview(false)}
            >
              <p>
                {count(offer.characters)} · {money(offer.amount_cents)}{' '}
                {offer.interval === 'annual' ? 'each year' : 'each month'}.
              </p>
              <p>
                First charge today in Stripe Checkout. Paid capacity replaces
                your free Character slot. Access starts after payment
                confirmation.
              </p>
              <p>
                Renews automatically in USD. Cancel renewal in Billing before
                the next charge. For cancellation and refund details, see the{' '}
                <a
                  href="/terms#billing"
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  billing terms
                </a>
                .
              </p>
              {failure ? <Notice tone="error">{failure}</Notice> : null}
              <Button type="submit" pending={pending}>
                Continue to Stripe Checkout
              </Button>
            </Dialog>
          ) : null}
        </form>
      ) : null}
    </Page>
  )
}

function ReductionControl({
  session,
  capacity,
  scheduledCapacity,
  scheduledIDs,
  targets,
  onChanged,
}: {
  session: AccountSession
  capacity: number
  scheduledCapacity: number | undefined
  scheduledIDs: string[]
  targets: { id: string; label: string }[]
  onChanged: () => void
}) {
  const options = capacities.filter((value) => value < capacity)
  const [state, dispatch] = useReducer(
    reduceReduction,
    {
      characters:
        options.find((value) => value === scheduledCapacity) ??
        options.at(-1) ??
        1,
      selected: scheduledIDs,
    },
    initialReduction,
  )
  const { draft, phase } = state
  const preview = openReview(phase)
  const pending = isBusy(phase)
  const failure =
    phase.kind === 'invalid'
      ? `Choose at most ${draft.characters} Characters to keep.`
      : phase.kind === 'failed'
        ? phase.message
        : ''
  // The synchronous duplicate-submit guard; `state` updates only on render.
  const submitting = useRef(false)
  function previewChoice(clear: boolean) {
    if (submitting.current) return
    const choice = reductionChoice(draft, clear, crypto.randomUUID())
    dispatch({ type: 'preview', choice })
    if (exceedsCapacity(choice)) return
    submitting.current = true
    const { version } = state
    session.previewReduction(choice.characters, choice.selected).then(
      (result) => {
        submitting.current = false
        dispatch({ type: 'previewed', version, result })
      },
      (error: unknown) => {
        submitting.current = false
        dispatch({
          type: 'preview-failed',
          version,
          message: safeMessage(error),
        })
      },
    )
  }
  function confirm() {
    if (submitting.current || !preview) return
    const { result, choice } = preview
    submitting.current = true
    dispatch({ type: 'submit' })
    session
      .setReduction(
        choice.characters,
        choice.selected,
        result.revision,
        choice.key,
      )
      .then(
        () => {
          submitting.current = false
          dispatch({ type: 'saved' })
          onChanged()
        },
        (error: unknown) => {
          submitting.current = false
          const stale =
            error instanceof ApiError && error.code === 'stale_preview'
          dispatch({ type: 'rejected', message: safeMessage(error), stale })
          if (stale) onChanged()
        },
      )
  }
  return (
    <div className="grid gap-3" aria-label="Schedule capacity reduction">
      <h3>Reduce next period’s Character capacity</h3>
      <p>Your current slots stay available until the paid period ends.</p>
      <fieldset className="grid gap-2">
        <legend className="font-semibold">Next period capacity</legend>
        <div className="flex flex-wrap gap-3">
          {options.map((value) => (
            <label key={value} className="billing-capacity">
              <input
                type="radio"
                name="reduction-capacity"
                checked={draft.characters === value}
                onChange={() => {
                  dispatch({ type: 'capacity', characters: value })
                }}
              />
              {count(value)}
            </label>
          ))}
        </div>
      </fieldset>
      <fieldset className="grid gap-2">
        <legend className="font-semibold">Characters to keep</legend>
        {targets.length === 0 ? (
          <p>No Characters are linked yet.</p>
        ) : (
          targets.map((target) => (
            <label key={target.id} className="flex items-center gap-2">
              <input
                type="checkbox"
                checked={draft.selected.includes(target.id)}
                onChange={(event) => {
                  dispatch({
                    type: 'keep',
                    id: target.id,
                    kept: event.target.checked,
                  })
                }}
              />
              {target.label}
            </label>
          ))
        )}
      </fieldset>
      <div className="flex flex-wrap gap-3">
        <Button
          type="button"
          variant="secondary"
          onClick={() => previewChoice(false)}
          pending={pending}
        >
          Review reduction
        </Button>
        {scheduledCapacity !== undefined && scheduledCapacity < capacity ? (
          <Button
            type="button"
            variant="secondary"
            onClick={() => previewChoice(true)}
            pending={pending}
          >
            Review removing reduction
          </Button>
        ) : null}
      </div>
      {phase.kind === 'previewing' ? (
        <p role="status">Preparing review…</p>
      ) : null}
      {preview ? (
        <Dialog
          title="Review capacity change"
          pending={pending}
          onClose={() => dispatch({ type: 'close' })}
        >
          <p>
            Current: {preview.result.current_capacity} Character slots ·{' '}
            {money(preview.result.current_amount_cents)} per{' '}
            {preview.result.future_interval} period.
          </p>
          <p>
            On {new Date(preview.result.effective_at_ms).toLocaleDateString()}:{' '}
            {preview.result.future_capacity} Character slots ·{' '}
            {money(preview.result.future_amount_cents)} per{' '}
            {preview.result.future_interval} period.
          </p>
          <p>
            Keeping:{' '}
            {preview.result.kept_characters.length > 0
              ? preview.result.kept_characters
                  .map((character) => character.display_label)
                  .join(', ')
              : 'No Characters selected'}
            .
          </p>
          {failure ? <Notice tone="error">{failure}</Notice> : null}
          <p>
            Characters not kept become inactive at the effective date. History
            remains available. Reassigning a purchased Character slot starts a
            new reassignment cooldown when it was last held by another
            Character.
          </p>
          <Button type="button" onClick={confirm} pending={pending}>
            {preview.choice.clear
              ? 'Remove scheduled reduction'
              : 'Schedule reduction'}
          </Button>
        </Dialog>
      ) : null}
      {failure ? <Notice tone="error">{failure}</Notice> : null}
      {phase.kind === 'saved' ? (
        <Notice>
          {phase.clear
            ? 'Scheduled reduction cleared.'
            : 'Capacity reduction scheduled.'}
        </Notice>
      ) : null}
    </div>
  )
}

function IntervalControl({
  session,
  current,
  future,
  onChanged,
}: {
  session: AccountSession
  current: BillingInterval
  future: BillingInterval
  onChanged: () => void
}) {
  const [preview, setPreview] = useState<Awaited<
    ReturnType<AccountSession['previewInterval']>
  > | null>(null)
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState('')
  const [success, setSuccess] = useState('')
  const submitting = useRef(false)
  const key = useRef(crypto.randomUUID())
  function showPreview(interval: BillingInterval) {
    if (submitting.current) return
    submitting.current = true
    setPending(true)
    setFailure('')
    setSuccess('')
    setPreview(null)
    key.current = crypto.randomUUID()
    session.previewInterval(interval).then(
      (result) => {
        submitting.current = false
        setPending(false)
        setPreview(result)
      },
      (error: unknown) => {
        submitting.current = false
        setPending(false)
        setFailure(safeMessage(error))
      },
    )
  }
  function confirm() {
    if (submitting.current || !preview) return
    submitting.current = true
    setPending(true)
    setFailure('')
    session
      .setInterval(preview.future_interval, preview.revision, key.current)
      .then(
        () => {
          submitting.current = false
          setPending(false)
          setPreview(null)
          setSuccess(
            `${preview.future_interval} billing is scheduled for the next renewal.`,
          )
          onChanged()
        },
        (error: unknown) => {
          submitting.current = false
          setPending(false)
          setFailure(safeMessage(error))
          if (error instanceof ApiError && error.code === 'stale_preview') {
            setPreview(null)
            onChanged()
          }
        },
      )
  }
  return (
    <div className="grid gap-3">
      <h3>Billing interval</h3>
      <p>
        Current: {current}. At renewal: {future}.
      </p>
      <div className="flex flex-wrap gap-3">
        <Button
          type="button"
          variant="secondary"
          onClick={() => showPreview('monthly')}
          pending={pending}
        >
          Review monthly billing
        </Button>
        <Button
          type="button"
          variant="secondary"
          onClick={() => showPreview('annual')}
          pending={pending}
        >
          Review annual billing
        </Button>
      </div>
      {pending && !preview ? <p role="status">Preparing review…</p> : null}
      {preview ? (
        <Dialog
          title="Review billing schedule"
          pending={pending}
          onClose={() => setPreview(null)}
        >
          <p>
            Current: {preview.current_capacity} Character slots ·{' '}
            {preview.current_interval} · {money(preview.current_amount_cents)}{' '}
            per period.
          </p>
          <p>
            On {new Date(preview.effective_at_ms).toLocaleDateString()}:{' '}
            {preview.future_capacity} Character slots ·{' '}
            {money(preview.future_amount_cents)} {preview.future_interval}{' '}
            {preview.renew
              ? 'at renewal'
              : 'if renewal resumes; renewal remains stopped'}
            .
          </p>
          {failure ? <Notice tone="error">{failure}</Notice> : null}
          <Button type="button" onClick={confirm} pending={pending}>
            Schedule {preview.future_interval} billing
          </Button>
        </Dialog>
      ) : null}
      {failure ? <Notice tone="error">{failure}</Notice> : null}
      {success ? <Notice>{success}</Notice> : null}
    </div>
  )
}

function RenewalControl({
  session,
  renew,
  onChanged,
}: {
  session: AccountSession
  renew: boolean
  onChanged: () => void
}) {
  const [preview, setPreview] = useState<Awaited<
    ReturnType<AccountSession['previewRenewal']>
  > | null>(null)
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState('')
  const [success, setSuccess] = useState('')
  const submitting = useRef(false)
  const key = useRef(crypto.randomUUID())
  const choice = !renew
  function showPreview() {
    if (submitting.current) return
    submitting.current = true
    setPending(true)
    setFailure('')
    setSuccess('')
    setPreview(null)
    key.current = crypto.randomUUID()
    session.previewRenewal(choice).then(
      (result) => {
        submitting.current = false
        setPending(false)
        setPreview(result)
      },
      (error: unknown) => {
        submitting.current = false
        setPending(false)
        setFailure(safeMessage(error))
      },
    )
  }
  function confirm() {
    if (submitting.current || !preview) return
    submitting.current = true
    setPending(true)
    setFailure('')
    session.setRenewal(preview.renew, preview.revision, key.current).then(
      () => {
        submitting.current = false
        setPending(false)
        setPreview(null)
        setSuccess(
          preview.renew
            ? 'Renewal will continue.'
            : 'Renewal will stop at the end of your paid period.',
        )
        onChanged()
      },
      (error: unknown) => {
        submitting.current = false
        setPending(false)
        setFailure(safeMessage(error))
        if (error instanceof ApiError && error.code === 'stale_preview') {
          setPreview(null)
          onChanged()
        }
      },
    )
  }
  return (
    <div className="grid gap-3">
      <Button
        type="button"
        variant="secondary"
        onClick={showPreview}
        pending={pending}
      >
        {choice ? 'Review resuming renewal' : 'Review cancelling renewal'}
      </Button>
      {pending && !preview ? <p role="status">Preparing review…</p> : null}
      {preview ? (
        <Dialog
          title="Review renewal"
          pending={pending}
          onClose={() => setPreview(null)}
        >
          <p>
            Current: {preview.current_capacity} Character slots ·{' '}
            {preview.current_interval} · {money(preview.current_amount_cents)}{' '}
            per period.
          </p>
          <p>
            On {new Date(preview.effective_at_ms).toLocaleDateString()}:{' '}
            {preview.renew
              ? `renew at ${preview.future_capacity} Character slots · ${preview.future_interval}`
              : 'paid access ends and the Primary Character moves to the free slot'}
            .
          </p>
          {preview.renew ? (
            <p>
              Recurring charge: {money(preview.future_amount_cents)}{' '}
              {preview.future_interval}.
            </p>
          ) : (
            <p>
              Other Characters become inactive; their history remains available.
            </p>
          )}
          {failure ? <Notice tone="error">{failure}</Notice> : null}
          <Button type="button" onClick={confirm} pending={pending}>
            {preview.renew ? 'Resume renewal' : 'Cancel renewal'}
          </Button>
        </Dialog>
      ) : null}
      {failure ? <Notice tone="error">{failure}</Notice> : null}
      {success ? <Notice>{success}</Notice> : null}
    </div>
  )
}

function IncreasePacks({
  session,
  capacity,
  initialCharacters,
  initialTargetCharacterId,
  interval,
  future,
  pendingIncrease,
  billingNotice,
  targets,
  onChanged,
  onCompleted,
}: {
  session: AccountSession
  capacity: number
  // A Plugin's billing link starts the increase for its own Character.
  initialCharacters?: Capacity | undefined
  initialTargetCharacterId?: string | undefined
  interval: BillingInterval
  future?:
    | { capacity: Capacity; interval: BillingInterval; renew: boolean }
    | undefined
  pendingIncrease: string
  billingNotice: string
  targets: { id: string; label: string }[]
  onChanged: () => void
  onCompleted: (capacity: number) => void
}) {
  const options = capacities.filter((value) => value > capacity)
  const [characters, setCharacters] = useState<Capacity>(
    initialCharacters && options.includes(initialCharacters)
      ? initialCharacters
      : (options[0] ?? 7),
  )
  const [state, dispatch] = useReducer(
    reduceIncrease,
    crypto.randomUUID(),
    initialIncrease,
  )
  const review = isReviewing(state.phase)
  const pending = state.phase.kind === 'submitting'
  const failure = state.phase.kind === 'error' ? state.phase.message : ''
  const notice = increaseNotice(state, billingNotice)
  const renewalCancelled = future?.renew === false
  const renewalCapacity = future?.capacity ?? characters
  const renewalInterval = future?.interval ?? interval
  const recurring = useQuery({
    ...session.billingPreviewOptions(renewalCapacity, renewalInterval),
    enabled: !renewalCancelled,
  })
  // The Characters arrive after the plan, so the link's Character is chosen
  // once it is listed, until the Account holder picks another.
  const [chosenTarget, setTargetCharacterId] = useState<string | null>(null)
  const targetCharacterId =
    chosenTarget ??
    (targets.some((target) => target.id === initialTargetCharacterId)
      ? (initialTargetCharacterId ?? '')
      : '')
  // The synchronous duplicate-submit guard; `state` updates only on render.
  const submitting = useRef(false)
  const quote = useQuery({
    ...session.increasePreviewOptions(characters),
    enabled: pendingIncrease === '',
  })
  const reviewed = quote.data
    ? reviewedQuote(state.attempt, quote.data, billingNotice)
    : null
  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (
      submitting.current ||
      pendingIncrease ||
      !quote.data ||
      quote.isError ||
      quote.isFetching
    )
      return
    if (!review) {
      dispatch({ type: 'review' })
      return
    }
    if (
      !renewalCancelled &&
      (!recurring.data || recurring.isError || recurring.isFetching)
    )
      return
    const attempt = nextAttempt(
      state.attempt,
      quote.data,
      billingNotice,
      crypto.randomUUID(),
    )
    submitting.current = true
    dispatch({ type: 'submit', attempt })
    session
      .increaseCapacity({
        characters,
        mutationKey: attempt.key,
        prorationDate: attempt.quote.proration_date,
        ...(targetCharacterId ? { targetCharacterId } : {}),
      })
      .then(
        (response) => {
          submitting.current = false
          dispatch({
            type: 'responded',
            status: response.status,
            key: crypto.randomUUID(),
          })
          if (response.status === 'completed')
            onCompleted(response.resulting_capacity)
          onChanged()
        },
        (error: unknown) => {
          submitting.current = false
          const refused =
            error instanceof ApiError &&
            error.status === 422 &&
            error.code === 'invalid_increase'
          dispatch({
            type: 'rejected',
            message: safeMessage(error),
            ...(refused ? { key: crypto.randomUUID() } : {}),
          })
          if (refused) quote.refetch().catch(() => {})
        },
      )
  }
  return (
    <form
      className="grid gap-4"
      aria-label="Add Character packs"
      onSubmit={submit}
    >
      <h3>Increase capacity</h3>
      <fieldset className="grid gap-3" disabled={pendingIncrease !== ''}>
        <legend className="font-semibold">Resulting capacity</legend>
        <div className="flex flex-wrap gap-3">
          {options.map((value) => (
            <label key={value} className="billing-capacity">
              <input
                type="radio"
                name="increase-capacity"
                checked={characters === value}
                onChange={() => {
                  setCharacters(value)
                  dispatch({ type: 'change', key: crypto.randomUUID() })
                }}
              />
              {value} Characters
            </label>
          ))}
        </div>
      </fieldset>
      {targets.length > 0 ? (
        <label className="grid gap-2">
          Assign a Character when payment confirms
          <select
            value={targetCharacterId}
            disabled={pendingIncrease !== ''}
            onChange={(event) => {
              setTargetCharacterId(event.target.value)
              dispatch({ type: 'change', key: crypto.randomUUID() })
            }}
          >
            <option value="">Leave new slots available</option>
            {targets.map((target) => (
              <option key={target.id} value={target.id}>
                {target.label}
              </option>
            ))}
          </select>
        </label>
      ) : null}
      {pendingIncrease ? null : quote.isPending ? (
        <p role="status">Checking prorated amount…</p>
      ) : quote.data ? (
        <section aria-live="polite">
          {quote.isError ? (
            <Notice tone="error">
              Quote is stale. Last received{' '}
              {new Date(quote.dataUpdatedAt).toLocaleString()}.{' '}
              {safeMessage(quote.error)}
              <button
                type="button"
                onClick={() => {
                  quote.refetch().catch(() => {})
                }}
              >
                Retry quote
              </button>
            </Notice>
          ) : null}
          <p>
            Prorated increase after credits: {money(quote.data.amount_cents)}{' '}
            for the rest of this {interval} period.
          </p>
          <p>Stripe may carry a small amount to your customer balance.</p>
          <p>
            Effective after payment confirmation. Current capacity:{' '}
            {quote.data.current_capacity}. Resulting capacity:{' '}
            {quote.data.resulting_capacity}.
          </p>
          <p>
            Current period ends{' '}
            {new Date(quote.data.period_end_ms).toLocaleDateString()}.
          </p>
          <p>
            Scheduled future:{' '}
            {quote.data.scheduled_future === null
              ? 'no change scheduled'
              : `${quote.data.scheduled_future} Character slots${quote.data.scheduled_kept_characters.length > 0 ? ` · Keeping ${quote.data.scheduled_kept_characters.map((character) => character.display_label).join(', ')}` : ''}`}
            .
          </p>
        </section>
      ) : quote.isError ? (
        <Notice tone="error">
          {safeMessage(quote.error)}{' '}
          <button
            type="button"
            onClick={() => {
              quote.refetch().catch(() => {})
            }}
          >
            Retry quote
          </button>
        </Notice>
      ) : null}
      {notice ? <Notice tone={notice.tone}>{notice.text}</Notice> : null}
      <Button
        type="submit"
        disabled={
          pendingIncrease !== '' ||
          !quote.data ||
          quote.isFetching ||
          quote.isError
        }
      >
        Review increase
      </Button>
      {review && quote.data && reviewed ? (
        <Dialog
          title="Review increase"
          pending={pending}
          onClose={() => dispatch({ type: 'close' })}
        >
          {quote.isError ? (
            <Notice tone="error">
              Quote is stale. Last received{' '}
              {new Date(quote.dataUpdatedAt).toLocaleString()}.{' '}
              {safeMessage(quote.error)}{' '}
              <Button
                variant="secondary"
                onClick={() => {
                  quote.refetch().catch(() => {})
                }}
              >
                Retry quote
              </Button>
            </Notice>
          ) : null}
          {reviewed !== quote.data ? (
            <p>Retrying your earlier payment at the amount it was quoted.</p>
          ) : null}
          <p>
            {count(reviewed.resulting_capacity)} ·{' '}
            {money(reviewed.amount_cents)} due now after credits.
          </p>
          <p>
            Effective after payment confirmation. Current period ends{' '}
            {new Date(reviewed.period_end_ms).toLocaleDateString()}.
          </p>
          {renewalCancelled ? (
            <p>
              Renewal remains cancelled. Paid access ends at the end of the
              current period.
            </p>
          ) : (
            <>
              <p>At renewal: {count(renewalCapacity)}.</p>
              {recurring.isError ? (
                <Notice tone="error">
                  Recurring price unavailable.{' '}
                  {recurring.data
                    ? 'Last received ' +
                      new Date(recurring.dataUpdatedAt).toLocaleString() +
                      '. '
                    : ''}
                  {safeMessage(recurring.error)}{' '}
                  <Button
                    variant="secondary"
                    onClick={() => {
                      recurring.refetch().catch(() => {})
                    }}
                  >
                    Retry price
                  </Button>
                </Notice>
              ) : null}
              {recurring.data ? (
                <p>
                  Recurring charge: {money(recurring.data.amount_cents)}{' '}
                  {recurring.data.interval}.
                </p>
              ) : !recurring.isError ? (
                <p role="status">Checking recurring charge…</p>
              ) : null}
            </>
          )}
          {!renewalCancelled && reviewed.scheduled_future !== null ? (
            <p>
              Scheduled capacity remains {count(reviewed.scheduled_future)} at
              renewal
              {reviewed.scheduled_kept_characters.length
                ? ' · Keeping ' +
                  reviewed.scheduled_kept_characters
                    .map((character) => character.display_label)
                    .join(', ')
                : ''}
              .
            </p>
          ) : null}
          {failure ? <Notice tone="error">{failure}</Notice> : null}
          <Button
            type="submit"
            pending={pending}
            disabled={
              pendingIncrease !== '' ||
              !quote.data ||
              quote.isFetching ||
              quote.isError ||
              (!renewalCancelled &&
                (recurring.isError || recurring.isFetching || !recurring.data))
            }
          >
            Pay {money(reviewed.amount_cents)} and enable{' '}
            {count(reviewed.resulting_capacity)}
          </Button>
        </Dialog>
      ) : null}
    </form>
  )
}

function RenewalGrace({
  session,
  deadlineMs,
  expired,
  onCheckout,
}: {
  session: AccountSession
  deadlineMs: number
  expired: boolean
  onCheckout: (url: string) => void
}) {
  const deadline = new Date(deadlineMs).toLocaleString()
  return (
    <section className="account-section" aria-label="Renewal payment">
      <h2>{expired ? 'Renewal payment overdue' : 'Renewal payment failed'}</h2>
      {expired ? (
        <Notice tone="error">
          Paid access ended on {deadline}. Your Primary character uses the free
          slot and your other Characters are inactive. Pay the overdue invoice
          to restore your previous Characters and their slots.
        </Notice>
      ) : (
        <Notice tone="error">
          Stripe could not collect your renewal. Your Characters keep paid
          access until {deadline}. Update your payment method so the invoice can
          be paid.
        </Notice>
      )}
      <Portal
        session={session}
        onCheckout={onCheckout}
        label="Update payment method"
      />
    </section>
  )
}

function Portal({
  session,
  onCheckout,
  label = 'Payment details and invoices',
}: {
  session: AccountSession
  onCheckout: (url: string) => void
  label?: string
}) {
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState('')
  const lifetime = useRef<AbortController | null>(null)
  const actionsRef = useCallback((node: HTMLDivElement | null) => {
    if (!node) return
    const controller = new AbortController()
    lifetime.current = controller
    return () => controller.abort()
  }, [])
  function open() {
    const signal = lifetime.current?.signal
    if (!signal || signal.aborted) return
    setPending(true)
    setFailure('')
    session.billingPortal().then(
      ({ url }) => {
        if (signal.aborted) return
        setPending(false)
        onCheckout(url)
      },
      (error: unknown) => {
        if (signal.aborted) return
        setPending(false)
        setFailure(safeMessage(error))
      },
    )
  }
  return (
    <div className="page-actions" ref={actionsRef}>
      <Button variant="secondary" pending={pending} onClick={open}>
        {label}
      </Button>
      {failure ? <Notice tone="error">{failure}</Notice> : null}
    </div>
  )
}

function BillingTask({
  title,
  detail,
  initiallyOpen = false,
  children,
}: {
  title: string
  detail: string
  initiallyOpen?: boolean
  children: ReactNode
}) {
  return (
    <details
      className="billing-task"
      name="billing-task"
      open={initiallyOpen || undefined}
    >
      <summary>
        <strong>{title}</strong>
        <span>{detail}</span>
        <span aria-hidden="true">↗</span>
      </summary>
      <div className="billing-editor">{children}</div>
    </details>
  )
}
