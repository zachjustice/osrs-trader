import { useMemo, useState } from 'react'
import { fmtGp, fmtPercent, fmtProfit } from './format'
import { useApiData } from './useApiData'

// Low-volume guard (Phase 5 acceptance criterion): items with fewer than this
// many matched lots have their ROI / profit-per-unit dimmed and badged in the
// table, since a single lucky (or unlucky) flip can produce a wildly
// misleading ratio. We do NOT exclude these rows or silently reorder them out
// of a ROI sort -- they stay sortable and visible, just visually flagged, so
// the operator can judge for themselves. Combined with defaulting the initial
// sort to total profit (see `columns` below) rather than ROI, this keeps a
// single 2-gp flip with 1000% ROI from being the first thing a user sees.
const MIN_LOTS_FOR_RELIABLE_RATIO = 5

const COLUMNS = [
  { key: 'item_name', label: 'Item', numeric: false },
  { key: 'profit', label: 'Total profit', numeric: true, fmt: fmtProfit },
  { key: 'roi', label: 'ROI', numeric: true, fmt: fmtPercent },
  { key: 'profit_per_unit', label: 'Profit / unit', numeric: true, fmt: fmtProfit },
  { key: 'qty', label: 'Units', numeric: true, fmt: (v) => fmtGp(v) },
  { key: 'lot_count', label: 'Flips', numeric: true, fmt: (v) => fmtGp(v) },
]

// Direction-aware comparator. Nulls (e.g. roi on a zero-buy-cost item) are
// handled OUTSIDE the asc/desc negation so they ALWAYS sort last regardless of
// direction -- otherwise, under the default `desc`, the caller's `-cmp`
// negation would flip a null to the top and let a null-ROI row top the board.
function compareRows(a, b, sortKey, sortDir) {
  const av = a[sortKey]
  const bv = b[sortKey]
  if (av === null && bv === null) return 0
  if (av === null) return 1
  if (bv === null) return -1
  const cmp = typeof av === 'string' ? av.localeCompare(bv) : av - bv
  return sortDir === 'asc' ? cmp : -cmp
}

// `range` is `{ start, end }` in epoch SECONDS (or null), owned by App and
// synced to the URL, exactly like FlipLog/Graph consume it. No `item` prop:
// this view IS the per-item breakdown, so the trade-log-only item filter
// does not apply here (per the plan's Architectural decisions).
function topItemsUrl(range) {
  const params = new URLSearchParams()
  if (range.start !== null) params.set('start', String(range.start))
  if (range.end !== null) params.set('end', String(range.end))
  const qs = params.toString()
  return qs ? `/api/top-items?${qs}` : '/api/top-items'
}

function TopEarners({ refreshToken, range }) {
  const [sortKey, setSortKey] = useState('profit')
  const [sortDir, setSortDir] = useState('desc')

  const url = topItemsUrl(range)
  const { data, error, loading } = useApiData(url, [url, refreshToken])

  const sorted = useMemo(() => {
    if (!data) return []
    const rows = [...data.items]
    rows.sort((a, b) => compareRows(a, b, sortKey, sortDir))
    return rows
  }, [data, sortKey, sortDir])

  const onSort = (key) => {
    if (key === sortKey) {
      setSortDir((d) => (d === 'asc' ? 'desc' : 'asc'))
    } else {
      setSortKey(key)
      // Numeric columns default to descending (biggest first); item name
      // defaults to ascending (A-Z) -- whichever reads naturally on first click.
      setSortDir(key === 'item_name' ? 'asc' : 'desc')
    }
  }

  if (loading) return <p>Loading…</p>
  if (error) return <div className="error">{error}</div>
  if (!data) return null

  if (data.items.length === 0) {
    return <p>No matched flips in this range.</p>
  }

  return (
    <div>
      <p className="muted">
        Rows with fewer than {MIN_LOTS_FOR_RELIABLE_RATIO} flips are dimmed and
        marked <span className="badge low-volume">low volume</span> — ROI and
        profit/unit on a small sample can be misleading. Default sort is by
        total profit, not ROI, for the same reason.
      </p>
      <table className="top-earners">
        <thead>
          <tr>
            {COLUMNS.map((col) => (
              <th
                key={col.key}
                className={col.numeric ? 'num sortable' : 'sortable'}
                onClick={() => onSort(col.key)}
              >
                {col.label}
                {sortKey === col.key && (
                  <span className="sort-arrow">{sortDir === 'asc' ? ' ▲' : ' ▼'}</span>
                )}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {sorted.map((row) => {
            const lowVolume = row.lot_count < MIN_LOTS_FOR_RELIABLE_RATIO
            return (
              <tr key={row.item_id} className={lowVolume ? 'low-volume-row' : ''}>
                <td>
                  {row.item_name}
                  {lowVolume && <span className="badge low-volume">low volume</span>}
                </td>
                <td className="num">{fmtProfit(row.profit)}</td>
                <td className="num">{fmtPercent(row.roi)}</td>
                <td className="num">{fmtProfit(row.profit_per_unit)}</td>
                <td className="num">{fmtGp(row.qty)}</td>
                <td className="num">{fmtGp(row.lot_count)}</td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

export default TopEarners
