import { expect, it } from 'vitest'
import {
  initialReduction,
  openReview,
  reduceReduction,
  reductionChoice,
  type ReductionAction,
  type ReductionPreview,
  type ReductionState,
} from './reduction'

const result: ReductionPreview = {
  current_amount_cents: 200,
  current_capacity: 3,
  effective_at_ms: 1790000000000,
  future_amount_cents: 100,
  future_capacity: 1,
  future_interval: 'monthly',
  kept_characters: [],
  renew: true,
  revision: 4,
}

function run(...actions: ReductionAction[]): ReductionState {
  return actions.reduce(
    reduceReduction,
    initialReduction({ characters: 1, selected: [] }),
  )
}

function preview(state: ReductionState, clear = false): ReductionState {
  return reduceReduction(state, {
    type: 'preview',
    choice: reductionChoice(state.draft, clear, 'key-1'),
  })
}

it('rejects an over-capacity draft and retires that error when the draft changes', () => {
  const crowded = run(
    { type: 'keep', id: 'a', kept: true },
    { type: 'keep', id: 'b', kept: true },
  )
  const invalid = preview(crowded)
  expect(invalid.phase).toEqual({ kind: 'invalid' })
  expect(
    reduceReduction(invalid, { type: 'keep', id: 'b', kept: false }).phase,
  ).toEqual({ kind: 'choosing' })
  expect(
    reduceReduction(invalid, { type: 'capacity', characters: 3 }).phase,
  ).toEqual({ kind: 'choosing' })
  expect(preview(invalid, true).phase.kind).toBe('previewing')
})

it('retires failures and a saved notice when the draft changes', () => {
  const failed = reduceReduction(preview(run()), {
    type: 'preview-failed',
    version: 0,
    message: 'Unavailable',
  })
  expect(failed.phase).toEqual({
    kind: 'failed',
    message: 'Unavailable',
    review: null,
  })
  expect(
    reduceReduction(failed, { type: 'capacity', characters: 3 }).phase,
  ).toEqual({ kind: 'choosing' })
  const scheduled = [
    { type: 'previewed', version: 0, result },
    { type: 'submit' },
    { type: 'saved' },
  ] satisfies ReductionAction[]
  const done = scheduled.reduce(reduceReduction, preview(run()))
  expect(done.phase).toEqual({ kind: 'saved', clear: false })
  expect(
    reduceReduction(done, { type: 'keep', id: 'a', kept: true }).phase,
  ).toEqual({ kind: 'choosing' })
})

it('discards a preview requested for an earlier draft', () => {
  const edited = reduceReduction(preview(run()), {
    type: 'keep',
    id: 'a',
    kept: true,
  })
  expect(edited.phase.kind).toBe('previewing')
  expect(
    reduceReduction(edited, { type: 'previewed', version: 0, result }).phase,
  ).toEqual({ kind: 'choosing' })
  expect(
    reduceReduction(edited, {
      type: 'preview-failed',
      version: 0,
      message: 'Unavailable',
    }).phase,
  ).toEqual({ kind: 'choosing' })
})

it('submits the reviewed choice and keeps the review open to retry a failure', () => {
  const draft = run({ type: 'keep', id: 'a', kept: true })
  const reviewing = reduceReduction(preview(draft), {
    type: 'previewed',
    version: 1,
    result,
  })
  const review = openReview(reviewing.phase)
  expect(review?.choice).toEqual({
    characters: 1,
    selected: ['a'],
    clear: false,
    key: 'key-1',
  })
  expect(review?.result.revision).toBe(4)
  const failed = [
    { type: 'submit' },
    { type: 'rejected', message: 'Try again', stale: false },
  ] satisfies ReductionAction[]
  const retry = failed.reduce(reduceReduction, reviewing)
  expect(openReview(retry.phase)).toBe(review)
  expect(reduceReduction(retry, { type: 'submit' }).phase).toEqual({
    kind: 'submitting',
    review,
  })
})

it('retires a review whose revision the server reports stale', () => {
  const stale = [
    { type: 'previewed', version: 0, result },
    { type: 'submit' },
    { type: 'rejected', message: 'Review again', stale: true },
  ] satisfies ReductionAction[]
  const state = stale.reduce(reduceReduction, preview(run()))
  expect(state.phase).toEqual({
    kind: 'failed',
    message: 'Review again',
    review: null,
  })
  expect(reduceReduction(state, { type: 'submit' })).toBe(state)
})
