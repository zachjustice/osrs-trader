import { useMemo, useState } from 'react'
import { counts } from '../format.js'
import { Missing, Profit } from './HistoryPanel.jsx'

// TopEarners is the history page's per-item ranking (issue #189), ported
// from the retired single-user page onto GET /api/top-items. It sorts on the
// client, by total profit first: ROI and profit per unit on a handful of
// flips can mislead, so an item with fewer than lowVolume lots is dimmed and
// marked low volume, but stays visible and sortable. roi is null when the
// item cost nothing to buy and profit_per_unit when it moved no units; a
// null reads as such and always sorts last, in either direction. The item
// filter belongs to the Flip Log alone; this view is the range's every item.

const lowVolume = 5
const percent = new Intl.NumberFormat(undefined, { style: 'percent', minimumFractionDigits: 1, maximumFractionDigits: 1, signDisplay: 'exceptZero' })
const perUnit = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1, signDisplay: 'exceptZero' })

const columns = [
  { key: 'item_name', label: 'Item' },
  { key: 'profit', label: 'Total profit', render: row => <Profit value={row.profit} /> },
  { key: 'roi', label: 'ROI', render: row => row.roi === null ? <Missing>No buy cost</Missing> : <span className={row.roi < 0 ? 'loss' : 'gain'}>{percent.format(row.roi)}</span> },
  { key: 'profit_per_unit', label: 'Profit / unit', render: row => row.profit_per_unit === null ? <Missing>No units</Missing> : `${perUnit.format(row.profit_per_unit)} gp` },
  { key: 'qty', label: 'Units', render: row => counts.format(row.qty) },
  { key: 'lot_count', label: 'Flips', render: row => counts.format(row.lot_count) },
]

function compare(a, b, key, direction) {
  const [left, right] = [a[key], b[key]]
  if (left === null || right === null) return left === right ? 0 : left === null ? 1 : -1
  const order = typeof left === 'string' ? left.localeCompare(right) : left - right
  return direction === 'ascending' ? order : -order
}

export default function TopEarners({ topItems }) {
  const [sort, setSort] = useState({ key: 'profit', direction: 'descending' })
  const rows = useMemo(() => [...topItems.items].sort((a, b) => compare(a, b, sort.key, sort.direction)), [topItems, sort])
  if (rows.length === 0) return <p className="history-empty">No realized flips in this range.</p>

  const choose = key => setSort(current => current.key === key
    ? { key, direction: current.direction === 'ascending' ? 'descending' : 'ascending' }
    : { key, direction: key === 'item_name' ? 'ascending' : 'descending' })
  const total = topItems.items.reduce((sum, row) => sum + row.profit, 0)
  return <>
    <p className="history-total top-total">Total profit <Profit value={total} /> across {counts.format(rows.length)} {rows.length === 1 ? 'item' : 'items'}</p>
    <p className="refresh-note">Items with fewer than {lowVolume} flips are dimmed and marked low volume: ROI and profit per unit on a small sample can mislead.</p>
    <div className="ledger-scroll" role="region" aria-label="Top Earners table" tabIndex={0}>
      <table className="ledger-table top-earners">
        <thead><tr>{columns.map(column => <th key={column.key} scope="col" aria-sort={sort.key === column.key ? sort.direction : undefined} className={column.key === 'item_name' ? '' : 'numeric'}>
          <button type="button" className="sort-button" onClick={() => choose(column.key)}>
            {column.label}{sort.key === column.key && <span aria-hidden="true">{sort.direction === 'ascending' ? ' ▲' : ' ▼'}</span>}
          </button>
        </th>)}</tr></thead>
        <tbody>{rows.map(row => <tr key={row.item_id} className={row.lot_count < lowVolume ? 'low-volume' : ''}>
          <th scope="row">
            <span className="ledger-item">{row.item_name}</span>
            {row.lot_count < lowVolume && <span className="history-badge">Low volume</span>}
          </th>
          {columns.slice(1).map(column => <td key={column.key} className="numeric">{column.render(row)}</td>)}
        </tr>)}</tbody>
      </table>
    </div>
  </>
}
