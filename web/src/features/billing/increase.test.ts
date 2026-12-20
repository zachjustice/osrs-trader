import { expect, it } from 'vitest'
import {
  increaseMessages,
  increaseNotice,
  initialIncrease,
  isReviewing,
  nextAttempt,
  reduceIncrease,
  reviewedQuote,
  type IncreaseAction,
  type IncreaseQuote,
  type IncreaseState,
} from './increase'

function quoted(prorationDate: number, amountCents: number): IncreaseQuote {
  return {
    amount_cents: amountCents,
    proration_date: prorationDate,
    currency: 'usd',
    effective: 'after payment confirmation',
    current_capacity: 1,
    resulting_capacity: 3,
    period_end_ms: 1790000000000,
    interval: 'monthly',
    scheduled_future: null,
    scheduled_kept_characters: [],
  }
}

const quoteA = quoted(1790000000, 100)
const quoteB = quoted(1790000601, 250)

function run(...actions: IncreaseAction[]): IncreaseState {
  return actions.reduce(reduceIncrease, initialIncrease('key-1'))
}

function submitted(
  state: IncreaseState,
  billingNotice = '',
  freshKey = 'key-fresh',
  quote = quoteA,
): IncreaseState {
  return reduceIncrease(state, {
    type: 'submit',
    attempt: nextAttempt(state.attempt, quote, billingNotice, freshKey),
  })
}

it('reviews before submitting and returns to choosing when the review closes', () => {
  const reviewing = run({ type: 'review' })
  expect(isReviewing(reviewing.phase)).toBe(true)
  expect(reduceIncrease(reviewing, { type: 'close' }).phase).toEqual({
    kind: 'choosing',
  })
})

it('settles on the server status, keeping a pending attempt and starting a new one otherwise', () => {
  const sent = submitted(run({ type: 'review' }))
  expect(sent.phase).toEqual({ kind: 'submitting' })
  expect(sent.attempt).toEqual({
    key: 'key-1',
    quote: quoteA,
    pending: false,
  })
  const pending = reduceIncrease(sent, {
    type: 'responded',
    status: 'pending',
    key: 'key-2',
  })
  expect(pending.phase).toEqual({ kind: 'settled', outcome: 'pending' })
  expect(pending.attempt).toEqual({
    key: 'key-1',
    quote: quoteA,
    pending: true,
  })
  for (const status of ['completed', 'failed'] as const) {
    const settled = reduceIncrease(sent, {
      type: 'responded',
      status,
      key: 'key-2',
    })
    expect(settled.phase).toEqual({ kind: 'settled', outcome: status })
    expect(settled.attempt).toEqual({
      key: 'key-2',
      quote: null,
      pending: false,
    })
  }
})

it('retries a pending attempt under its key until the Account reports the payment failed', () => {
  const pending = reduceIncrease(submitted(run({ type: 'review' })), {
    type: 'responded',
    status: 'pending',
    key: 'unused',
  })
  expect(submitted(pending).attempt.key).toBe('key-1')
  const retried = submitted(pending, 'payment_failed', 'key-retry')
  expect(retried.attempt).toEqual({
    key: 'key-retry',
    quote: quoteA,
    pending: false,
  })
})

it('keeps an uncertain attempt for its retry and replaces a refused one', () => {
  const sent = submitted(run({ type: 'review' }))
  const lost = reduceIncrease(sent, { type: 'rejected', message: 'lost' })
  expect(lost.phase).toEqual({
    kind: 'error',
    message: 'lost',
    reviewing: true,
  })
  expect(lost.attempt.key).toBe('key-1')
  const refused = reduceIncrease(sent, {
    type: 'rejected',
    message: 'expired',
    key: 'key-2',
  })
  expect(refused.attempt).toEqual({
    key: 'key-2',
    quote: null,
    pending: false,
  })
  const closed = reduceIncrease(lost, { type: 'close' })
  expect(closed.phase).toEqual({
    kind: 'error',
    message: 'lost',
    reviewing: false,
  })
  expect(isReviewing(closed.phase)).toBe(false)
})

it('retries an uncertain attempt with the quote it showed, and shows a new attempt its own quote', () => {
  const lost = reduceIncrease(submitted(run({ type: 'review' })), {
    type: 'rejected',
    message: 'lost',
  })
  expect(reviewedQuote(lost.attempt, quoteB, '')).toBe(quoteA)
  const retried = submitted(lost, '', 'key-fresh', quoteB)
  expect(retried.attempt).toEqual({
    key: 'key-1',
    quote: quoteA,
    pending: false,
  })
  const refused = reduceIncrease(submitted(run({ type: 'review' })), {
    type: 'rejected',
    message: 'expired',
    key: 'key-2',
  })
  expect(reviewedQuote(refused.attempt, quoteB, '')).toBe(quoteB)
  expect(submitted(refused, '', 'key-fresh', quoteB).attempt).toEqual({
    key: 'key-2',
    quote: quoteB,
    pending: false,
  })
  const pending = reduceIncrease(submitted(run({ type: 'review' })), {
    type: 'responded',
    status: 'pending',
    key: 'unused',
  })
  expect(reviewedQuote(pending.attempt, quoteB, '')).toBe(quoteA)
  expect(reviewedQuote(pending.attempt, quoteB, 'payment_failed')).toBe(quoteB)
  expect(
    submitted(pending, 'payment_failed', 'key-retry', quoteB).attempt,
  ).toEqual({ key: 'key-retry', quote: quoteB, pending: false })
})

it('starts a new attempt and clears an error when the input changes', () => {
  const lost = reduceIncrease(submitted(run({ type: 'review' })), {
    type: 'rejected',
    message: 'lost',
  })
  const changed = reduceIncrease(reduceIncrease(lost, { type: 'close' }), {
    type: 'change',
    key: 'key-2',
  })
  expect(changed).toEqual({
    phase: { kind: 'choosing' },
    attempt: { key: 'key-2', quote: null, pending: false },
  })
})

it('ignores review and close while a submission is in flight', () => {
  const sent = submitted(run({ type: 'review' }))
  expect(isReviewing(sent.phase)).toBe(true)
  expect(reduceIncrease(sent, { type: 'close' })).toBe(sent)
  expect(reduceIncrease(sent, { type: 'review' })).toBe(sent)
})

function settledOn(status: 'completed' | 'pending' | 'failed') {
  return reduceIncrease(submitted(run({ type: 'review' })), {
    type: 'responded',
    status,
    key: 'key-2',
  })
}

it('derives the notice and its tone from the response status, whatever the wording', () => {
  // Each message claims a different outcome than its own, so a notice chosen
  // by reading its text would pick the wrong tone.
  const reworded = {
    completed: 'Payment failed? No: the slots are ready.',
    pending: 'Payment failed. Just kidding, still waiting.',
    failed: 'Payment pending. Actually it failed.',
  }
  for (const messages of [increaseMessages, reworded]) {
    expect(increaseNotice(settledOn('completed'), '', messages)).toEqual({
      tone: 'success',
      text: messages.completed,
    })
    expect(increaseNotice(settledOn('pending'), '', messages)).toEqual({
      tone: 'info',
      text: messages.pending,
    })
    expect(increaseNotice(settledOn('failed'), '', messages)).toEqual({
      tone: 'error',
      text: messages.failed,
    })
  }
})

it('leaves a pending increase that later failed to the Account notice', () => {
  expect(increaseNotice(settledOn('pending'), 'payment_failed')).toBeNull()
  expect(increaseNotice(settledOn('failed'), 'payment_failed')?.tone).toBe(
    'error',
  )
})

it('shows a request failure only outside the review', () => {
  const lost = reduceIncrease(submitted(run({ type: 'review' })), {
    type: 'rejected',
    message: 'lost',
  })
  expect(increaseNotice(lost, '')).toBeNull()
  expect(increaseNotice(reduceIncrease(lost, { type: 'close' }), '')).toEqual({
    tone: 'error',
    text: 'lost',
  })
  expect(increaseNotice(run(), '')).toBeNull()
})
