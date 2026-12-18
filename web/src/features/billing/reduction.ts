// The capacity-reduction control's state. The draft owns its validation and
// any review captured from it: an edit retires feedback about the previous
// draft, and a preview requested for an earlier draft is discarded.

import type { AccountSession } from '../../infrastructure/session'

export type ReductionPreview = Awaited<
  ReturnType<AccountSession['previewReduction']>
>

export type ReductionDraft = { characters: number; selected: string[] }

// What a review was requested for; `key` identifies its submission.
export type ReductionChoice = ReductionDraft & { clear: boolean; key: string }

export type ReductionReview = {
  result: ReductionPreview
  choice: ReductionChoice
}

export type ReductionPhase =
  | { kind: 'choosing' }
  // The draft keeps more Characters than its capacity.
  | { kind: 'invalid' }
  | { kind: 'previewing'; version: number; choice: ReductionChoice }
  | { kind: 'reviewing'; review: ReductionReview }
  | { kind: 'submitting'; review: ReductionReview }
  | { kind: 'saved'; clear: boolean }
  // A failure keeps the review open when it can be retried there.
  | { kind: 'failed'; message: string; review: ReductionReview | null }

// `version` counts draft edits, so a preview knows which draft it describes.
export type ReductionState = {
  draft: ReductionDraft
  version: number
  phase: ReductionPhase
}

// Keys come from the caller so the reducer stays pure.
export type ReductionAction =
  | { type: 'capacity'; characters: number }
  | { type: 'keep'; id: string; kept: boolean }
  | { type: 'preview'; choice: ReductionChoice }
  | { type: 'previewed'; version: number; result: ReductionPreview }
  | { type: 'preview-failed'; version: number; message: string }
  | { type: 'close' }
  | { type: 'submit' }
  | { type: 'saved' }
  // A stale revision retires the review; any other failure keeps it.
  | { type: 'rejected'; message: string; stale: boolean }

export function initialReduction(draft: ReductionDraft): ReductionState {
  return { draft, version: 0, phase: { kind: 'choosing' } }
}

export function reductionChoice(
  draft: ReductionDraft,
  clear: boolean,
  key: string,
): ReductionChoice {
  return clear
    ? { characters: 0, selected: [], clear, key }
    : {
        characters: draft.characters,
        selected: [...draft.selected],
        clear,
        key,
      }
}

// Clearing a scheduled reduction keeps nothing, so it is always valid.
export function exceedsCapacity(choice: ReductionChoice) {
  return !choice.clear && choice.selected.length > choice.characters
}

export function isBusy(phase: ReductionPhase) {
  return phase.kind === 'previewing' || phase.kind === 'submitting'
}

export function openReview(phase: ReductionPhase): ReductionReview | null {
  if (phase.kind === 'reviewing' || phase.kind === 'submitting')
    return phase.review
  if (phase.kind === 'failed') return phase.review
  return null
}

// An in-flight request settles under its own phase; anything else described
// the previous draft.
function edited(state: ReductionState, draft: ReductionDraft): ReductionState {
  return {
    draft,
    version: state.version + 1,
    phase: isBusy(state.phase) ? state.phase : { kind: 'choosing' },
  }
}

export function reduceReduction(
  state: ReductionState,
  action: ReductionAction,
): ReductionState {
  const { phase } = state
  switch (action.type) {
    case 'capacity':
      return edited(state, { ...state.draft, characters: action.characters })
    case 'keep': {
      const others = state.draft.selected.filter((id) => id !== action.id)
      return edited(state, {
        ...state.draft,
        selected: action.kept ? [...others, action.id] : others,
      })
    }
    case 'preview':
      if (isBusy(phase)) return state
      if (exceedsCapacity(action.choice))
        return { ...state, phase: { kind: 'invalid' } }
      return {
        ...state,
        phase: {
          kind: 'previewing',
          version: state.version,
          choice: action.choice,
        },
      }
    case 'previewed':
      if (phase.kind !== 'previewing') return state
      if (action.version !== state.version)
        return { ...state, phase: { kind: 'choosing' } }
      return {
        ...state,
        phase: {
          kind: 'reviewing',
          review: { result: action.result, choice: phase.choice },
        },
      }
    case 'preview-failed':
      if (phase.kind !== 'previewing') return state
      if (action.version !== state.version)
        return { ...state, phase: { kind: 'choosing' } }
      return {
        ...state,
        phase: { kind: 'failed', message: action.message, review: null },
      }
    case 'close':
      if (phase.kind === 'reviewing')
        return { ...state, phase: { kind: 'choosing' } }
      if (phase.kind === 'failed')
        return { ...state, phase: { ...phase, review: null } }
      return state
    case 'submit': {
      const review = phase.kind === 'submitting' ? null : openReview(phase)
      return review
        ? { ...state, phase: { kind: 'submitting', review } }
        : state
    }
    case 'saved':
      if (phase.kind !== 'submitting') return state
      return {
        ...state,
        phase: { kind: 'saved', clear: phase.review.choice.clear },
      }
    case 'rejected':
      if (phase.kind !== 'submitting') return state
      return {
        ...state,
        phase: {
          kind: 'failed',
          message: action.message,
          review: action.stale ? null : phase.review,
        },
      }
  }
}
