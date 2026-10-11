import { useEffect, useMemo, useRef, useState } from 'react'
import { api, shapes } from '../api.js'
import { useDisplay } from '../display.js'
import { historyPath, interval, useHistoryFilters } from '../historyFilters.js'
import { useRefreshRound } from '../refresh.js'
import { chosenZone } from '../zone.js'
import FilterBar from './FilterBar.jsx'
import FlipLog from './FlipLog.jsx'
import Graph from './Graph.jsx'
import { counts, gp } from '../format.js'
import { Missing, Panel, Time } from './HistoryPanel.jsx'
import Notice from './Notice.jsx'
import TopEarners from './TopEarners.jsx'

// Ledger is the verified history page (issue #188): the signed-in Account's
// Offer ledger from GET /api/offers, rendered as received -- every timestamp
// with its milliseconds, every null shown as such rather than as zero or a
// guess -- with a per-Offer override and a Refresh. Issue #189 adds the
// derived views beside it: the daily profit and cashflow graph, Top Earners
// and the Flip Log, read from GET /api/timeseries, /api/top-items and
// /api/flips under the page's filters (historyFilters.js). The filters never
// narrow the ledger itself.
//
// The page reads through one shared refresh round (refresh.js). Refresh, a
// changed filter, and the reload after an override is saved each re-read all
// four of the Account's own history GETs together, with one interval, so the
// views on screen always come from the same round and agree. Days are the
// Account's: the interval is resolved at midnight in its display timezone and
// the graph is asked for days in that same zone (tz), falling back to the
// browser's zone until its preferences load; a changed zone starts a new
// round. "Last received" is when the browser received the data. A failed read keeps what
// that view showed, labelled stale -- that view only; a view that has
// received nothing yet offers a retry instead.
//
// Setting or clearing an override is one CSRF-protected PUT
// /api/overrides/{uuid}; on success the whole round reloads, so every view
// reflects the server's classification rather than a local guess.

const views = { offers: 'Offers', timeseries: 'Daily profit and cashflow', topItems: 'Top Earners', flips: 'Flip Log' }

function sourcesFor(filters, zone) {
  return () => {
    const bounds = interval(filters, Date.now(), zone)
    return {
      offers: { path: '/api/offers', expect: shapes.offers },
      timeseries: { path: historyPath('/api/timeseries', bounds, { tz: zone }), expect: shapes.timeseries },
      topItems: { path: historyPath('/api/top-items', bounds), expect: shapes.topItems },
      flips: { path: historyPath('/api/flips', bounds, { item: filters.item }), expect: shapes.flips },
    }
  }
}

const overrideLabels = { not_flip: 'Not a flip', force_flip: 'Force flip' }

function overrideFailure(error) {
  switch (error.kind) {
    case 'not_found': return 'Flip no longer has this Offer in your Portfolio, so the override was not changed. Refresh to see the ledger as Flip has it.'
    case 'invalid': return `Flip rejected this override, so it was not changed.${error.detail ? ` Flip said: ${error.detail}` : ''}`
    case 'rate_limited': return `Overrides were changed too often for this Account. ${error.retryAfter ? `Try again in ${error.retryAfter} ${error.retryAfter === 1 ? 'second' : 'seconds'}.` : 'Try again shortly.'}`
    case 'csrf': return 'Your browser session could not be confirmed, so the override was not changed. Reload the page and try again.'
    case 'verification_required': return 'Your Account must be verified before Flip can change overrides.'
    case 'network':
    case 'parse':
    case 'shape': return 'Flip did not answer clearly, so the override may or may not have changed. Refresh to see the ledger as Flip has it.'
    default: return `The override could not be changed. ${error.message}`
  }
}

// OverrideControl toggles one Offer's override: pressing the active choice
// clears it. Its controls are disabled while its own write is in flight and
// while a round is reloading, so nothing is decided against a ledger that is
// about to change.
function OverrideControl({ offer, refreshing, refresh }) {
  const [state, setState] = useState({ kind: 'idle' })
  const mounted = useRef(true)
  useEffect(() => { mounted.current = true; return () => { mounted.current = false } }, [])

  async function choose(value) {
    if (state.kind === 'saving') return
    setState({ kind: 'saving' })
    try {
      const saved = await api.put(`/api/overrides/${encodeURIComponent(offer.uuid)}`, { override: value }, shapes.override)
      if (!mounted.current) return
      setState({ kind: 'saved', override: saved.override })
      refresh()
    } catch (error) {
      if (!mounted.current || error.kind === 'aborted' || error.kind === 'unauthorized') return
      setState({ kind: 'failed', error })
    }
  }

  const disabled = state.kind === 'saving' || refreshing
  return <div className="override">
    <span className="override-current">{offer.override === null ? 'Automatic' : overrideLabels[offer.override]}</span>
    <div className="override-actions" role="group" aria-label={`Override for ${offer.item_name}`}>
      {Object.entries(overrideLabels).map(([value, label]) => <button key={value} type="button" aria-pressed={offer.override === value} disabled={disabled}
        onClick={() => choose(offer.override === value ? null : value)}>{label}</button>)}
    </div>
    {state.kind === 'saving' && <p className="override-status" role="status">Saving…</p>}
    {state.kind === 'saved' && <p className="override-status" role="status">{state.override === null ? 'Override cleared.' : 'Override saved.'}</p>}
    {state.kind === 'failed' && <p className="override-status override-failed" role="alert">{overrideFailure(state.error)}</p>}
  </div>
}

function OfferRow({ offer, refreshing, refresh }) {
  return <tr>
    <th scope="row">
      <span className="ledger-item">{offer.item_name}</span>
      <span className="item-id">Item {offer.item_id}</span>
      <span className="ledger-uuid">{offer.uuid}</span>
    </th>
    <td>{offer.is_buy ? 'Buy' : 'Sell'}</td>
    <td className="ledger-state">{offer.state}</td>
    <td className="numeric">{gp(offer.price)}</td>
    <td className="numeric">{counts.format(offer.qty_filled)} / {counts.format(offer.qty_total)}</td>
    <td className="numeric">{offer.spent === null ? <Missing /> : gp(offer.spent)}</td>
    <td className="numeric">{offer.slot === null ? <Missing /> : offer.slot}</td>
    <td>{offer.posted_at_ms === null ? <Missing /> : <Time ms={offer.posted_at_ms} />}</td>
    <td>{offer.completed_at_ms === null ? <Missing /> : <Time ms={offer.completed_at_ms} />}</td>
    <td><Time ms={offer.imported_at_ms} /></td>
    <td><OverrideControl offer={offer} refreshing={refreshing} refresh={refresh} /></td>
  </tr>
}

const columns = ['Item', 'Side', 'State', 'Price', 'Filled / total', 'Spent', 'Slot', 'Posted', 'Completed', 'Imported', 'Override']

function OfferTable({ offers, refreshing, refresh }) {
  if (offers.length === 0) {
    return <Notice>Your Portfolio has no Offers yet. Offers appear here once the RuneLite Plugin has uploaded them.</Notice>
  }
  return <div className="ledger-scroll" role="region" aria-label="Offer ledger table" tabIndex={0}>
    <table className="ledger-table">
      <thead><tr>{columns.map(column => <th key={column} scope="col">{column}</th>)}</tr></thead>
      <tbody>{offers.map(offer => <OfferRow key={offer.uuid} offer={offer} refreshing={refreshing} refresh={refresh} />)}</tbody>
    </table>
  </div>
}

function roundStatus(round) {
  if (round.running) return round.settled ? 'Refreshing…' : 'Loading your history…'
  if (round.failed.length === 0) return 'All views refreshed.'
  const names = Object.keys(views)
  if (round.failed.length === names.length) return 'Refresh failed. Nothing could be refreshed; anything shown is stale.'
  return `Refresh partly failed. Stale: ${round.failed.map(name => views[name]).join(', ')}.`
}

export default function Ledger({ session }) {
  const [filters, setFilters] = useHistoryFilters(session.generation)
  const zone = chosenZone(useDisplay().timezone)
  const sources = useMemo(() => sourcesFor(filters, zone), [filters, zone])
  const round = useRefreshRound(sources)
  const itemOptions = round.panels.topItems.data?.items.map(item => item.item_name) ?? []
  const offers = round.panels.offers.data
  return <>
    <p className="eyebrow">Verified trading access</p>
    <h1 id="page-title">Offer history</h1>
    <p className="detail">Your realized flips, daily cashflow and every Offer in your Portfolio, as Flip last received them. Mark an Offer as not a flip, or force one to count as a flip, to change how your history is matched.</p>
    <div className="refresh-bar">
      <button type="button" onClick={round.refresh} disabled={round.running}>{round.running && round.settled ? 'Refreshing…' : 'Refresh'}</button>
      <p className="refresh-status" role="status">{roundStatus(round)}</p>
      <p className="refresh-note">Flip only knows what the RuneLite Plugin has uploaded. Upload timing and the game&apos;s connection can delay changes, so a recent trade may take a while to appear.</p>
    </div>
    <FilterBar key={JSON.stringify(filters)} filters={filters} setFilters={setFilters} itemOptions={itemOptions} />
    <Panel round={round} name="timeseries" title={views.timeseries} noun="cashflow">{data => <Graph timeseries={data} />}</Panel>
    <Panel round={round} name="topItems" title={views.topItems} noun="top items">{data => <TopEarners topItems={data} />}</Panel>
    <Panel round={round} name="flips" title={views.flips} noun="flips">{data => <FlipLog flips={data} offers={offers} item={filters.item} />}</Panel>
    <Panel round={round} name="offers" title={views.offers} noun="Offers">{data => <OfferTable offers={data} refreshing={round.running} refresh={round.refresh} />}</Panel>
  </>
}
