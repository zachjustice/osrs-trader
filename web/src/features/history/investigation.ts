import type {
  AccountSession,
  HistoryFilters,
  HistorySnapshot,
} from '../../infrastructure/session'
import { defaultFilters } from './format'

export type HistorySort = HistorySnapshot['sort']
export type HistoryDirection = HistorySnapshot['direction']
// The chart cursor names the interval the user chose by its bounds, never by
// position: a rolling range shifts at midnight and coarsening rebuckets, so
// an index would silently land on another date. The opening point is exact;
// a data bucket also keeps its interval type so clipped rolling edges can be
// matched by overlap without crossing a coarsening boundary.
export type ChartCursor =
  | { kind: 'latest' }
  | { kind: 'opening'; startMs: number; endMs: number }
  | {
      kind: 'interval'
      bucketInterval: HistorySnapshot['bucket_interval']
      startMs: number
      endMs: number
    }
export type Investigation = {
  characterId: string | null
  tab: 'overview' | 'flips'
  cursor: ChartCursor
  sort: HistorySort
  direction: HistoryDirection
  expanded: string | null
  filters: HistoryFilters
  search: string
}
const initial: Investigation = {
  characterId: null,
  tab: 'overview',
  cursor: { kind: 'latest' },
  sort: 'completed_at',
  direction: 'desc',
  expanded: null,
  filters: defaultFilters,
  search: '',
}

export function newInvestigation(characterId: string | null): Investigation {
  return { ...initial, characterId }
}

// Fresh means nothing chosen yet beyond the Character; a retired
// investigation is replaced only until it is fresh, so retiring settles.
export function isFresh(view: Investigation) {
  return (
    JSON.stringify(view) === JSON.stringify(newInvestigation(view.characterId))
  )
}

// One Account generation's History investigation survives navigation and
// Back within this document. It lives only in memory: never in URLs,
// history entries or storage.
const investigations = new WeakMap<
  AccountSession,
  { generation: number; view: Investigation; retired: Set<string> }
>()
const watched = new WeakSet<AccountSession>()

export function savedInvestigation(session: AccountSession): Investigation {
  const saved = investigations.get(session)
  return saved?.generation === session.getSnapshot().generation
    ? saved.view
    : initial
}

export function saveInvestigation(
  session: AccountSession,
  view: Investigation,
) {
  if (!watched.has(session)) {
    watched.add(session)
    // Retirement publishes a new generation; the previous Account's
    // investigation is discarded rather than merely ignored.
    session.subscribe(() => {
      if (
        investigations.get(session)?.generation !==
        session.getSnapshot().generation
      )
        investigations.delete(session)
    })
  }
  investigations.set(session, {
    generation: session.getSnapshot().generation,
    view,
    retired: investigations.get(session)?.retired ?? new Set<string>(),
  })
}

export function retireInvestigation(
  session: AccountSession,
  characterId: string,
  view: Investigation,
) {
  saveInvestigation(session, view)
  investigations.get(session)?.retired.add(characterId)
}

export function historyRetired(session: AccountSession, characterId: string) {
  const saved = investigations.get(session)
  return (
    saved?.generation === session.getSnapshot().generation &&
    saved.retired.has(characterId)
  )
}

export function clearHistoryRetirement(
  session: AccountSession,
  characterId: string,
) {
  investigations.get(session)?.retired.delete(characterId)
}
