import { Fragment, useId, useRef } from 'react'
import type { HistorySnapshot } from '../../infrastructure/session'
import { Button } from '../../ui/Button'
import { Notice } from '../../ui/Notice'
import { Profit, amount, duration, fullDate, perItem, signed } from './format'
import type { HistoryDirection, HistorySort } from './investigation'

type Flip = HistorySnapshot['flips'][number]
type Lot = Flip['lots'][number]

const columns: { sort: HistorySort; label: string; short?: string }[] = [
  { sort: 'item_name', label: 'Item' },
  { sort: 'completed_at', label: 'Completed' },
  { sort: 'matched_qty', label: 'Quantity', short: 'Qty' },
  { sort: 'profit', label: 'Profit' },
]
const orders: Record<HistorySort, Record<HistoryDirection, string>> = {
  item_name: { asc: 'A to Z', desc: 'Z to A' },
  completed_at: { desc: 'Newest first', asc: 'Oldest first' },
  matched_qty: { desc: 'Largest first', asc: 'Smallest first' },
  profit: { desc: 'Highest first', asc: 'Lowest first' },
}
// Names read naturally from A; every number starts with its largest or
// newest value.
export const firstDirection = (sort: HistorySort): HistoryDirection =>
  sort === 'item_name' ? 'asc' : 'desc'
const label = (sort: HistorySort) =>
  columns.find((column) => column.sort === sort)?.label ?? ''
const isSort = (value: string): value is HistorySort =>
  columns.some((column) => column.sort === value)

const items = (quantity: number) =>
  `${amount(quantity)} ${quantity === 1 ? 'item' : 'items'}`

function held(lots: Lot[], matched: number) {
  const holdingMs = (lot: Lot) =>
    lot.buy_completed_at_ms === null ||
    lot.sell_completed_at_ms < lot.buy_completed_at_ms
      ? null
      : lot.sell_completed_at_ms - lot.buy_completed_at_ms
  const known = lots.flatMap((lot) => {
    const ms = holdingMs(lot)
    return ms === null ? [] : [ms]
  })
  if (!known.length) return 'Unknown — holding time unavailable'
  const unknown = lots.reduce(
    (sum, lot) => sum + (holdingMs(lot) === null ? lot.qty : 0),
    0,
  )
  const low = Math.min(...known)
  const high = Math.max(...known)
  const range =
    low === high ? duration(low) : `${duration(low)} to ${duration(high)}`
  return unknown
    ? `${range}; unknown for ${amount(unknown)} of ${amount(matched)} items`
    : range
}

function FlipDetails({
  flip,
  id,
  zone,
}: {
  flip: Flip
  id: string
  zone: string
}) {
  const lotsId = useId()
  const saleTotal = flip.sell_revenue_net + flip.tax
  const parts: [string, string][] = [
    ['Buy cost', `${amount(flip.buy_cost)} gp`],
    ['Sale total', `${amount(saleTotal)} gp`],
    ['GE tax', `${flip.tax ? '−' : ''}${amount(flip.tax)} gp`],
    ['Received after tax', `${amount(flip.sell_revenue_net)} gp`],
    ['Buy price / item', `${perItem(flip.buy_cost, flip.matched_qty)} gp`],
    ['Sell price / item', `${perItem(saleTotal, flip.matched_qty)} gp`],
    ['Time held', held(flip.lots, flip.matched_qty)],
  ]
  return (
    <div id={id} className="history-detail">
      {flip.unmatched_qty > 0 && (
        <p className="history-partial-note">
          Buy costs are known for {amount(flip.matched_qty)} of{' '}
          {amount(flip.sold_qty)} items sold. These figures cover only those{' '}
          {amount(flip.matched_qty)} items.
        </p>
      )}
      <dl>
        {parts.map(([term, value]) => (
          <div key={term}>
            <dt>{term}</dt>
            <dd>{value}</dd>
          </div>
        ))}
        <div className="history-detail-profit">
          <dt>Profit after tax</dt>
          <dd>
            <Profit value={flip.profit} />
          </dd>
        </div>
      </dl>
      {flip.lots.length > 1 && (
        <div className="history-lots">
          <p id={lotsId}>{flip.lots.length} Matched lots</p>
          <ul aria-labelledby={lotsId}>
            {flip.lots.map((lot, index) => (
              <li key={lot.buy_uuid + index}>
                <span>
                  {items(lot.qty)} bought{' '}
                  {lot.buy_completed_at_ms === null
                    ? 'at an unknown time'
                    : fullDate(lot.buy_completed_at_ms, zone)}
                </span>
                <span>
                  Buy cost {amount(lot.buy_cost)} gp · Profit{' '}
                  {signed(lot.profit)} gp
                </span>
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  )
}

export function Flips({
  snapshot,
  rows,
  sort,
  direction,
  sorting,
  expanded,
  restoring,
  hasMore,
  loadingMore,
  loadError,
  onSort,
  onToggle,
  onLoadMore,
}: {
  snapshot: HistorySnapshot
  rows: Flip[]
  sort: HistorySort
  direction: HistoryDirection
  sorting: boolean
  expanded: string | null
  restoring: boolean
  hasMore: boolean
  loadingMore: boolean
  loadError: string | null
  onSort: (sort: HistorySort, direction: HistoryDirection) => void
  onToggle: (sellUuid: string) => void
  onLoadMore: () => void
}) {
  const id = useId()
  // Back returns focus to the Flip under investigation; Load more moves it
  // to the first newly loaded Flip because its button may disappear.
  const restore = useRef(restoring)
  const focusRow = useRef<number | null>(null)
  const sortDirection = direction === 'asc' ? 'ascending' : 'descending'
  const announcement = `${sorting ? 'Sorting' : 'Sorted'} by ${label(sort)}, ${sortDirection}`
  const chooseColumn = (next: HistorySort) =>
    onSort(
      next,
      next === sort
        ? direction === 'asc'
          ? 'desc'
          : 'asc'
        : firstDirection(next),
    )
  return (
    <section className="history-card">
      <div className="history-card-heading">
        <h2>{amount(snapshot.summary.flip_count)} completed Flips</h2>
        <span>
          Profit after tax <Profit value={snapshot.summary.profit} />
        </span>
      </div>
      <div className="history-mobile-sort">
        <label>
          Sort by
          <select
            value={sort}
            onChange={(event) => {
              if (isSort(event.target.value))
                onSort(event.target.value, firstDirection(event.target.value))
            }}
          >
            {columns.map((column) => (
              <option key={column.sort} value={column.sort}>
                {column.label}
              </option>
            ))}
          </select>
        </label>
        <label>
          Order
          <select
            value={direction}
            onChange={(event) =>
              onSort(sort, event.target.value === 'asc' ? 'asc' : 'desc')
            }
          >
            {(firstDirection(sort) === 'asc'
              ? (['asc', 'desc'] as const)
              : (['desc', 'asc'] as const)
            ).map((value) => (
              <option key={value} value={value}>
                {orders[sort][value]}
              </option>
            ))}
          </select>
        </label>
      </div>
      <p className="sr-only" role="status">
        {announcement}
      </p>
      <div
        className="history-table-wrap"
        role="region"
        aria-label="Completed Flips table scroll area"
        tabIndex={0}
      >
        <table className="history-table" aria-busy={sorting || undefined}>
          <caption className="sr-only">
            Completed Flips, sorted by {label(sort)}, {sortDirection}. Select a
            column heading to sort. Expand a Flip for buy cost, sale and tax
            details.
          </caption>
          <colgroup>
            {columns.map((column) => (
              <col key={column.sort} className={'history-col-' + column.sort} />
            ))}
            <col className="history-col-expand" />
          </colgroup>
          <thead>
            <tr>
              {columns.map((column) => (
                <th
                  key={column.sort}
                  scope="col"
                  className={'history-col-' + column.sort}
                  aria-sort={column.sort === sort ? sortDirection : undefined}
                >
                  <button
                    type="button"
                    onClick={() => chooseColumn(column.sort)}
                  >
                    {column.short ? (
                      <>
                        <span className="history-desktop-label">
                          {column.label}
                        </span>
                        <span className="history-mobile-label">
                          {column.short}
                        </span>
                      </>
                    ) : (
                      column.label
                    )}
                    <span aria-hidden="true">
                      {column.sort !== sort
                        ? ' ↕'
                        : direction === 'asc'
                          ? ' ↑'
                          : ' ↓'}
                    </span>
                  </button>
                </th>
              ))}
              <th scope="col" className="history-col-expand">
                <span className="sr-only">Details</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {sorting ? (
              <tr>
                <td colSpan={5}>Sorting Flips…</td>
              </tr>
            ) : (
              rows.map((flip, index) => {
                const open = expanded === flip.sell_uuid
                const completed = fullDate(
                  flip.completed_at_ms,
                  snapshot.timezone,
                )
                const detailId = `${id}-${index}`
                return (
                  <Fragment key={flip.sell_uuid}>
                    <tr className={open ? 'is-open' : undefined}>
                      <th scope="row" className="history-col-item_name">
                        <span className="history-item-name">
                          {flip.item_name}
                        </span>
                        <span className="history-item-meta">
                          {completed} · {items(flip.matched_qty)}
                        </span>
                        {flip.unmatched_qty > 0 && (
                          <span className="history-partial-label">
                            Partial record
                          </span>
                        )}
                      </th>
                      <td className="history-col-completed_at">
                        <time
                          dateTime={new Date(
                            flip.completed_at_ms,
                          ).toISOString()}
                        >
                          {completed}
                        </time>
                      </td>
                      <td className="history-col-matched_qty">
                        {amount(flip.matched_qty)}
                      </td>
                      <td className="history-col-profit">
                        <Profit value={flip.profit} />
                      </td>
                      <td className="history-col-expand">
                        <button
                          type="button"
                          className="history-expand"
                          aria-label={`Details for ${flip.item_name}, ${completed}, ${signed(flip.profit)} gp`}
                          aria-expanded={open}
                          aria-controls={open ? detailId : undefined}
                          onClick={() => onToggle(flip.sell_uuid)}
                          ref={(node) => {
                            if (!node) return
                            if (restore.current && open) {
                              restore.current = false
                              node.focus()
                            } else if (focusRow.current === index) {
                              focusRow.current = null
                              node.focus()
                            }
                          }}
                        >
                          <span aria-hidden="true">{open ? '−' : '+'}</span>
                        </button>
                      </td>
                    </tr>
                    {open && (
                      <tr className="history-detail-row">
                        <td colSpan={5}>
                          <FlipDetails
                            flip={flip}
                            id={detailId}
                            zone={snapshot.timezone}
                          />
                        </td>
                      </tr>
                    )}
                  </Fragment>
                )
              })
            )}
          </tbody>
        </table>
      </div>
      {loadError && <Notice tone="error">{loadError}</Notice>}
      {!sorting && (
        <div className="history-list-bottom">
          <span role="status">
            Showing {amount(rows.length)} of{' '}
            {amount(snapshot.summary.flip_count)}
          </span>
          {hasMore && (
            <Button
              variant="secondary"
              pending={loadingMore}
              onClick={() => {
                focusRow.current = rows.length
                onLoadMore()
              }}
            >
              Load more Flips
            </Button>
          )}
        </div>
      )}
    </section>
  )
}
