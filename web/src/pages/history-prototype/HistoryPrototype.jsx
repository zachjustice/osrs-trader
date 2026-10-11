// Throwaway: three History layouts on /history, selected through ?variant=A|B|C.
import { useEffect, useId, useRef, useState } from 'react'
import { bounds, compact, date, flips, items, now, number, series, signed, zone } from './mock.js'
import { icons } from './icons.js'
import './prototype.css'

const variants = { A: 'Horizon', B: 'Balance sheet', C: 'Daily pulse' }
const defaults = { tab: 'overview', range: '7d', query: '', outcome: 'all', start: '2026-10-04', end: '2026-10-10', open: null, limit: 10 }

function Profit({ value, className = '' }) {
  return <span className={`${value < 0 ? 'loss' : value > 0 ? 'gain' : ''} ${className}`}>{signed(value)} <small>gp</small></span>
}

function Chart({ points, selected, setSelected }) {
  const id = useId().replaceAll(':', '')
  const svg = useRef(null)
  const [width, setWidth] = useState(800)
  useEffect(() => {
    const observer = new ResizeObserver(([entry]) => setWidth(Math.max(280, entry.contentRect.width)))
    observer.observe(svg.current)
    return () => observer.disconnect()
  }, [])
  const at = Math.min(selected ?? points.length - 1, points.length - 1)
  const current = points[at]
  const low = Math.min(0, ...points.map(p => p.profit))
  const high = Math.max(1, ...points.map(p => p.profit))
  const pad = (high - low) * .12
  const y = value => 228 - (value - low + pad) / (high - low + pad * 2) * 200
  const x = index => 55 + index / Math.max(1, points.length - 1) * (width - 70)
  const path = points.map((p, i) => `${i ? 'L' : 'M'}${x(i)},${y(p.profit)}`).join(' ')
  const ticks = [low, low + (high - low) / 2, high]
  return <section className="chart-block" aria-label="Cumulative profit chart">
    <div className="chart-top"><div><h2>Cumulative profit</h2><p>Starts at zero for your selected range</p></div><span className="chart-key">After GE tax</span></div>
    <div className="chart-readout" aria-live="polite"><span>{date(current.at, { hour: 'numeric', minute: '2-digit' })}</span><Profit value={current.profit} /></div>
    <svg ref={svg} viewBox={`0 0 ${width} 265`} role="img" aria-label={`Cumulative profit starts at zero and ends at ${signed(points.at(-1).profit)} gold. Losses move the line down.`} onPointerMove={event => { const rect = event.currentTarget.getBoundingClientRect(); setSelected(Math.max(0, Math.min(points.length - 1, Math.round(((event.clientX - rect.left) / rect.width * width - 55) / (width - 70) * (points.length - 1))))) }}>
      <defs><linearGradient id={id} x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stopColor="#91cfc9" stopOpacity=".18"/><stop offset="100%" stopColor="#91cfc9" stopOpacity="0"/></linearGradient></defs>
      {ticks.map((tick, i) => <g key={i}><line x1="55" x2={width - 15} y1={y(tick)} y2={y(tick)} className="gridline"/><text x="43" y={y(tick) + 4} textAnchor="end">{compact(tick)}</text></g>)}
      <path d={`${path} L${width - 15},${y(0)} L55,${y(0)} Z`} fill={`url(#${id})`}/>
      <path d={path} className="profit-line"/>
      <line x1={x(at)} x2={x(at)} y1="20" y2="235" className="cursor-line"/>
      <circle cx={x(at)} cy={y(current.profit)} r="5" className="chart-dot"/>
      {[0, Math.floor((points.length - 1) / 2), points.length - 1].map((i, n) => <text key={n} x={x(i)} y="258" textAnchor={n === 0 ? 'start' : n === 2 ? 'end' : 'middle'}>{date(points[i].at)}</text>)}
    </svg>
    <label className="scrubber"><span>Explore chart</span><input aria-label="Explore chart values" type="range" min="0" max={points.length - 1} value={at} onChange={event => setSelected(Number(event.target.value))}/></label>
    <details className="values"><summary>Exact chart values</summary><div className="values-scroll"><table><caption>Cumulative realized profit after tax; daily or hourly bucket endpoints.</caption><thead><tr><th>Through</th><th>Profit</th><th>Cumulative</th></tr></thead><tbody>{points.map((p, i) => <tr key={i}><td>{date(p.at, { hour: 'numeric', minute: '2-digit' })}</td><td>{signed(p.delta)}</td><td>{signed(p.profit)} gp</td></tr>)}</tbody></table></div></details>
  </section>
}

function Summary({ total, count, onFlips }) {
  return <section className="earnings"><p className="eyebrow">REALIZED PROFIT</p><Profit value={total} className="total"/><p className="tax-note">After Grand Exchange tax</p><button className="count-link" onClick={onFlips}><strong>{number(count)}</strong> completed Flips <span>↗</span></button></section>
}

function Daily({ points, selected, setSelected }) {
  const daily = points.slice(1)
  return <aside className="daily"><div className="section-title"><h2>By {points.length === 25 ? 'hour' : 'day'}</h2><span>Profit · gp</span></div><div className="daily-scroll">{daily.map((p, index) => <button key={p.at} className={selected === index + 1 ? 'selected' : ''} onClick={() => setSelected(index + 1)}><span>{date(p.start, points.length === 25 ? { hour: 'numeric' } : { weekday: 'short' })}<small>{p.count} Flips</small></span><span className={p.delta < 0 ? 'loss' : 'gain'}>{signed(p.delta)}</span></button>).reverse()}</div></aside>
}

function FlipDetails({ flip }) {
  const parts = [['Matched buy cost', number(flip.cost)], ['Gross sale proceeds', number(flip.gross)], ['GE tax', `−${number(flip.tax)}`], ['Net sale proceeds', number(flip.net)], ['Buy / unit', number(flip.buy)], ['Sell / unit', number(flip.sell)]]
  return <div className="flip-detail" id={`details-${flip.id}`}>
    <div className="detail-heading"><span>HOW THIS FLIP ADDS UP</span><span>{flip.lots} matched {flip.lots === 1 ? 'lot' : 'lots'}</span></div>
    {flip.sold !== flip.qty && <p className="partial-note">Partially matched: {number(flip.qty)} of {number(flip.sold)} sold units have known buy costs. Profit covers matched units only.</p>}
    <dl>{parts.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value} <small>gp</small></dd></div>)}</dl>
    <div className="detail-bottom"><p>Holding time <strong>{flip.holding === null ? 'Unknown — buy timing unavailable' : `${Math.floor(flip.holding / 60)}h ${flip.holding % 60}m`}</strong></p><p>Net proceeds − buy cost <Profit value={flip.profit}/></p></div>
    {flip.lots > 1 && <details className="lot-details"><summary>View matched lots</summary>{Array.from({ length: flip.lots }, (_, i) => { const qty = Math.floor(flip.qty / flip.lots) + (i === 0 ? flip.qty % flip.lots : 0); return <p key={i}><span>Lot {i + 1} · {number(qty)} units</span><span>{number(qty * flip.buy)} gp buy cost</span></p> })}</details>}
  </div>
}

function FlipList({ rows, view, update }) {
  return <section className="flip-list"><div className="section-title"><div><h2>Completed Flips <span className="count-badge">{rows.length}</span></h2><p>Newest first · Profit after tax</p></div></div>
    <div className="list-columns"><span>Item / completed</span><span>Matched quantity</span><span>Profit</span><span/></div>
    {rows.slice(0, view.limit).map(flip => <article key={flip.id}><button className="flip-row" onClick={() => update({ open: view.open === flip.id ? null : flip.id })} aria-expanded={view.open === flip.id} aria-controls={`details-${flip.id}`}>
      <span className="item"><img src={icons[flip.itemId]} alt=""/><span><strong>{flip.name}</strong><small>{date(flip.completed, { hour: 'numeric', minute: '2-digit' })}{flip.qty !== flip.sold && <em>Partial match</em>}</small></span></span><span className="quantity">{number(flip.qty)}<small> units</small></span><Profit value={flip.profit}/><span className="expand">{view.open === flip.id ? '−' : '+'}</span>
    </button>{view.open === flip.id && <FlipDetails flip={flip}/>}</article>)}
    <div className="list-bottom"><span>Showing {Math.min(view.limit, rows.length)} of {rows.length}</span>{view.limit < rows.length && <button onClick={() => update({ limit: view.limit + 10 })}>Load more Flips ↓</button>}</div>
  </section>
}

export default function HistoryPrototype() {
  const [view, setView] = useState(() => ({ ...defaults, ...window.history.state?.historyPrototype }))
  const [variant, setVariant] = useState(() => variants[new URLSearchParams(location.search).get('variant')] ? new URLSearchParams(location.search).get('variant') : 'A')
  const [selected, setSelected] = useState(null)
  const [scenario, setScenario] = useState('normal')
  const [received, setReceived] = useState(now)
  const [refreshing, setRefreshing] = useState(false)
  const update = changes => {
    const next = { ...view, ...changes }
    setView(next)
    window.history.pushState({ historyPrototype: next }, '', location.href)
    setSelected(null)
  }
  const filter = changes => update({ ...changes, limit: 10, open: null })
  const switchVariant = key => {
    setVariant(key)
    const url = new URL(location.href)
    url.searchParams.set('variant', key)
    window.history.replaceState({ historyPrototype: view }, '', url)
  }
  useEffect(() => {
    const initial = { ...defaults, ...window.history.state?.historyPrototype }
    if (location.pathname !== '/history') window.history.replaceState({ historyPrototype: initial }, '', `/history${location.search}`)
    else window.history.replaceState({ historyPrototype: initial }, '', location.href)
    const back = () => { setView({ ...defaults, ...window.history.state?.historyPrototype }); setSelected(null) }
    window.addEventListener('popstate', back)
    return () => window.removeEventListener('popstate', back)
  }, [])
  useEffect(() => {
    const key = event => {
      if (!['ArrowLeft', 'ArrowRight'].includes(event.key) || event.target.closest('input, textarea, select, button, [contenteditable], [role="tablist"]')) return
      event.preventDefault()
      const keys = Object.keys(variants)
      switchVariant(keys[(keys.indexOf(variant) + (event.key === 'ArrowRight' ? 1 : 2)) % 3])
    }
    window.addEventListener('keydown', key)
    return () => window.removeEventListener('keydown', key)
  })
  const [from, to] = bounds(view.range, view.start, view.end)
  const invalid = !Number.isFinite(from) || !Number.isFinite(to) || from >= to
  const rows = (scenario === 'empty' || invalid ? [] : flips).filter(f => f.completed >= from && f.completed < to && f.name.toLowerCase().includes(view.query.trim().toLowerCase()) && (view.outcome === 'all' || (view.outcome === 'profit' ? f.profit > 0 : view.outcome === 'loss' ? f.profit < 0 : f.profit === 0)))
  const total = rows.reduce((sum, flip) => sum + flip.profit, 0)
  const points = invalid ? [] : series(rows, from, to, view.range === '24h')
  useEffect(() => {
    console.info('[History prototype]', { variant, ...view, scenario, timezone: zone, from, to, completedFlips: rows.length, realizedProfit: total, chart: points, mockSnapshot: now })
  })
  const summary = <Summary total={total} count={rows.length} onFlips={() => update({ tab: 'flips' })}/>
  const chart = <Chart points={points} selected={selected} setSelected={setSelected}/>
  const daily = <Daily points={points} selected={selected} setSelected={setSelected}/>
  const reset = () => { filter({ range: '7d', query: '', outcome: 'all', start: defaults.start, end: defaults.end }); setScenario('normal') }
  return <div className={`history-prototype variant-${variant}`}>
    <a className="skip" href="#history-content">Skip to History</a>
    <header className="site-header"><a className="brand" href="/history" aria-label="Flip History"><span>↗</span> flip<span className="brand-caption">FOR RUNELITE</span></a><nav aria-label="Primary"><a href="/history" aria-current="page">History</a><span className="account-placeholder" title="Account is outside this prototype">Account</span><span className="avatar" aria-label="Sample account">Z</span></nav></header>
    <main className="page-wrap" id="history-content"><div className="page-heading"><div><div className="eyebrow">YOUR GRAND EXCHANGE RECORD</div><h1>History</h1></div><span className="mock-badge">Mock data</span></div>
      <div className="filters"><div className="range-controls" role="group" aria-label="Date range">{[['24h', '24 hours'], ['7d', '7 days'], ['30d', '30 days'], ['all', 'All time'], ['custom', 'Custom']].map(([key, label]) => <button key={key} aria-pressed={view.range === key} onClick={() => filter({ range: key })}>{label}</button>)}</div><div className="search-controls"><label className="search"><span aria-hidden="true">⌕</span><input aria-label="Search historical items" placeholder="Search items…" list="historical-items" value={view.query} onChange={event => filter({ query: event.target.value })}/>{view.query && <button aria-label="Clear item search" onClick={() => filter({ query: '' })}>×</button>}</label><datalist id="historical-items">{items.map(item => <option key={item.id} value={item.name}/>)}</datalist><select aria-label="Outcome" value={view.outcome} onChange={event => filter({ outcome: event.target.value })}><option value="all">All outcomes</option><option value="profit">Profit</option><option value="loss">Loss</option><option value="even">Break-even</option></select></div></div>
      {view.range === 'custom' && <div className="custom-dates"><label>From <input type="date" value={view.start} max={view.end} onChange={event => filter({ start: event.target.value })}/></label><label>Through <input type="date" value={view.end} min={view.start} max="2026-10-10" onChange={event => filter({ end: event.target.value })}/></label></div>}
      <div className="range-note"><span>{invalid ? 'Choose a valid start and end date.' : `${date(from, { year: 'numeric', hour: 'numeric', minute: '2-digit' })} – ${date(to, { year: 'numeric', hour: 'numeric', minute: '2-digit' })}`} <span className="timezone">· {zone}</span></span>{(view.query || view.outcome !== 'all' || view.range !== '7d') && <button onClick={reset}>Clear filters ×</button>}</div>
      {(view.query || view.outcome !== 'all') && <div className="filter-context">Showing {view.query ? `“${view.query}”` : 'all items'} · {view.outcome === 'all' ? 'all outcomes' : view.outcome === 'even' ? 'break-even' : `${view.outcome} only`} <span>Applies to Overview and Flips</span></div>}
      <div className="tabs" role="tablist" aria-label="History view" onKeyDown={event => { if (['ArrowLeft', 'ArrowRight'].includes(event.key)) { event.preventDefault(); const next = view.tab === 'overview' ? 'flips' : 'overview'; update({ tab: next }); document.getElementById(`tab-${next}`).focus() } }}>{[['overview', 'Overview'], ['flips', 'Flips']].map(([key, label]) => <button role="tab" id={`tab-${key}`} aria-selected={view.tab === key} aria-controls="history-panel" tabIndex={view.tab === key ? 0 : -1} key={key} onClick={() => update({ tab: key })}>{label}{key === 'flips' && <span>{rows.length}</span>}</button>)}</div>
      {scenario === 'stale' && <div className="stale" role="status">Refresh failed. Showing the mock snapshot received Oct 10 at noon. <button onClick={() => setScenario('normal')}>Retry</button></div>}
      <div role="tabpanel" id="history-panel" aria-labelledby={`tab-${view.tab}`}>
        {scenario === 'loading' ? <div className="loading" role="status"><div/><div/><p>Loading History…</p></div> : invalid ? <div className="empty"><h2>Check your date range</h2><p>The start must be before the end and within the mock snapshot.</p></div> : !rows.length ? <div className="empty"><span className="empty-mark">↗</span><h2>{scenario === 'empty' ? 'Your first Flip starts here' : 'No Flips match these filters'}</h2><p>{scenario === 'empty' ? 'Connect the RuneLite Plugin and complete a buy and sell. Your realized results will appear here.' : 'Try a different item, outcome, or date range.'}</p><button onClick={reset}>{scenario === 'empty' ? 'Explore sample History' : 'Clear filters'}</button></div> : view.tab === 'flips' ? <><div className="flips-summary"><span>Filtered realized profit</span><Profit value={total}/></div><FlipList rows={rows} view={view} update={update}/></> : variant === 'A' ? <div className="overview overview-a">{summary}{chart}</div> : variant === 'B' ? <div className="overview overview-b">{summary}{chart}</div> : <div className="overview overview-c">{summary}<div className="daily-layout">{chart}{daily}</div></div>}
      </div>
      <footer><span>Last received {date(received, { hour: 'numeric', minute: '2-digit' })} · Browser receipt only</span><button disabled={refreshing} onClick={() => { setRefreshing(true); window.setTimeout(() => { setRefreshing(false); setReceived(Date.now()) }, 500) }}>{refreshing ? 'Refreshing…' : '↻ Refresh'}</button></footer>
    </main>
    {import.meta.env.DEV && <div className="prototype-tools"><label>Preview state <select aria-label="Preview state" value={scenario} onChange={event => setScenario(event.target.value)}><option value="normal">Populated</option><option value="empty">First use</option><option value="loading">Loading</option><option value="stale">Failed refresh</option></select></label><div className="prototype-switcher"><button aria-label="Previous variant" onClick={() => switchVariant(Object.keys(variants)[(Object.keys(variants).indexOf(variant) + 2) % 3])}>←</button><div><small>HISTORY PROTOTYPE</small><span>{variant} · {variants[variant]}</span></div><button aria-label="Next variant" onClick={() => switchVariant(Object.keys(variants)[(Object.keys(variants).indexOf(variant) + 1) % 3])}>→</button></div></div>}
  </div>
}
