import { useQuery } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { ApiError, safeMessage } from '../../infrastructure/api'
import type { AccountSession } from '../../infrastructure/session'
import { Button } from '../../ui/Button'
import { Notice } from '../../ui/Notice'

type View = { tab: 'overview' | 'flips'; selected: number | null }
type HistorySnapshot = Awaited<ReturnType<AccountSession['historyPage']>>
const views = new WeakMap<AccountSession, { generation: number; view: View }>()
function savedView(session: AccountSession): View {
  const generation = session.getSnapshot().generation
  const saved = views.get(session)
  if (saved?.generation === generation) return saved.view
  const view: View = { tab: 'overview', selected: null }
  views.set(session, { generation, view })
  return view
}
const signed = (value: number) =>
  `${value > 0 ? '+' : ''}${new Intl.NumberFormat().format(value)}`
const fullDate = (ms: number, zone: string) =>
  new Intl.DateTimeFormat(undefined, {
    timeZone: zone,
    dateStyle: 'medium',
    timeStyle: 'short',
  }).format(ms)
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
  const [view, setView] = useState(() => savedView(session))
  const [pages, setPages] = useState<HistorySnapshot[]>([])
  const [pageError, setPageError] = useState('')
  const [loadingMore, setLoadingMore] = useState(false)
  const query = useQuery(session.historyOptions())
  const snapshot = query.data
  const matchingPages = snapshot
    ? pages.filter((page) => page.snapshot_id === snapshot.snapshot_id)
    : []
  const rows = snapshot
    ? [...snapshot.flips, ...matchingPages.flatMap((page) => page.flips)]
    : []
  const cursor =
    matchingPages.at(-1)?.next_cursor ??
    (matchingPages.length ? null : snapshot?.next_cursor)
  const receipt = query.dataUpdatedAt
    ? new Date(query.dataUpdatedAt).toLocaleTimeString()
    : ''
  const updateView = (change: Partial<View>) => {
    const next = { ...view, ...change }
    views.set(session, {
      generation: session.getSnapshot().generation,
      view: next,
    })
    setView(next)
  }
  const refresh = () => {
    query
      .refetch()
      .then((result) => {
        if (result.data && result.data.snapshot_id !== snapshot?.snapshot_id)
          setPages([])
      })
      .catch(() => {})
  }
  const loadMore = () => {
    if (!cursor || !snapshot || loadingMore) return
    const lease = session.capture()
    setLoadingMore(true)
    setPageError('')
    session
      .historyPage(cursor, lease.signal)
      .then(
        (page) => {
          if (!session.isCurrent(lease)) return
          if (page.snapshot_id !== snapshot.snapshot_id) {
            setPages([])
            refresh()
            return
          }
          setPages((current) => [
            ...current.filter((p) => p.snapshot_id === snapshot.snapshot_id),
            page,
          ])
        },
        (error: unknown) => {
          if (!session.isCurrent(lease)) return
          if (
            error instanceof ApiError &&
            error.code === 'snapshot_invalidated'
          ) {
            setPages([])
            refresh()
            return
          }
          setPageError(safeMessage(error))
        },
      )
      .finally(() => {
        if (session.isCurrent(lease)) setLoadingMore(false)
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
                              {fullDate(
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
                {pageError && <Notice tone="error">{pageError}</Notice>}
                {cursor && (
                  <Button
                    variant="secondary"
                    pending={loadingMore}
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
