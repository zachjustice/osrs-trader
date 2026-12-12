// The capacity-increase form's state. The outcome comes from the server's
// response status and the Account's billing notice; every message is derived
// from it, so rewording one never changes which notice or tone is shown.

export type IncreaseOutcome = 'completed' | 'pending' | 'failed'

export type IncreasePhase =
  | { kind: 'choosing' }
  | { kind: 'reviewing' }
  | { kind: 'submitting' }
  | { kind: 'settled'; outcome: IncreaseOutcome }
  // A request failure keeps the review open so it can be retried there.
  | { kind: 'error'; message: string; reviewing: boolean }

// The attempt an increase is submitted under. A pending or uncertain attempt
// is retried under the same key and proration date so the server recognizes
// it; anything else starts a new attempt.
export type IncreaseAttempt = {
  key: string
  prorationDate: number | null
  // The server last answered this attempt with a pending invoice.
  pending: boolean
}

export type IncreaseState = { phase: IncreasePhase; attempt: IncreaseAttempt }

// Keys come from the caller so the reducer stays pure.
export type IncreaseAction =
  | { type: 'review' }
  | { type: 'close' }
  | { type: 'change'; key: string }
  | { type: 'submit'; attempt: IncreaseAttempt }
  | { type: 'responded'; status: IncreaseOutcome; key: string }
  // `key` replaces an attempt the server refused; without it the outcome is
  // uncertain and the attempt is kept.
  | { type: 'rejected'; message: string; key?: string }

const fresh = (key: string): IncreaseAttempt => ({
  key,
  prorationDate: null,
  pending: false,
})

export function initialIncrease(key: string): IncreaseState {
  return { phase: { kind: 'choosing' }, attempt: fresh(key) }
}

// Whether the review is open; a submission is made from it.
export function isReviewing(phase: IncreasePhase) {
  return (
    phase.kind === 'reviewing' ||
    phase.kind === 'submitting' ||
    (phase.kind === 'error' && phase.reviewing)
  )
}

// A pending invoice the Account later reports as failed will not complete, so
// its retry needs a new attempt.
export function nextAttempt(
  attempt: IncreaseAttempt,
  quoteDate: number,
  billingNotice: string,
  freshKey: string,
): IncreaseAttempt & { prorationDate: number } {
  if (attempt.pending && billingNotice === 'payment_failed')
    return { key: freshKey, prorationDate: quoteDate, pending: false }
  return { ...attempt, prorationDate: attempt.prorationDate ?? quoteDate }
}

export function reduceIncrease(
  state: IncreaseState,
  action: IncreaseAction,
): IncreaseState {
  switch (action.type) {
    case 'review':
      return state.phase.kind === 'submitting'
        ? state
        : { ...state, phase: { kind: 'reviewing' } }
    case 'close':
      if (state.phase.kind === 'reviewing')
        return { ...state, phase: { kind: 'choosing' } }
      if (state.phase.kind === 'error' && state.phase.reviewing)
        return { ...state, phase: { ...state.phase, reviewing: false } }
      return state
    case 'change':
      return {
        phase:
          state.phase.kind === 'error' ? { kind: 'choosing' } : state.phase,
        attempt: fresh(action.key),
      }
    case 'submit':
      return { phase: { kind: 'submitting' }, attempt: action.attempt }
    case 'responded':
      return {
        phase: { kind: 'settled', outcome: action.status },
        attempt:
          action.status === 'pending'
            ? { ...state.attempt, pending: true }
            : fresh(action.key),
      }
    case 'rejected':
      return {
        phase: { kind: 'error', message: action.message, reviewing: true },
        attempt: action.key === undefined ? state.attempt : fresh(action.key),
      }
  }
}

export const increaseMessages: Record<IncreaseOutcome, string> = {
  completed: 'Payment confirmed. Your additional Character slots are ready.',
  pending:
    'Payment pending. Your current Character slots remain available while Stripe confirms the invoice.',
  failed:
    'Payment failed. Your current Character slots remain available. Try again.',
}

const outcomeTone = {
  completed: 'success',
  pending: 'info',
  failed: 'error',
} as const

// The notice shown with the form, outside the review. A pending increase that
// the Account later reports as failed is left to the Account's notice.
export function increaseNotice(
  state: IncreaseState,
  billingNotice: string,
  messages: Record<IncreaseOutcome, string> = increaseMessages,
): { tone: 'info' | 'success' | 'error'; text: string } | null {
  const { phase } = state
  if (phase.kind === 'error')
    return phase.reviewing ? null : { tone: 'error', text: phase.message }
  if (phase.kind !== 'settled') return null
  if (phase.outcome === 'pending' && billingNotice === 'payment_failed')
    return null
  return { tone: outcomeTone[phase.outcome], text: messages[phase.outcome] }
}
