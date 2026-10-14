import { useInfiniteQuery, useQuery } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { ApiError, safeMessage } from '../../infrastructure/api'
import type { AccountSession } from '../../infrastructure/session'
import type { HistorySnapshot } from '../../infrastructure/session'
import { Button } from '../../ui/Button'
import { Notice } from '../../ui/Notice'
import { Flips } from './Flips'
import { signed } from './format'
import { saveInvestigation, savedInvestigation } from './investigation'
import type { Investigation } from './investigation'

// Both codes mean the loaded pages no longer continue this read; the page
// starts again from the first page.
const restarts = (error: unknown) =>
  error instanceof ApiError &&
  (error.code === 'snapshot_invalidated' || error.code === 'cursor_mismatch')
const day = (date: string) => date

function ProfitChart({
  snapshot,
  selected,
  onSelect,
}: {
  snapshot: HistorySnapshot
  selected: number | null
  onSelect: (index: number) => void
}) {
  const id = useId()
  const points = snapshot.buckets
  const at = Math.min(selected ?? points.length - 1, points.length - 1)
  const current = points[at] ?? { date: '', cumulative_profit: 0 }
  const values = points.map((point) => point.cumulative_profit)
  const low = Math.min(0, ...values)
  const high = Math.max(1, ...values)
  const spread = Math.max(1, high - low)
  const x = (i: number) => 46 + i * (728 / Math.max(1, points.length - 1))
  const y = (v: number) => 248 - ((v - low) / spread) * 206
  const path = points
    .map((p, i) => `${i ? 'L' : 'M'} ${x(i)} ${y(p.cumulative_profit)}`)
    .join(' ')
  const selectPointer = (clientX: number, left: number, width: number) => {
    onSelect(
      Math.max(
        0,
        Math.min(
          points.length - 1,
          Math.round(((clientX - left) / width) * (points.length - 1)),
        ),
      ),
    )
  }
  return (
    <section className="history-card" aria-labelledby="profit-chart-title">
      <div className="history-card-heading">
        <h2 id="profit-chart-title">
          Cumulative profit{' '}
          <span className="text-muted text-sm">after tax</span>
        </h2>
        <span className="text-muted text-sm">Profit · gp</span>
      </div>
      <div className="history-readout" aria-live="polite">
        <span>{at === 0 ? 'Start of range' : day(current.date)}</span>
        <strong
          className={
            current.cumulative_profit < 0 ? 'text-danger' : 'text-teal'
          }
        >
          {signed(current.cumulative_profit)} gp
        </strong>
      </div>
      <p id={id} className="sr-only">
        Cumulative profit starts at zero and ends at{' '}
        {signed(snapshot.summary.profit)} gold after tax. Losses move the line
        down. Use arrow keys to explore values. Home and End select the first
        and last values.
      </p>
      <svg
        className="history-chart"
        viewBox="0 0 820 290"
        role="slider"
        tabIndex={0}
        aria-label="Cumulative profit"
        aria-describedby={id}
        aria-valuemin={0}
        aria-valuemax={points.length - 1}
        aria-valuenow={at}
        aria-valuetext={`${at === 0 ? 'Start of range' : current.date}, ${signed(current.cumulative_profit)} gold`}
        onKeyDown={(event) => {
          const movement =
            event.key === 'ArrowRight' || event.key === 'ArrowUp'
              ? 1
              : event.key === 'ArrowLeft' || event.key === 'ArrowDown'
                ? -1
                : 0
          if (!movement && event.key !== 'Home' && event.key !== 'End') return
          event.preventDefault()
          onSelect(
            event.key === 'Home'
              ? 0
              : event.key === 'End'
                ? points.length - 1
                : Math.max(0, Math.min(points.length - 1, at + movement)),
          )
        }}
        onPointerDown={(event) => {
          event.currentTarget.setPointerCapture(event.pointerId)
          const rect = event.currentTarget.getBoundingClientRect()
          selectPointer(event.clientX, rect.left, rect.width)
        }}
        onPointerMove={(event) => {
          if (!event.currentTarget.hasPointerCapture(event.pointerId)) return
          const rect = event.currentTarget.getBoundingClientRect()
          selectPointer(event.clientX, rect.left, rect.width)
        }}
      >
        <line x1="46" x2="774" y1={y(0)} y2={y(0)} stroke="var(--color-line)" />
        <path
          d={path}
          fill="none"
          stroke="var(--color-teal)"
          strokeWidth="3"
          strokeLinejoin="round"
        />
        <line
          x1={x(at)}
          x2={x(at)}
          y1="28"
          y2="255"
          stroke="var(--color-gold)"
          strokeDasharray="4 5"
        />
        <circle
          cx={x(at)}
          cy={y(current.cumulative_profit)}
          r="6"
          fill="var(--color-gold)"
        />
        <text x="46" y="280" fill="var(--color-muted)" fontSize="14">
          {day(points[0]?.date ?? '')}
        </text>
        <text
          x="774"
          y="280"
          textAnchor="end"
          fill="var(--color-muted)"
          fontSize="14"
        >
          {day(points[points.length - 1]?.date ?? '')}
        </text>
      </svg>
      <table className="sr-only">
        <caption>Cumulative profit after tax, exact values by day</caption>
        <thead>
          <tr>
            <th scope="col">Through</th>
            <th scope="col">Profit</th>
          </tr>
        </thead>
        <tbody>
          {points.map((point, index) => (
            <tr key={index}>
              <th scope="row">{index === 0 ? 'Start of range' : point.date}</th>
              <td>{signed(point.cumulative_profit)} gp</td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  )
}

export function History({ session }: { session: AccountSession }) {
  const [view, setView] = useState(() => savedInvestigation(session))
  const [restoring] = useState(() => view.tab === 'flips' && !!view.expanded)
  const order = { sort: view.sort, direction: view.direction }
  const query = useQuery(session.historyOptions(order))
  const snapshot = query.data
  // Placeholder data keeps the same selection's totals while a new order
  // loads, but its rows belong to the previous order.
  const sorting = query.isPlaceholderData
  const pageQuery = useInfiniteQuery(
    session.historyPagesOptions(
      snapshot?.snapshot_id ?? '',
      order,
      snapshot?.next_cursor ?? '',
    ),
  )
  const matchingPages = sorting ? [] : (pageQuery.data?.pages ?? [])
  const rows = snapshot
    ? [...snapshot.flips, ...matchingPages.flatMap((page) => page.flips)]
    : []
  const cursor = matchingPages.length
    ? pageQuery.hasNextPage
    : Boolean(snapshot?.next_cursor)
  const receipt = query.dataUpdatedAt
    ? new Date(query.dataUpdatedAt).toLocaleTimeString()
    : ''
  const updateView = (change: Partial<Investigation>) => {
    const next = { ...view, ...change }
    saveInvestigation(session, next)
    setView(next)
  }
  const refresh = () => {
    query.refetch().catch(() => {})
  }
  const loadMore = () => {
    if (!cursor || !snapshot || sorting || pageQuery.isFetchingNextPage) return
    pageQuery
      .fetchNextPage()
      .then((result) => {
        if (restarts(result.error)) refresh()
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
          >
            {query.isFetching && snapshot ? 'Refreshing…' : 'Refresh'}
          </Button>
          {receipt && (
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
            onClick={() => updateView({ tab, selected: null })}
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
        {snapshot && (
          <p className="history-range">
            Seven days ·{' '}
            {new Date(snapshot.start_ms).toLocaleDateString(undefined, {
              timeZone: snapshot.timezone,
              dateStyle: 'medium',
            })}{' '}
            –{' '}
            {new Date(snapshot.end_ms - 1).toLocaleDateString(undefined, {
              timeZone: snapshot.timezone,
              dateStyle: 'medium',
            })}{' '}
            · {snapshot.timezone}
          </p>
        )}
        {query.isError && snapshot && (
          <Notice tone="error">
            Couldn’t refresh. Showing results received {receipt}.{' '}
            <Button variant="secondary" onClick={refresh}>
              Retry
            </Button>
          </Notice>
        )}
        {query.isPending && (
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
        {query.isError && !snapshot && (
          <Notice tone="error">
            {safeMessage(query.error)}{' '}
            <Button variant="secondary" onClick={refresh}>
              Retry
            </Button>
          </Notice>
        )}
        {snapshot && snapshot.summary.flip_count === 0 && (
          <div className="history-empty">
            <h2>Your first Flip starts here</h2>
            <p>
              Connect the RuneLite Plugin and complete a buy and sell. Your
              results will appear here.
            </p>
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
                <div className="history-total">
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
                    onClick={() => updateView({ tab: 'flips' })}
                  >
                    {snapshot.summary.flip_count} completed Flips ↗
                  </button>
                </div>
                <ProfitChart
                  snapshot={snapshot}
                  selected={view.selected}
                  onSelect={(selected) => updateView({ selected })}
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
                  pageQuery.isFetchNextPageError && !restarts(pageQuery.error)
                    ? safeMessage(pageQuery.error)
                    : null
                }
                onSort={(sort, direction) =>
                  updateView({ sort, direction, expanded: null })
                }
                onToggle={(sellUuid) =>
                  updateView({
                    expanded: view.expanded === sellUuid ? null : sellUuid,
                  })
                }
                onLoadMore={loadMore}
              />
            )}
          </>
        )}
      </div>
    </section>
  )
}
