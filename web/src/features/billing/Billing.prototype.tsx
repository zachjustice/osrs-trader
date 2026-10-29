// THROWAWAY: Three billing layouts on /billing?variant=A|B|C.
// Question: can users read their plan and complete one change without scanning every form?
// Synthetic state only; the dedicated Vite harness blocks all live requests.
import { useCallback, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { Button } from '../../ui/Button'
import { PrototypeSwitcher } from '../../ui/PrototypeSwitcher'
import './billing.prototype.css'

type Capacity = 1 | 3 | 5 | 7
type Interval = 'monthly' | 'annual'
type Action = 'capacity' | 'interval' | 'cancel' | 'resume' | 'clear' | 'portal'
type Outcome = 'success' | 'pending' | 'failure'
type Future = {
  capacity: Capacity
  interval: Interval
  renew: boolean
  kept: string[]
}
type Plan = {
  paid: boolean
  assigned: number
  capacity: Capacity
  interval: Interval
  future: Future | null
  pendingCapacity: Capacity | null
  grace: 'none' | 'active' | 'expired'
}
const capacities: Capacity[] = [1, 3, 5, 7]
const characters = ['Zezima', 'Herb Runner', 'Bank Alt']
const renewal = '28 Nov 2026'
const deadline = '4 Nov 2026'
const count = (n: number) => `${n} ${n === 1 ? 'Character' : 'Characters'}`
const price = (n: number, interval: Interval) =>
  (1 + (n - 1) / 2) * (interval === 'annual' ? 10 : 1)
const money = (n: number) => `$${n.toFixed(2)}`
const recurring = (n: number, interval: Interval) =>
  `${money(price(n, interval))} / ${interval === 'annual' ? 'year' : 'month'}`
const scenarios = [
  'Paid · 3 Characters',
  'Paid · 1 Character',
  'Free',
  'Reduction scheduled',
  'Renewal cancelled',
  'Payment pending',
  'Payment failed',
  'Renewal overdue',
]
function sample(scenario: string): Plan {
  return {
    paid: scenario !== 'Free' && scenario !== 'Renewal overdue',
    assigned: ['Paid · 1 Character', 'Free', 'Renewal overdue'].includes(
      scenario,
    )
      ? 1
      : 3,
    capacity:
      scenario === 'Paid · 1 Character' ||
      scenario === 'Free' ||
      scenario === 'Renewal overdue'
        ? 1
        : 3,
    interval: 'monthly',
    future:
      scenario === 'Reduction scheduled'
        ? { capacity: 1, interval: 'monthly', renew: true, kept: ['Zezima'] }
        : scenario === 'Renewal cancelled'
          ? { capacity: 3, interval: 'monthly', renew: false, kept: [] }
          : null,
    pendingCapacity: scenario === 'Payment pending' ? 5 : null,
    grace:
      scenario === 'Payment failed'
        ? 'active'
        : scenario === 'Renewal overdue'
          ? 'expired'
          : 'none',
  }
}
function scheduled(future: Future) {
  return future.renew
    ? `${count(future.capacity)} · ${recurring(future.capacity, future.interval)}`
    : 'Paid access ends · Free tier starts'
}

function Modal({
  title,
  children,
  onClose,
}: {
  title: string
  children: ReactNode
  onClose: () => void
}) {
  const attach = useCallback((node: HTMLDialogElement | null) => {
    if (!node) return
    if (!node.open) node.showModal()
    return () => node.close()
  }, [])
  return (
    <dialog
      ref={attach}
      className="bp-modal"
      aria-labelledby="bp-dialog-title"
      onCancel={(event) => {
        event.preventDefault()
        onClose()
      }}
    >
      <div className="bp-modal-heading">
        <h2 id="bp-dialog-title">{title}</h2>
        <button
          type="button"
          className="bp-close"
          aria-label="Close dialog"
          onClick={onClose}
        >
          ×
        </button>
      </div>
      {children}
    </dialog>
  )
}

export function BillingPrototype({
  variant,
  onVariant,
}: {
  variant: string
  onVariant: (variant: string) => void
}) {
  const [scenario, setScenario] = useState(scenarios[0] ?? '')
  const [plan, setPlan] = useState<Plan>(() => sample(scenarios[0] ?? ''))
  const [action, setAction] = useState<Action | null>(null)
  const [capacity, setCapacity] = useState<Capacity>(3)
  const [interval, setInterval] = useState<Interval>('monthly')
  const [kept, setKept] = useState<string[]>(['Zezima'])
  const [step, setStep] = useState<'choose' | 'review'>('choose')
  const [outcome, setOutcome] = useState<Outcome>('success')
  const [submitting, setSubmitting] = useState(false)
  const busy = useRef(false)
  const [failure, setFailure] = useState('')
  const [success, setSuccess] = useState<{
    title: string
    detail: string
  } | null>(null)
  const focusReturn = useRef<HTMLElement | null>(null)
  const heading = useRef<HTMLHeadingElement | null>(null)
  const locked = plan.pendingCapacity !== null || plan.grace !== 'none'
  const renews = plan.future?.renew ?? true
  const future = plan.future ?? {
    capacity: plan.capacity,
    interval: plan.interval,
    renew: true,
    kept: [],
  }
  const reduction =
    action === 'capacity' && plan.paid && capacity < plan.capacity
  const increase =
    action === 'capacity' && plan.paid && capacity > plan.capacity
  const nextCapacity =
    action === 'capacity'
      ? capacity
      : action === 'clear'
        ? plan.capacity
        : future.capacity
  const nextInterval =
    action === 'interval' ? interval : plan.paid ? future.interval : interval
  // Deliberately synthetic proration: exactly half a period remains in this demo.
  const due =
    action === 'capacity'
      ? !plan.paid
        ? price(capacity, interval)
        : increase
          ? (price(capacity, plan.interval) -
              price(plan.capacity, plan.interval)) /
            2
          : 0
      : 0
  const restoreFocus = () => {
    const target = focusReturn.current?.isConnected
      ? focusReturn.current
      : heading.current
    target?.focus()
  }
  const close = () => {
    if (busy.current) return
    setAction(null)
    setFailure('')
    restoreFocus()
  }
  const open = (next: Action) => {
    focusReturn.current =
      document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null
    setCapacity(plan.capacity)
    setInterval(
      next === 'interval'
        ? future.interval === 'monthly'
          ? 'annual'
          : 'monthly'
        : plan.interval,
    )
    setKept(
      plan.future?.kept.length
        ? plan.future.kept
        : characters.slice(0, plan.assigned),
    )
    setStep(
      next === 'cancel' || next === 'resume' || next === 'clear'
        ? 'review'
        : 'choose',
    )
    setFailure('')
    setAction(next)
  }
  function reset(next: string) {
    setScenario(next)
    setPlan(sample(next))
    setAction(null)
    setSuccess(null)
    setFailure('')
    setStep('choose')
  }
  const finalLabel =
    action === 'cancel'
      ? 'Cancel renewal'
      : action === 'resume'
        ? 'Resume renewal'
        : action === 'clear'
          ? 'Keep current capacity'
          : action === 'interval'
            ? `Schedule ${interval} billing`
            : !plan.paid
              ? 'Continue to checkout'
              : reduction
                ? 'Schedule reduction'
                : `Pay ${money(due)} · Enable ${count(capacity)}`

  function confirm() {
    if (busy.current) return
    busy.current = true
    setSubmitting(true)
    setFailure('')
    window.setTimeout(() => {
      busy.current = false
      setSubmitting(false)
      if (outcome === 'failure') {
        setFailure('The change failed. Your plan is unchanged. Try again.')
        return
      }
      if (
        outcome === 'pending' &&
        action === 'capacity' &&
        (!plan.paid || increase)
      ) {
        setPlan({ ...plan, pendingCapacity: capacity })
        setAction(null)
        restoreFocus()
        return
      }
      let title = 'Change scheduled'
      let detail = ''
      if (action === 'capacity' && (!plan.paid || increase)) {
        setPlan({
          ...plan,
          paid: true,
          capacity,
          interval: plan.paid ? plan.interval : interval,
        })
        title = `You've enabled ${count(capacity)}.`
        detail = `${money(due)} paid. ${count(capacity)} can now use unlimited buy advice.`
      } else if (action === 'capacity') {
        setPlan({ ...plan, future: { ...future, capacity, kept } })
        title = 'Reduction scheduled.'
        detail = `${count(capacity)} from ${renewal}. Keeping ${kept.length ? kept.join(', ') : 'no Characters'}. Your current access continues until then.`
      } else if (action === 'interval') {
        setPlan({ ...plan, future: { ...future, interval } })
        title = `${interval === 'annual' ? 'Annual' : 'Monthly'} billing scheduled.`
        detail = `${recurring(future.capacity, interval)} from ${renewal}.${!renews ? ' Renewal remains cancelled.' : ''}`
      } else if (action === 'cancel' || action === 'resume') {
        setPlan({ ...plan, future: { ...future, renew: action === 'resume' } })
        title = action === 'cancel' ? 'Renewal cancelled.' : 'Renewal resumed.'
        detail =
          action === 'cancel'
            ? `Paid access ends ${renewal}. Zezima keeps free access; other Characters become inactive. Your history stays available.`
            : `${count(future.capacity)} renews ${renewal} at ${recurring(future.capacity, future.interval)}.`
      } else if (action === 'clear') {
        setPlan({
          ...plan,
          future: { ...future, capacity: plan.capacity, kept: [] },
        })
        title = 'Reduction removed.'
        detail = `${count(plan.capacity)} remains on your plan. ${recurring(plan.capacity, future.interval)} at renewal.`
      }
      setAction(null)
      setSuccess({ title, detail })
    }, 850)
  }

  const status =
    plan.grace === 'expired'
      ? 'Overdue'
      : plan.grace === 'active'
        ? 'Payment failed'
        : plan.pendingCapacity
          ? 'Payment pending'
          : !renews
            ? 'Ends 28 Nov'
            : plan.paid
              ? 'Active'
              : 'Free'
  const editorTitle =
    action === 'capacity'
      ? plan.paid
        ? 'Change capacity'
        : 'Choose your plan'
      : action === 'interval'
        ? 'Billing schedule'
        : action === 'cancel'
          ? 'Cancel renewal?'
          : action === 'resume'
            ? 'Resume renewal?'
            : action === 'clear'
              ? 'Remove scheduled reduction?'
              : 'Payment details & invoices'
  const chooseCapacity = (
    <fieldset className="bp-fieldset">
      <legend>Total Characters</legend>
      <div className="bp-capacities">
        {capacities.map((n) => (
          <label
            key={n}
            className={capacity === n ? 'bp-choice selected' : 'bp-choice'}
          >
            <span>
              <input
                type="radio"
                name="capacity"
                value={n}
                checked={capacity === n}
                onChange={() => {
                  setCapacity(n)
                  setKept(kept.slice(0, n))
                }}
              />
              <strong>{count(n)}</strong>
            </span>
            <span className="bp-muted">
              {recurring(n, plan.paid ? plan.interval : interval)}
            </span>
          </label>
        ))}
      </div>
    </fieldset>
  )
  const chooseInterval = (
    <fieldset className="bp-fieldset">
      <legend>Pay</legend>
      <div className="bp-intervals">
        {(['monthly', 'annual'] as const).map((value) => (
          <label
            key={value}
            className={interval === value ? 'bp-choice selected' : 'bp-choice'}
          >
            <span>
              <input
                type="radio"
                name="interval"
                checked={interval === value}
                onChange={() => setInterval(value)}
              />
              <strong>{value === 'monthly' ? 'Monthly' : 'Annually'}</strong>
            </span>
            <span className="bp-muted">
              {recurring(
                action === 'interval' ? future.capacity : capacity,
                value,
              )}
              {value === 'annual' ? ' · 2 months free' : ''}
            </span>
          </label>
        ))}
      </div>
    </fieldset>
  )
  const editor = (
    <div className="bp-editor">
      {action === 'portal' ? (
        <>
          <p>Update your payment method or download invoices in Stripe.</p>
          <div className="bp-prototype-boundary">
            <strong>Prototype · Stripe handoff</strong>
            <p>The live page opens the billing portal here.</p>
          </div>
          {plan.grace !== 'none' ? (
            <Button
              onClick={() => {
                setPlan({
                  ...plan,
                  paid: true,
                  capacity: 3,
                  assigned: 3,
                  grace: 'none',
                })
                setAction(null)
                setSuccess({
                  title: 'Payment received.',
                  detail:
                    'Paid access restored for Zezima, Herb Runner and Bank Alt.',
                })
              }}
            >
              Simulate paid invoice
            </Button>
          ) : (
            <Button onClick={close}>Return to billing</Button>
          )}
        </>
      ) : (
        <>
          {step === 'choose' ? (
            <>
              {action === 'capacity' ? chooseCapacity : null}
              {action === 'interval' || !plan.paid ? chooseInterval : null}
              {!plan.paid ? (
                <p className="bp-muted">
                  Unlimited buy advice. Paid capacity replaces your free
                  Character slot.
                </p>
              ) : null}
              {reduction ? (
                <fieldset className="bp-fieldset">
                  <legend>Keep up to {count(capacity)}</legend>
                  {characters.slice(0, plan.assigned).map((name) => (
                    <label className="bp-keep" key={name}>
                      <input
                        type="checkbox"
                        checked={kept.includes(name)}
                        disabled={
                          !kept.includes(name) && kept.length >= capacity
                        }
                        onChange={(event) =>
                          setKept(
                            event.target.checked
                              ? [...kept, name]
                              : kept.filter((item) => item !== name),
                          )
                        }
                      />
                      {name}
                      {name === 'Zezima' ? (
                        <span className="bp-muted">Primary</span>
                      ) : null}
                    </label>
                  ))}
                  <p className="bp-muted">
                    Other Characters become inactive on {renewal}. Their history
                    stays available.
                  </p>
                </fieldset>
              ) : null}
              <div className="bp-buttons">
                <Button
                  disabled={
                    (action === 'capacity' &&
                      plan.paid &&
                      capacity === plan.capacity) ||
                    (action === 'interval' && interval === future.interval)
                  }
                  onClick={() => setStep('review')}
                >
                  Review change
                </Button>
                <Button variant="secondary" onClick={close}>
                  Back
                </Button>
              </div>
            </>
          ) : (
            <>
              <div
                className="bp-review"
                tabIndex={-1}
                ref={(node) => node?.focus()}
              >
                <p className="eyebrow">
                  {action === 'cancel' ||
                  action === 'resume' ||
                  action === 'clear'
                    ? 'REVIEW'
                    : 'REVIEW CHANGE'}
                </p>
                <h3>
                  {action === 'cancel'
                    ? 'Paid access ends 28 Nov'
                    : action === 'resume'
                      ? `${count(future.capacity)} will renew`
                      : count(nextCapacity)}
                </h3>
                <dl className="bp-lines">
                  <div>
                    <dt>Due now</dt>
                    <dd>{money(due)}</dd>
                  </div>
                  <div>
                    <dt>
                      {action === 'cancel'
                        ? 'After cancellation'
                        : 'Recurring price'}
                    </dt>
                    <dd>
                      {action === 'cancel'
                        ? '$0 · Free tier'
                        : recurring(
                            nextCapacity,
                            increase ? plan.interval : nextInterval,
                          )}
                    </dd>
                  </div>
                  <div>
                    <dt>Effective</dt>
                    <dd>
                      {action === 'capacity' && (!plan.paid || increase)
                        ? 'After payment confirms'
                        : renewal}
                    </dd>
                  </div>
                </dl>
                {increase ? (
                  <p className="bp-muted">
                    {money(due)} covers the rest of this billing period. New
                    slots start empty.
                  </p>
                ) : null}
                {action === 'capacity' && !plan.paid ? (
                  <p className="bp-muted">
                    Your first payment is {money(due)} in Stripe Checkout.
                  </p>
                ) : null}
                {reduction ? (
                  <>
                    <p>
                      Keeping: {kept.length ? kept.join(', ') : 'no Characters'}
                      .
                    </p>
                    <p className="bp-muted">
                      Other Characters become inactive on {renewal}; their
                      history stays available.
                    </p>
                    <p className="bp-muted">
                      Moving a kept Character into a slot last held by another
                      starts a 30-day reassignment cooldown.
                    </p>
                  </>
                ) : null}
                {action === 'cancel' ? (
                  <p>
                    Zezima keeps free access.
                    {plan.assigned > 1
                      ? ` ${characters.slice(1, plan.assigned).join(' and ')} become inactive.`
                      : ''}{' '}
                    All trading history stays available.
                  </p>
                ) : null}
                {!renews && action !== 'resume' ? (
                  <p className="bp-muted">
                    Renewal remains cancelled. This price applies only if you
                    resume renewal.
                  </p>
                ) : null}
                {plan.future && increase ? (
                  <p className="bp-scheduled-inline">
                    {renewal}: {scheduled(plan.future)}
                    {plan.future.kept.length
                      ? ` · Keeping ${plan.future.kept.join(', ')}`
                      : ''}
                    .
                  </p>
                ) : null}
                {action === 'interval' && plan.future?.kept.length ? (
                  <p>Keeping: {plan.future.kept.join(', ')}.</p>
                ) : null}
              </div>
              {failure ? (
                <p className="bp-error" role="alert">
                  {failure}
                </p>
              ) : null}
              {submitting ? (
                <p role="status" className="bp-progress">
                  {due ? 'Confirming payment…' : 'Saving your change…'}
                </p>
              ) : null}
              <div className="bp-buttons">
                <Button pending={submitting} onClick={confirm}>
                  {submitting ? 'Please wait…' : finalLabel}
                </Button>
                <Button
                  variant="secondary"
                  disabled={submitting}
                  onClick={() =>
                    action === 'capacity' || action === 'interval'
                      ? setStep('choose')
                      : close()
                  }
                >
                  {action === 'capacity' || action === 'interval'
                    ? 'Edit'
                    : 'Keep current plan'}
                </Button>
              </div>
            </>
          )}
        </>
      )}
    </div>
  )
  const notice =
    plan.grace !== 'none' ? (
      <section className="bp-alert" aria-label="Payment problem">
        <div>
          <strong>
            {plan.grace === 'active'
              ? 'Your renewal payment failed.'
              : 'Paid access has ended.'}
          </strong>
          <p>
            {plan.grace === 'active'
              ? `Update your payment method by ${deadline} to keep paid access.`
              : 'Zezima has free access. Pay the overdue invoice to restore your 3 Characters.'}
          </p>
        </div>
        <Button onClick={() => open('portal')}>
          {plan.grace === 'active'
            ? 'Update payment method'
            : 'Pay overdue invoice'}
        </Button>
      </section>
    ) : plan.pendingCapacity ? (
      <section className="bp-pending" role="status">
        <strong>Payment pending for {count(plan.pendingCapacity)}.</strong>
        <p>
          {plan.paid
            ? `Your current ${count(plan.capacity)} remain available.`
            : 'Your free access continues.'}{' '}
          Capacity updates after payment confirms.
        </p>
      </section>
    ) : null
  const scheduledNotice = plan.future ? (
    <section className="bp-scheduled">
      <div>
        <span className="eyebrow">
          {renews ? 'NEXT CHANGE' : 'RENEWAL CANCELLED'} · {renewal}
        </span>
        <p>{scheduled(plan.future)}</p>
        {plan.future.kept.length ? (
          <span className="bp-muted">
            Keeping {plan.future.kept.join(', ')}
          </span>
        ) : null}
      </div>
      {!locked ? (
        <button
          className="bp-link"
          onClick={() =>
            open(
              !renews
                ? 'resume'
                : plan.future && plan.future.capacity < plan.capacity
                  ? 'clear'
                  : 'interval',
            )
          }
        >
          {!renews
            ? 'Resume renewal'
            : plan.future.capacity < plan.capacity
              ? 'Remove reduction'
              : 'Edit schedule'}
        </button>
      ) : null}
    </section>
  ) : null
  const facts = (
    <dl className="bp-facts">
      <div>
        <dt>Current plan</dt>
        <dd>{plan.paid ? count(plan.capacity) : 'Free tier'}</dd>
        <span>
          {plan.paid
            ? 'Unlimited buy advice'
            : '1 Character · 10 buy suggestions / 24h'}
        </span>
      </div>
      <div>
        <dt>{plan.paid ? 'Recurring price' : 'Price'}</dt>
        <dd>{plan.paid ? recurring(plan.capacity, plan.interval) : '$0'}</dd>
        <span>
          {plan.paid
            ? `${plan.interval === 'monthly' ? 'Monthly' : 'Annual'} billing`
            : 'No payment method needed'}
        </span>
      </div>
      <div>
        <dt>
          {!renews
            ? 'Paid until'
            : plan.grace !== 'none'
              ? 'Payment deadline'
              : plan.paid
                ? 'Next renewal'
                : 'Upgrade when ready'}
        </dt>
        <dd>
          {plan.grace !== 'none'
            ? deadline
            : plan.paid
              ? renewal
              : 'From $1 / month'}
        </dd>
        <span>
          {plan.paid
            ? `${plan.assigned} of ${plan.capacity} Characters active`
            : 'Unlimited buy advice on paid plans'}
        </span>
      </div>
    </dl>
  )
  const characterList = (
    <div className="bp-character-list">
      <div className="bp-section-heading">
        <h2>Your Characters</h2>
        <span className="bp-muted">
          {plan.assigned} / {plan.capacity} active
        </span>
      </div>
      {characters.map((name, index) => (
        <div className="bp-character" key={name}>
          <span className="bp-avatar" aria-hidden="true">
            {name.slice(0, 1)}
          </span>
          <span>
            {name}
            {index === 0 ? <small>Primary character</small> : null}
          </span>
          <span className={index < plan.assigned ? 'bp-active' : 'bp-muted'}>
            {index < plan.assigned ? 'Active' : 'Inactive'}
          </span>
        </div>
      ))}
      <p className="bp-muted">
        {plan.paid
          ? 'Empty purchased slots stay billed.'
          : 'Your Primary character has free access.'}
      </p>
    </div>
  )
  const actionRow = (key: Action, title: string, detail: string) => (
    <button
      className="bp-action-row"
      disabled={locked && key !== 'portal'}
      onClick={() => open(key)}
    >
      <span>
        <strong>{title}</strong>
        <small>{detail}</small>
      </span>
      <span aria-hidden="true">↗</span>
    </button>
  )
  const shared = {
    facts,
    scheduledNotice,
    characterList,
    actionRow,
    paid: plan.paid,
    renews,
  }
  return (
    <section
      className={`bp-page bp-variant-${variant}`}
      aria-labelledby="bp-title"
    >
      <header className="bp-heading">
        <div>
          <p className="eyebrow">ACCOUNT / BILLING</p>
          <h1 id="bp-title" ref={heading} tabIndex={-1}>
            Your plan
          </h1>
        </div>
        <span className={`bp-badge ${locked ? 'bp-badge-warn' : ''}`}>
          <span aria-hidden="true">●</span> {status}
        </span>
      </header>
      {notice}
      {variant === 'A' ? (
        <VariantA {...shared} />
      ) : variant === 'B' ? (
        <VariantB
          {...shared}
          action={action}
          editor={editor}
          editorTitle={editorTitle}
        />
      ) : (
        <VariantC
          {...shared}
          action={action}
          editor={editor}
          editorTitle={editorTitle}
        />
      )}
      {action &&
      (variant === 'A' || action === 'portal' || step === 'review') ? (
        <Modal title={editorTitle} onClose={close}>
          {editor}
        </Modal>
      ) : null}
      {success ? (
        <Modal
          title={success.title}
          onClose={() => {
            setSuccess(null)
            restoreFocus()
          }}
        >
          <div className="bp-success-mark" aria-hidden="true">
            ✓
          </div>
          <p role="status">{success.detail}</p>
          {plan.future ? (
            <p className="bp-muted">
              {renewal}: {scheduled(plan.future)}.
            </p>
          ) : null}
          <Button
            onClick={() => {
              setSuccess(null)
              restoreFocus()
            }}
          >
            Done
          </Button>
        </Modal>
      ) : null}
      <PrototypeSwitcher
        variant={variant}
        onVariant={(next) => {
          setAction(null)
          setFailure('')
          onVariant(next)
        }}
        disabled={submitting}
      >
        <label>
          Scenario
          <select
            aria-label="Prototype scenario"
            value={scenario}
            disabled={submitting}
            onChange={(event) => reset(event.target.value)}
          >
            {scenarios.map((name) => (
              <option key={name}>{name}</option>
            ))}
          </select>
        </label>
        <label>
          Response
          <select
            aria-label="Simulated response"
            value={outcome}
            disabled={submitting}
            onChange={(event) => {
              const next = event.target.value
              if (
                next === 'success' ||
                next === 'pending' ||
                next === 'failure'
              )
                setOutcome(next)
            }}
          >
            <option value="success">Success</option>
            <option value="pending">Pending payment</option>
            <option value="failure">Failure</option>
          </select>
        </label>
        <button
          className="bp-tool-button"
          disabled={submitting}
          onClick={() => reset(scenario)}
        >
          Reset
        </button>
        <details className="bp-state">
          <summary>State</summary>
          <pre>
            {JSON.stringify(
              {
                variant,
                scenario,
                plan,
                action,
                step,
                selected: { capacity, interval, kept },
                outcome,
                submitting,
                failure,
                success,
                simulatedProration: 'half a period',
              },
              null,
              2,
            )}
          </pre>
          {plan.pendingCapacity ? (
            <button
              onClick={() => {
                const enabled = plan.pendingCapacity
                if (!enabled) return
                setPlan({
                  ...plan,
                  paid: true,
                  capacity: enabled,
                  pendingCapacity: null,
                })
                setSuccess({
                  title: `You've enabled ${count(enabled)}.`,
                  detail:
                    'Payment confirmed. Your Characters can now use unlimited buy advice.',
                })
              }}
            >
              Simulate payment confirmed
            </button>
          ) : null}
        </details>
      </PrototypeSwitcher>
    </section>
  )
}

type VariantProps = {
  facts: ReactNode
  scheduledNotice: ReactNode
  characterList: ReactNode
  actionRow: (key: Action, title: string, detail: string) => ReactNode
  paid: boolean
  renews: boolean
}
export function VariantA({
  facts,
  scheduledNotice,
  characterList,
  actionRow,
  paid,
  renews,
}: VariantProps) {
  return (
    <>
      <section className="bp-summary">
        {facts}
        {scheduledNotice}
      </section>
      <div className="bp-overview-columns">
        <section>
          <h2 className="bp-section-title">Manage plan</h2>
          {actionRow(
            'capacity',
            paid ? 'Change capacity' : 'Upgrade',
            paid
              ? 'Add or reduce Characters'
              : 'Unlimited buy advice, from $1 / month',
          )}
          {paid
            ? actionRow('interval', 'Billing schedule', 'Monthly or annual')
            : null}
          {paid
            ? actionRow(
                'portal',
                'Payment details & invoices',
                'Manage in Stripe',
              )
            : null}
          {paid
            ? actionRow(
                renews ? 'cancel' : 'resume',
                renews ? 'Cancel renewal' : 'Resume renewal',
                renews
                  ? 'Keep access through your paid period'
                  : 'Keep your plan after this period',
              )
            : null}
        </section>
        {characterList}
      </div>
    </>
  )
}
export function VariantB({
  facts,
  scheduledNotice,
  actionRow,
  paid,
  renews,
  action,
  editor,
  editorTitle,
}: VariantProps & {
  action: Action | null
  editor: ReactNode
  editorTitle: string
}) {
  return (
    <>
      <section className="bp-ledger-summary">{facts}</section>
      {scheduledNotice}
      <section className="bp-ledger">
        <h2>Plan settings</h2>
        {actionRow(
          'capacity',
          'Character capacity',
          paid
            ? 'Add now or reduce at renewal'
            : 'Upgrade for unlimited buy advice',
        )}
        {action === 'capacity' ? (
          <div className="bp-inline-editor">
            <h3>{editorTitle}</h3>
            {editor}
          </div>
        ) : null}
        {paid
          ? actionRow('interval', 'Billing schedule', 'Pay monthly or annually')
          : null}
        {action === 'interval' ? (
          <div className="bp-inline-editor">
            <h3>{editorTitle}</h3>
            {editor}
          </div>
        ) : null}
        {paid
          ? actionRow('portal', 'Payment details & invoices', 'Open Stripe')
          : null}
        {paid
          ? actionRow(
              renews ? 'cancel' : 'resume',
              'Renewal',
              renews
                ? 'Automatic · cancel anytime'
                : 'Cancelled · resume anytime',
            )
          : null}
      </section>
    </>
  )
}
export function VariantC({
  facts,
  scheduledNotice,
  actionRow,
  paid,
  renews,
  action,
  editor,
  editorTitle,
}: VariantProps & {
  action: Action | null
  editor: ReactNode
  editorTitle: string
}) {
  return (
    <div className="bp-workspace">
      <aside className="bp-sidebar">
        {facts}
        {scheduledNotice}
        {paid ? actionRow('portal', 'Payment & invoices', 'Open Stripe') : null}
        {paid
          ? actionRow(
              renews ? 'cancel' : 'resume',
              renews ? 'Cancel renewal' : 'Resume renewal',
              'Manage renewal',
            )
          : null}
      </aside>
      <section className="bp-workbench">
        <p className="eyebrow">MANAGE PLAN</p>
        <h2>
          {action === 'capacity' || action === 'interval'
            ? editorTitle
            : 'What would you like to change?'}
        </h2>
        <div className="bp-editor-nav">
          {actionRow(
            'capacity',
            'Characters',
            paid ? 'Add or reduce capacity' : 'Choose a paid plan',
          )}
          {paid
            ? actionRow('interval', 'Billing schedule', 'Monthly or annual')
            : null}
        </div>
        {action === 'capacity' || action === 'interval' ? (
          editor
        ) : (
          <p className="bp-muted">
            Choose a change to see the price and when it takes effect.
          </p>
        )}
      </section>
    </div>
  )
}
