import { useEffect, useState } from 'react'
import { fmtGp, fmtProfit, fmtStanding, fmtTime } from './format'
import { useApiData } from './useApiData'

function ItemGroup({ group, onOverride, overrideMap, busy }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <tr className="item-header" onClick={() => setOpen((o) => !o)}>
        <td colSpan={7}>
          <span className="caret">{open ? '▾' : '▸'}</span> {group.item_name}
          <span className="muted"> ({group.lots.length} lots, {group.qty.toLocaleString()} qty)</span>
        </td>
        <td className="num">{fmtProfit(group.profit)}</td>
      </tr>
      {open &&
        group.lots.map((lot, i) => {
          // A lot only appears when neither side is not_flip, but a side may
          // carry a force_flip override -- badge it so it's visibly manual.
          const buyOv = overrideMap?.[lot.buy_uuid]
          const sellOv = overrideMap?.[lot.sell_uuid]
          return (
            <tr key={`${lot.buy_uuid}-${lot.sell_uuid}-${i}`}
                className={buyOv || sellOv ? 'lot overridden' : 'lot'}>
              <td className="num">{fmtGp(lot.buy_price)}</td>
              <td className="num">{fmtGp(lot.sell_price)}</td>
              <td className="num">{lot.qty.toLocaleString()}</td>
              <td>{fmtTime(lot.buy_posted_at_ms)}</td>
              <td>{fmtTime(lot.sell_completed_at_ms)}</td>
              <td>{fmtStanding(lot.standing_ms)}</td>
              <td className="num">{fmtProfit(lot.profit)}</td>
              <td className="lot-actions">
                <button type="button" className="ov-btn" disabled={busy}
                  title="Mark this lot's BUY offer not-a-flip (removes it from the log; re-flows matching)"
                  onClick={() => onOverride(lot.buy_uuid, 'not_flip')}>
                  buy ✕
                </button>
                <button type="button" className="ov-btn" disabled={busy}
                  title="Mark this lot's SELL offer not-a-flip (removes it from the log; re-flows matching)"
                  onClick={() => onOverride(lot.sell_uuid, 'not_flip')}>
                  sell ✕
                </button>
                {(buyOv || sellOv) && (
                  <span className="badge override" title={`buy: ${buyOv || '-'}, sell: ${sellOv || '-'}`}>
                    override
                  </span>
                )}
              </td>
            </tr>
          )
        })}
    </>
  )
}

// `range` is `{ start, end }` in epoch SECONDS (or null), owned by App and
// synced to the URL. `item` is the item-name filter, also URL-synced;
// `onItemChange` lets this view's own filter input update the shared state.
function flipsUrl(item, range) {
  const params = new URLSearchParams()
  if (item) params.set('item', item)
  if (range.start !== null) params.set('start', String(range.start))
  if (range.end !== null) params.set('end', String(range.end))
  const qs = params.toString()
  return qs ? `/api/flips?${qs}` : '/api/flips'
}

function FlipLog({ refreshToken, range, item, onItemChange, onOverride, overrideMap, overrideBusy }) {
  const [itemInput, setItemInput] = useState(item)

  const url = flipsUrl(item, range)
  const { data, error, loading } = useApiData(url, [url, refreshToken])

  // Keep the local input in sync with URL-driven changes (e.g. Clear button
  // in the global Filters bar, or browser back/forward).
  useEffect(() => {
    setItemInput(item)
  }, [item])

  const applyFilter = (e) => {
    e.preventDefault()
    onItemChange(itemInput.trim())
  }

  if (loading) return <p>Loading…</p>
  if (error) return <div className="error">{error}</div>
  if (!data) return null

  const { items, totals } = data

  return (
    <div>
      <form className="filter" onSubmit={applyFilter}>
        <input
          type="text"
          placeholder="Filter by item name or id…"
          value={itemInput}
          onChange={(e) => setItemInput(e.target.value)}
        />
        <button type="submit">Filter</button>
        {item && (
          <button type="button" onClick={() => { setItemInput(''); onItemChange('') }}>
            Clear
          </button>
        )}
      </form>

      {items.length === 0 ? (
        <p>No matched flips in this range.</p>
      ) : (
        <>
          <div className="grand-total">
            Grand total: {fmtProfit(totals.profit)} across {totals.lot_count} lots
            {totals.tax > 0 && <span className="muted"> (tax paid {fmtGp(totals.tax)})</span>}
          </div>
          <table className="flip-log">
            <thead>
              <tr>
                <th>Buy price</th>
                <th>Sell price</th>
                <th>Qty</th>
                <th>Buy posted</th>
                <th>Sell completed</th>
                <th>Standing</th>
                <th>P/L</th>
                <th>Reclassify</th>
              </tr>
            </thead>
            <tbody>
              {items.map((g) => (
                <ItemGroup key={g.item_id} group={g} onOverride={onOverride}
                  overrideMap={overrideMap} busy={overrideBusy} />
              ))}
            </tbody>
          </table>
        </>
      )}
    </div>
  )
}

export default FlipLog
