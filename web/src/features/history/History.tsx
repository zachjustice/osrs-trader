import { useInfiniteQuery, useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { ApiError, safeMessage } from '../../infrastructure/api'
import type {
  AccountSession,
  HistoryFilters,
} from '../../infrastructure/session'
import { Button } from '../../ui/Button'
import { Notice } from '../../ui/Notice'
import { FilterBar } from './FilterBar'
import { ProfitChart } from './ProfitChart'
import {
  customProblem,
  dateTime,
  defaultFilters,
  filtersActive,
  signed,
} from './format'

// The view is the Account generation's investigation: it survives Back and
// navigation within this document and is discarded with the generation.
type View = {
  tab: 'overview' | 'flips'
  selected: number | null
  filters: HistoryFilters
  search: string
}
const views = new WeakMap<AccountSession, { generation: number; view: View }>()
function savedView(session: AccountSession): View {
  const generation = session.getSnapshot().generation
  const saved = views.get(session)
  if (saved?.generation === generation) return saved.view
  const view: View = {
    tab: 'overview',
    selected: null,
    filters: defaultFilters,
    search: '',
  }
  views.set(session, { generation, view })
  return view
}

export function History({ session }: { session: AccountSession }) {
  const [view, setView] = useState(() => savedView(session))
  const problem = customProblem(view.filters)
  const query = useQuery(session.historyOptions(view.filters, !problem))
  const snapshot = problem ? undefined : query.data
  const pageQuery = useInfiniteQuery(
    session.historyPagesOptions(
      view.filters,
      snapshot?.snapshot_id ?? '',
      snapshot?.next_cursor ?? '',
    ),
  )
  const matchingPages = pageQuery.data?.pages ?? []
  const rows = snapshot
    ? [...snapshot.flips, ...matchingPages.flatMap((page) => page.flips)]
    : []
  const cursor = matchingPages.length
    ? pageQuery.hasNextPage
    : Boolean(snapshot?.next_cursor)
  const receipt = query.dataUpdatedAt
    ? new Date(query.dataUpdatedAt).toLocaleTimeString()
    : ''
  const active = filtersActive(view.filters)
  const updateView = (change: Partial<View>) => {
    const next = { ...view, ...change }
    views.set(session, {
      generation: session.getSnapshot().generation,
      view: next,
    })
    setView(next)
  }
  const updateFilters = (filters: HistoryFilters, search = view.search) => {
    updateView({ filters, search, selected: null })
  }
  const clearFilters = () => {
    updateFilters(defaultFilters, '')
  }
  const refresh = () => {
    query.refetch().catch(() => {})
  }
  const loadMore = () => {
    if (!cursor || !snapshot || pageQuery.isFetchingNextPage) return
    pageQuery
      .fetchNextPage()
      .then((result) => {
        if (
          result.error instanceof ApiError &&
          result.error.code === 'snapshot_invalidated'
        ) {
          refresh()
        }
      })
      .catch(() => {
        // The query error is rendered beside Load more for Retry.
      })
  }
  return (
    <section className="history-page" aria-labelledby="page-title">
      <div className="history-heading">
        <div>
          <p className="eyebrow">YOUR PORTFOLIO</p>
          <h1 id="page-title">History</h1>
        </div>
        <div className="history-refresh">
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
        aria-label="History view"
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
          updateView({ tab, selected: null })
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
              updateView({ tab, selected: null })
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
          onFilters={updateFilters}
          onSearch={(search) => {
            updateView({ search })
          }}
          onClear={clearFilters}
        />
        {query.isError && snapshot && (
          <Notice tone="error">
            Couldn’t refresh. Showing results received {receipt}.{' '}
            <Button variant="secondary" onClick={refresh}>
              Retry
            </Button>
          </Notice>
        )}
        {!problem && query.isPending && (
          <div
            className="history-overview history-loading"
            role="status"
            aria-busy="true"
          >
            <div className="history-total">Loading History…</div>
            <div
              className="history-card history-loading-chart"
              aria-hidden="true"
            />
          </div>
        )}
        {query.isError && !snapshot && !problem && (
          <Notice tone="error">
            Couldn’t load History for this selection. {safeMessage(query.error)}{' '}
            <Button variant="secondary" onClick={refresh}>
              Retry
            </Button>
          </Notice>
        )}
        {snapshot && snapshot.items.length === 0 && (
          <div className="history-empty">
            <h2>Your first Flip starts here</h2>
            <p>
              Connect the RuneLite Plugin and complete a buy and sell. Your
              results will appear here.
            </p>
          </div>
        )}
        {snapshot &&
          snapshot.items.length > 0 &&
          snapshot.summary.flip_count === 0 && (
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
        {snapshot && snapshot.summary.flip_count > 0 && (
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
                  selected={view.selected}
                  onSelect={(selected) => {
                    updateView({ selected })
                  }}
                />
              </div>
            ) : (
              <section className="history-card">
                <div className="history-card-heading">
                  <h2>{snapshot.summary.flip_count} completed Flips</h2>
                  <span>
                    Profit after tax {signed(snapshot.summary.profit)} gp
                  </span>
                </div>
                <div
                  className="history-table-wrap"
                  role="region"
                  aria-label="Completed Flips table scroll area"
                  tabIndex={0}
                >
                  <table className="history-table">
                    <caption className="sr-only">
                      Completed Flips, newest completion first
                    </caption>
                    <thead>
                      <tr>
                        <th scope="col">Item</th>
                        <th scope="col">Completed</th>
                        <th scope="col">
                          <span className="history-desktop-label">
                            Quantity
                          </span>
                          <span className="history-mobile-label">Qty</span>
                        </th>
                        <th scope="col">Profit</th>
                      </tr>
                    </thead>
                    <tbody>
                      {rows.map((flip) => (
                        <tr key={flip.sell_uuid}>
                          <th scope="row">{flip.item_name}</th>
                          <td>
                            <time
                              dateTime={new Date(
                                flip.completed_at_ms,
                              ).toISOString()}
                            >
                              {dateTime(
                                flip.completed_at_ms,
                                snapshot.timezone,
                              )}
                            </time>
                          </td>
                          <td>{flip.matched_qty.toLocaleString()}</td>
                          <td
                            className={
                              flip.profit < 0 ? 'text-danger' : 'text-teal'
                            }
                          >
                            {signed(flip.profit)} gp
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                {pageQuery.isFetchNextPageError &&
                  !(
                    pageQuery.error instanceof ApiError &&
                    pageQuery.error.code === 'snapshot_invalidated'
                  ) && (
                    <Notice tone="error">{safeMessage(pageQuery.error)}</Notice>
                  )}
                {cursor && (
                  <Button
                    variant="secondary"
                    pending={pageQuery.isFetchingNextPage}
                    onClick={loadMore}
                  >
                    Load more Flips
                  </Button>
                )}
              </section>
            )}
          </>
        )}
      </div>
    </section>
  )
}
