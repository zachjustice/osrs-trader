import { useState } from 'react'
import { counts, gp } from '../format.js'
import { Missing, Profit, Time } from './HistoryPanel.jsx'

// FlipLog is the history page's realized Flips (issue #189), ported from the
// retired single-user page onto GET /api/flips: one row per item, ordered as
// the server ordered them (profit descending), each opening to its FIFO lots.
// A lot's buy posted time and standing time are nullable and shown as not
// recorded, never as zero. A lot with a Force flip side carries a badge, read
// from the ledger received in the same round. Overrides are set in the
// ledger; the round then reloads this view with the rest.

const lotColumns = ['Buy price', 'Sell price', 'Qty', 'Buy posted', 'Sell completed', 'Standing', 'Profit']

function standing(ms) {
  const minutes = Math.round(ms / 60_000)
  const days = Math.floor(minutes / 1440)
  const hours = Math.floor((minutes % 1440) / 60)
  const parts = []
  if (days) parts.push(`${days}d`)
  if (hours) parts.push(`${hours}h`)
  if (minutes % 60 || parts.length === 0) parts.push(`${minutes % 60}m`)
  return parts.join(' ')
}

function ItemGroup({ group, forced }) {
  const [open, setOpen] = useState(false)
  const lots = group.lot_count === 1 ? '1 lot' : `${counts.format(group.lot_count)} lots`
  return <tbody>
    <tr className="flip-item">
      <th scope="rowgroup" colSpan={lotColumns.length - 1}>
        <button type="button" className="flip-toggle" aria-expanded={open} onClick={() => setOpen(value => !value)}>
          <span aria-hidden="true">{open ? '▾' : '▸'}</span> <span className="ledger-item">{group.item_name}</span>
        </button>
        <span className="item-id">{lots}, {counts.format(group.qty)} qty, tax {gp(group.tax)}</span>
      </th>
      <td className="numeric"><Profit value={group.profit} /></td>
    </tr>
    {open && group.lots.map(lot => <tr key={`${lot.buy_uuid}:${lot.sell_uuid}`} className="flip-lot">
      <td className="numeric">{gp(lot.buy_price)}</td>
      <td className="numeric">{gp(lot.sell_price)}</td>
      <td className="numeric">{counts.format(lot.qty)}</td>
      <td>{lot.buy_posted_at_ms === null ? <Missing /> : <Time ms={lot.buy_posted_at_ms} />}</td>
      <td><Time ms={lot.sell_completed_at_ms} /></td>
      <td>{lot.standing_ms === null ? <Missing /> : standing(lot.standing_ms)}</td>
      <td className="numeric">
        <Profit value={lot.profit} />
        {(forced.has(lot.buy_uuid) || forced.has(lot.sell_uuid)) && <span className="history-badge">Force flip</span>}
      </td>
    </tr>)}
  </tbody>
}

export default function FlipLog({ flips, offers, item }) {
  const forced = new Set((offers ?? []).filter(offer => offer.override === 'force_flip').map(offer => offer.uuid))
  if (flips.items.length === 0) {
    return <p className="history-empty">{item ? `No realized flips of “${item}” in this range.` : 'No realized flips in this range.'}</p>
  }
  const { totals } = flips
  return <>
    <p className="history-total flip-total">Total profit <Profit value={totals.profit} /> across {totals.lot_count === 1 ? '1 lot' : `${counts.format(totals.lot_count)} lots`}, tax paid {gp(totals.tax)}</p>
    <div className="ledger-scroll" role="region" aria-label="Flip Log table" tabIndex={0}>
      <table className="ledger-table flip-log">
        <thead><tr>{lotColumns.map(column => <th key={column} scope="col">{column}</th>)}</tr></thead>
        {flips.items.map(group => <ItemGroup key={group.item_id} group={group} forced={forced} />)}
      </table>
    </div>
  </>
}
