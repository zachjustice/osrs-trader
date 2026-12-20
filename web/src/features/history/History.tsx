import { useInfiniteQuery, useQuery } from '@tanstack/react-query'
import { useRef, useState } from 'react'
import { ApiError, safeMessage } from '../../infrastructure/api'
import type {
  AccountSession,
  HistoryFilters,
  HistorySnapshot,
} from '../../infrastructure/session'
import { Button } from '../../ui/Button'
import { Notice } from '../../ui/Notice'
import { FilterBar } from './FilterBar'
import { Flips } from './Flips'
import { ProfitChart } from './ProfitChart'
import { customProblem, defaultFilters, filtersActive, signed } from './format'
import {
  clearHistoryRetirement,
  historyRetired,
  newInvestigation,
  retireInvestigation,
  saveInvestigation,
  savedInvestigation,
} from './investigation'
import type {
  HistoryDirection,
  HistorySort,
  Investigation,
} from './investigation'

// Both codes mean the loaded pages no longer continue this read; the page
// starts again from the first page.
const restarts = (error: unknown) =>
  error instanceof ApiError &&
  (error.code === 'snapshot_invalidated' || error.code === 'cursor_mismatch')

type Presentation =
  | { kind: 'unavailable'; retiredCharacterId: string | null }
  | { kind: 'invalid' | 'loading' | 'error' }
  | {
      kind: 'ready' | 'stale' | 'empty' | 'no_flips'
      snapshot: HistorySnapshot
    }

const notFound = (error: unknown) =>
  error instanceof ApiError && error.code === 'not_found'

function presentation(
  missingCharacterId: string | null,
  characterId: string,
  noCharacters: boolean,
  problem: string | null,
  pending: boolean,
  error: unknown,
  pageError: unknown,
  snapshot: HistorySnapshot | undefined,
): Presentation {
  if (missingCharacterId || notFound(error) || notFound(pageError))
    return {
      kind: 'unavailable',
      retiredCharacterId: missingCharacterId ?? characterId,
    }
  if (noCharacters) return { kind: 'unavailable', retiredCharacterId: null }
  if (problem) return { kind: 'invalid' }
  if (pending) return { kind: 'loading' }
  if (!snapshot) return { kind: 'error' }
  if (error) return { kind: 'stale', snapshot }
  if (snapshot.items.length === 0) return { kind: 'empty', snapshot }
  if (snapshot.summary.flip_count === 0) return { kind: 'no_flips', snapshot }
  return { kind: 'ready', snapshot }
}

// The first Flip a successful Load more appended, tied to the read it
// continued so a later dataset never inherits its focus.
type Appended = {
  snapshotId: string
  sort: HistorySort
  direction: HistoryDirection
  sellUuid: string
}

export function History({ session }: { session: AccountSession }) {
  const [view, setView] = useState(() => savedInvestigation(session))
  const retired = useRef<string | null>(null)
  const [appended, setAppended] = useState<Appended | null>(null)
  // Each Load more and each change of read gets a new number; only the latest
  // request may hand focus to its rows.
  const loadRequest = useRef(0)
  const [restoring] = useState(() => view.tab === 'flips' && !!view.expanded)
  const order = { sort: view.sort, direction: view.direction }
  const problem = customProblem(view.filters)
  const characters = useQuery(session.charactersOptions())
  const listed = characters.data?.characters
  const primary = listed?.find((character) => character.is_primary)
  const shown =
    view.characterId &&
    listed?.find((character) => character.character_id === view.characterId)
  const selectedCharacter = shown || primary
  const characterId = selectedCharacter?.character_id ?? ''
  // The fresh visit's Primary becomes the selection once known, so a later
  // Primary change leaves this open view on the Character it was showing. The
  // pin is only local state here; the first interaction saves it with the
  // rest of the view, so render never writes the investigation store.
  if (characterId && view.characterId === null) {
    setView({ ...view, characterId })
  }
  const query = useQuery(
    session.historyOptions(
      characterId,
      view.filters,
      order,
      !!characterId && !problem,
    ),
  )
  const pageQuery = useInfiniteQuery(
    session.historyPagesOptions(
      characterId,
      view.filters,
      query.data?.snapshot_id ?? '',
      order,
      query.data?.next_cursor ?? '',
    ),
  )
  // A completed read for this Character supersedes a prior terminal loss.
  // Placeholder data is only a different order's local transition, not a
  // confirmation that this Character is available again.
  const historyRecovered =
    !!characterId && query.isSuccess && !query.isPlaceholderData
  const state = presentation(
    listed && view.characterId && !shown
      ? view.characterId
      : characterId && historyRetired(session, characterId) && !historyRecovered
        ? characterId
        : null,
    characterId,
    listed?.length === 0,
    problem,
    characters.isPending || (!!characterId && query.isPending),
    query.isError ? query.error : characters.isError ? characters.error : null,
    pageQuery.isFetchNextPageError ? pageQuery.error : null,
    query.data,
  )
  // Commit the terminal transition after render. The state hides retained data
  // immediately; the callback also clears the Account investigation and cache.
  const commitRetirement = (node: HTMLElement | null) => {
    if (!node) return
    if (historyRecovered && state.kind !== 'unavailable') {
      clearHistoryRetirement(session, characterId)
      retired.current = null
      return
    }
    if (state.kind !== 'unavailable' || !state.retiredCharacterId) return
    if (
      retired.current === state.retiredCharacterId &&
      historyRetired(session, state.retiredCharacterId)
    )
      return
    retired.current = state.retiredCharacterId
    const next = newInvestigation(
      state.retiredCharacterId === view.characterId && !shown
        ? (primary?.character_id ?? null)
        : characterId || null,
    )
    retireInvestigation(session, state.retiredCharacterId, next)
    setView(next)
    session.retireHistory(state.retiredCharacterId).catch(() => {
      // The new investigation is independent of the cancelled read.
    })
  }
  const snapshot =
    state.kind === 'ready' ||
    state.kind === 'stale' ||
    state.kind === 'empty' ||
    state.kind === 'no_flips'
      ? state.snapshot
      : undefined
  // Placeholder data keeps the same selection's totals while a new order
  // loads, but its rows belong to the previous order.
  const sorting = query.isPlaceholderData
  const matchingPages = sorting ? [] : (pageQuery.data?.pages ?? [])
  const rows = snapshot
    ? [...snapshot.flips, ...matchingPages.flatMap((page) => page.flips)]
    : []
  const cursor = matchingPages.length
    ? pageQuery.hasNextPage
    : Boolean(snapshot?.next_cursor)
  const focusFlip =
    appended &&
    !sorting &&
    appended.snapshotId === snapshot?.snapshot_id &&
    appended.sort === view.sort &&
    appended.direction === view.direction
      ? appended.sellUuid
      : null
  const retireAppend = () => {
    loadRequest.current += 1
    setAppended(null)
  }
  const receipt = query.dataUpdatedAt
    ? new Date(query.dataUpdatedAt).toLocaleTimeString()
    : ''
  const active = filtersActive(view.filters)
  const updateView = (change: Partial<Investigation>) => {
    const next = {
      ...view,
      characterId: characterId || view.characterId,
      ...change,
    }
    saveInvestigation(session, next)
    setView(next)
    retireAppend()
  }
  const updateFilters = (filters: HistoryFilters, search = view.search) => {
    updateView({ filters, search, cursor: { kind: 'latest' }, expanded: null })
  }
  const clearFilters = () => {
    updateFilters(defaultFilters, '')
  }
  const selectCharacter = (nextCharacterId: string) => {
    if (!characterId || nextCharacterId === characterId) return
    const next = newInvestigation(nextCharacterId)
    clearHistoryRetirement(session, nextCharacterId)
    saveInvestigation(session, next)
    setView(next)
    retireAppend()
    session.retireHistory(characterId).catch(() => {
      // The new Character's investigation is independent of the cancelled read.
    })
  }
  const refresh = () => {
    // Without a Character the History read is disabled; the Character lookup
    // is what must be retried.
    const read = characterId ? query : characters
    retireAppend()
    read.refetch().catch(() => {})
  }
  const loadMore = () => {
    if (!cursor || !snapshot || sorting || pageQuery.isFetchingNextPage) return
    retireAppend()
    const request = loadRequest.current
    const loaded = matchingPages.length
    const { snapshot_id: snapshotId } = snapshot
    const { sort, direction } = view
    pageQuery
      .fetchNextPage()
      .then((result) => {
        if (restarts(result.error)) refresh()
        if (request !== loadRequest.current || result.isError) return
        const page = result.data?.pages[loaded]
        const first = page?.flips[0]
        if (
          !first ||
          page.snapshot_id !== snapshotId ||
          page.sort !== sort ||
          page.direction !== direction
        )
          return
        setAppended({ snapshotId, sort, direction, sellUuid: first.sell_uuid })
      })
      .catch(() => {
        // The query error is rendered beside Load more for Retry.
      })
  }
  return (
    <section
      ref={commitRetirement}
      className="history-page"
      aria-labelledby="page-title"
    >
      <div className="history-heading">
        <div>
          <p className="eyebrow">YOUR PORTFOLIO</p>
          <h1 id="page-title">Analytics</h1>
        </div>
        <div className="history-refresh">
          {characters.data && characters.data.characters.length > 0 && (
            <label className="history-character">
              <span>Character</span>
              <select
                value={characterId}
                onChange={(event) => selectCharacter(event.target.value)}
              >
                {characters.data.characters.map((character) => (
                  <option
                    key={character.character_id}
                    value={character.character_id}
                  >
                    {character.display_label}
                    {character.is_primary ? ' (Primary)' : ''}
                    {character.access === 'active' ? '' : ' — Inactive'}
                  </option>
                ))}
              </select>
            </label>
          )}
          <Button
            variant="secondary"
            onClick={refresh}
            pending={query.isFetching}
            disabled={!!problem}
          >
            {query.isFetching && snapshot ? 'Refreshing…' : 'Refresh'}
          </Button>
          {receipt && snapshot && (
            <span className="text-muted text-sm">Received {receipt}</span>
          )}
        </div>
      </div>
      <div
        className="history-tabs"
        role="tablist"
        aria-label="Analytics view"
        onKeyDown={(event) => {
          if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key))
            return
          event.preventDefault()
          const tab =
            event.key === 'Home'
              ? 'overview'
              : event.key === 'End'
                ? 'flips'
                : view.tab === 'overview'
                  ? 'flips'
                  : 'overview'
          updateView({ tab, cursor: { kind: 'latest' } })
          document.getElementById('history-tab-' + tab)?.focus()
        }}
      >
        {(['overview', 'flips'] as const).map((tab) => (
          <button
            key={tab}
            type="button"
            role="tab"
            id={'history-tab-' + tab}
            aria-selected={view.tab === tab}
            aria-controls="history-panel"
            tabIndex={view.tab === tab ? 0 : -1}
            onClick={() => {
              updateView({ tab, cursor: { kind: 'latest' } })
            }}
          >
            {tab === 'overview' ? 'Overview' : 'Flips'}
          </button>
        ))}
      </div>
      <div
        role="tabpanel"
        id="history-panel"
        aria-labelledby={'history-tab-' + view.tab}
      >
        <FilterBar
          filters={view.filters}
          search={view.search}
          snapshot={snapshot}
          empty={state.kind === 'unavailable'}
          onFilters={updateFilters}
          onSearch={(search) => {
            updateView({ search })
          }}
          onClear={clearFilters}
        />
        {state.kind === 'stale' && (
          <Notice tone="error">
            Couldn’t refresh. Showing results received {receipt}.{' '}
            <Button variant="secondary" onClick={refresh}>
              Retry
            </Button>
          </Notice>
        )}
        {state.kind === 'loading' && (
          <div
            className="history-overview history-loading"
            role="status"
            aria-busy="true"
          >
            <div className="history-total">Loading Analytics…</div>
            <div
              className="history-card history-loading-chart"
              aria-hidden="true"
            />
          </div>
        )}
        {state.kind === 'error' && characters.isError && !characters.data && (
          <Notice tone="error">
            Couldn’t load Analytics for this selection.{' '}
            {safeMessage(characters.error)}{' '}
            <Button variant="secondary" onClick={refresh}>
              Retry
            </Button>
          </Notice>
        )}
        {state.kind === 'error' && query.isError && (
          <Notice tone="error">
            Couldn’t load Analytics for this selection.{' '}
            {safeMessage(query.error)}{' '}
            <Button variant="secondary" onClick={refresh}>
              Retry
            </Button>
          </Notice>
        )}
        {(state.kind === 'unavailable' || state.kind === 'empty') && (
          <div className="history-empty">
            <h2>Your first Flip starts here</h2>
            <p>
              Connect the RuneLite Plugin and complete a buy and sell. Your
              results will appear here.
            </p>
          </div>
        )}
        {state.kind === 'no_flips' && snapshot && (
          <div className="history-empty">
            <h2>
              {active
                ? 'No Flips match these filters'
                : 'No Flips in these seven days'}
            </h2>
            <p>
              {active
                ? 'Try a different item or date range.'
                : 'Your earlier Flips are still in All time.'}
            </p>
            <div>
              {active ? (
                <Button variant="secondary" onClick={clearFilters}>
                  Clear filters
                </Button>
              ) : (
                <Button
                  variant="secondary"
                  onClick={() => {
                    updateFilters({ ...view.filters, range: 'all' })
                  }}
                >
                  Show All time
                </Button>
              )}
            </div>
          </div>
        )}
        {(state.kind === 'ready' || state.kind === 'stale') && snapshot && (
          <>
            {snapshot.completeness.status !== 'complete' && (
              <p className="history-evidence">
                {snapshot.completeness.status === 'unknown'
                  ? 'Some offer times are unknown.'
                  : 'Some offers have no matching trade.'}{' '}
                The totals cover matched Flips only.
              </p>
            )}
            {view.tab === 'overview' ? (
              <div className="history-overview">
                <div
                  className="history-total"
                  role="group"
                  aria-label="Realized profit"
                >
                  <p className="eyebrow">REALIZED PROFIT</p>
                  <strong
                    className={
                      snapshot.summary.profit < 0 ? 'text-danger' : 'text-teal'
                    }
                  >
                    {signed(snapshot.summary.profit)} <small>gp</small>
                  </strong>
                  <p>After Grand Exchange tax</p>
                  <button
                    type="button"
                    onClick={() => {
                      updateView({ tab: 'flips' })
                    }}
                  >
                    {snapshot.summary.flip_count} completed Flips ↗
                  </button>
                </div>
                <ProfitChart
                  snapshot={snapshot}
                  cursor={view.cursor}
                  onSelect={(cursor) => {
                    updateView({ cursor })
                  }}
                />
              </div>
            ) : (
              <Flips
                snapshot={snapshot}
                rows={rows}
                sort={view.sort}
                direction={view.direction}
                sorting={sorting}
                expanded={view.expanded}
                restoring={restoring}
                hasMore={cursor}
                loadingMore={pageQuery.isFetchingNextPage}
                loadError={
                  pageQuery.isFetchNextPageError &&
                  !restarts(pageQuery.error) &&
                  !notFound(pageQuery.error)
                    ? safeMessage(pageQuery.error)
                    : null
                }
                onSort={(sort, direction) => {
                  updateView({ sort, direction, expanded: null })
                }}
                onToggle={(sellUuid) => {
                  updateView({
                    expanded: view.expanded === sellUuid ? null : sellUuid,
                  })
                }}
                focusFlip={focusFlip}
                onFocused={() => {
                  setAppended(null)
                }}
                onLoadMore={loadMore}
              />
            )}
          </>
        )}
      </div>
    </section>
  )
}
