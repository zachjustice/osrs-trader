import { useCallback, useEffect, useMemo, useState } from 'react'
import './App.css'
import FilterBar from './FilterBar'
import FlipLog from './FlipLog'
import Graph from './Graph'
import TopEarners from './TopEarners'
import { readFilters, resolveRange, writeFilters } from './filters'
import { setOverride } from './overrides'
import { fmtGp, fmtTime } from './format'

const IN_FLIGHT_STATES = new Set(['BUYING', 'SELLING'])
// States whose fills participate in matching -- only these can meaningfully be
// reclassified (in-flight / zero-fill offers never enter the flip pool).
const PARTICIPATING_STATES = new Set(['BOUGHT', 'SOLD', 'CANCELLED_BUY', 'CANCELLED_SELL'])

function OverrideControls({ offer, onOverride, busy }) {
  const ov = offer.override
  const canOverride = PARTICIPATING_STATES.has(offer.state) && offer.qty_filled > 0
  if (!canOverride) return <span className="muted">—</span>
  return (
    <span className="override-controls">
      <button
        type="button"
        disabled={busy}
        className={ov === 'not_flip' ? 'ov-btn active' : 'ov-btn'}
        title="Exclude this offer from flip matching (personal buy/sale)"
        onClick={() => onOverride(offer.uuid, ov === 'not_flip' ? null : 'not_flip')}
      >
        not flip
      </button>
      <button
        type="button"
        disabled={busy}
        className={ov === 'force_flip' ? 'ov-btn active' : 'ov-btn'}
        title={
          offer.completed_at_ms == null && offer.posted_at_ms == null
            ? 'No effect: this offer has neither a completion nor a posted time, so it has no deterministic place in FIFO order and stays excluded.'
            : "Force this offer into flip matching. Only affects offers the default heuristic excludes (unknown completion time); such an offer is ordered by its posted time. Otherwise a no-op except clearing a not_flip."
        }
        onClick={() => onOverride(offer.uuid, ov === 'force_flip' ? null : 'force_flip')}
      >
        force flip
      </button>
      {ov && (
        <button type="button" disabled={busy} className="ov-btn clear"
          title="Clear override (restore default classification)"
          onClick={() => onOverride(offer.uuid, null)}>
          clear
        </button>
      )}
    </span>
  )
}

function Ledger({ offers, range, onOverride, busy }) {
  const filtered = useMemo(() => {
    if (range.start === null && range.end === null) return offers
    return offers.filter((o) => {
      // Raw ledger has no single "profit recognition" anchor per offer, so
      // range-filter by completed time (falling back to posted time for
      // in-flight offers, which have no completed_at_ms yet).
      const t = o.completed_at_ms ?? o.posted_at_ms
      if (t === null || t === undefined) return true // keep offers we can't place in time
      const sec = t / 1000
      if (range.start !== null && sec < range.start) return false
      if (range.end !== null && sec > range.end) return false
      return true
    })
  }, [offers, range])

  if (filtered.length === 0) {
    return <p>No offers in this range.</p>
  }

  return (
    <table>
      <thead>
        <tr>
          <th>Item</th>
          <th>Side</th>
          <th>Price</th>
          <th>Qty filled / total</th>
          <th>State</th>
          <th>Posted</th>
          <th>Completed</th>
          <th>Classification</th>
        </tr>
      </thead>
      <tbody>
        {filtered.map((o) => {
          const cls = [
            IN_FLIGHT_STATES.has(o.state) ? 'in-flight' : '',
            o.override ? 'overridden' : '',
          ].filter(Boolean).join(' ')
          return (
            <tr key={o.uuid} className={cls}>
              <td>
                {o.item_name}
                {o.override && (
                  <span className="badge override" title={`Manually classified: ${o.override}`}>
                    {o.override === 'not_flip' ? 'not flip' : 'force flip'}
                  </span>
                )}
              </td>
              <td>{o.is_buy ? 'Buy' : 'Sell'}</td>
              <td>{fmtGp(o.price)}</td>
              <td>{o.qty_filled} / {o.qty_total}</td>
              <td>
                {o.state}
                {IN_FLIGHT_STATES.has(o.state) && <span className="badge">in-flight</span>}
              </td>
              <td>{fmtTime(o.posted_at_ms)}</td>
              <td>{fmtTime(o.completed_at_ms)}</td>
              <td><OverrideControls offer={o} onOverride={onOverride} busy={busy} /></td>
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}

function App() {
  const [tab, setTab] = useState('flips')
  const [offers, setOffers] = useState([])
  const [error, setError] = useState(null)
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [overrideBusy, setOverrideBusy] = useState(false)
  // Bumped after a successful import OR override change so every child view
  // (FlipLog / Graph / TopEarners) re-fetches and the numbers all agree.
  const [refreshToken, setRefreshToken] = useState(0)

  // Global filter state (date range + item), synced to the URL query string.
  const [filters, setFilters] = useState(() => readFilters())

  useEffect(() => {
    const onPopState = () => setFilters(readFilters())
    window.addEventListener('popstate', onPopState)
    return () => window.removeEventListener('popstate', onPopState)
  }, [])

  const updateFilters = useCallback((next) => {
    setFilters(next)
    writeFilters(next)
  }, [])

  // Concrete epoch-second bounds for API calls; presets are re-resolved
  // relative to "now" on every render (see filters.js).
  const range = useMemo(() => resolveRange(filters), [filters])

  const loadOffers = useCallback(async () => {
    setError(null)
    try {
      const res = await fetch('/api/offers')
      if (!res.ok) throw new Error(`GET /api/offers failed: ${res.status}`)
      setOffers(await res.json())
    } catch (err) {
      setError(err.message)
    }
  }, [])

  useEffect(() => {
    setLoading(true)
    loadOffers().finally(() => setLoading(false))
  }, [loadOffers])

  const handleRefresh = async () => {
    setRefreshing(true)
    setError(null)
    try {
      const res = await fetch('/api/import', { method: 'POST' })
      if (!res.ok) {
        const body = await res.json().catch(() => ({}))
        throw new Error(body.detail || `POST /api/import failed: ${res.status}`)
      }
      await loadOffers()
      setRefreshToken((t) => t + 1)
    } catch (err) {
      setError(err.message)
    } finally {
      setRefreshing(false)
    }
  }

  // Apply an override, then refetch everything so all views re-flow together
  // (an override silently re-flows FIFO matching -- other lots' P/L can change).
  const handleOverride = useCallback(async (uuid, value) => {
    setOverrideBusy(true)
    setError(null)
    try {
      await setOverride(uuid, value)
      await loadOffers()
      setRefreshToken((t) => t + 1)
    } catch (err) {
      setError(err.message)
    } finally {
      setOverrideBusy(false)
    }
  }, [loadOffers])

  // uuid -> override map, for FlipLog to badge a lot whose buy/sell is overridden.
  const overrideMap = useMemo(() => {
    const m = {}
    for (const o of offers) if (o.override) m[o.uuid] = o.override
    return m
  }, [offers])

  // Item options for the searchable select: derived from the raw ledger
  // (items present at all), not re-fetched separately.
  const itemOptions = useMemo(() => {
    const names = new Set(offers.map((o) => o.item_name).filter(Boolean))
    return [...names].sort()
  }, [offers])

  return (
    <div id="app">
      <header>
        <h1>Flip Trading</h1>
        <button type="button" onClick={handleRefresh} disabled={refreshing}>
          {refreshing ? 'Refreshing…' : 'Refresh'}
        </button>
      </header>

      <FilterBar filters={filters} onChange={updateFilters} itemOptions={itemOptions} />

      <nav className="tabs">
        <button
          type="button"
          className={tab === 'flips' ? 'tab active' : 'tab'}
          onClick={() => setTab('flips')}
        >
          Flip Log
        </button>
        <button
          type="button"
          className={tab === 'graph' ? 'tab active' : 'tab'}
          onClick={() => setTab('graph')}
        >
          Graph
        </button>
        <button
          type="button"
          className={tab === 'top-earners' ? 'tab active' : 'tab'}
          onClick={() => setTab('top-earners')}
        >
          Top Earners
        </button>
        <button
          type="button"
          className={tab === 'ledger' ? 'tab active' : 'tab'}
          onClick={() => setTab('ledger')}
        >
          Raw Ledger
        </button>
      </nav>

      {error && <div className="error">{error}</div>}

      {tab === 'flips' && (
        <FlipLog
          refreshToken={refreshToken}
          range={range}
          item={filters.item}
          onItemChange={(item) => updateFilters({ ...filters, item })}
          onOverride={handleOverride}
          overrideMap={overrideMap}
          overrideBusy={overrideBusy}
        />
      )}

      {tab === 'graph' && <Graph refreshToken={refreshToken} range={range} />}

      {tab === 'top-earners' && <TopEarners refreshToken={refreshToken} range={range} />}

      {tab === 'ledger' && (
        loading ? (
          <p>Loading…</p>
        ) : offers.length === 0 && !error ? (
          <p>No offers imported yet.</p>
        ) : (
          <Ledger offers={offers} range={range} onOverride={handleOverride} busy={overrideBusy} />
        )
      )}
    </div>
  )
}

export default App
