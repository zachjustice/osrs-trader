// Throwaway: three History layouts on /history, selected through ?variant=A|B|C.
import { Fragment, useEffect, useId, useRef, useState } from 'react'
import { bounds, compact, date, flips, items, now, number, series, signed, zone } from './mock.js'
import { icons } from './icons.js'
import './prototype.css'

const variants = { A: 'Horizon', B: 'Balance sheet', C: 'Daily pulse' }
const defaults = { tab: 'overview', range: '7d', query: '', start: '2026-10-04', end: '2026-10-10', open: null, limit: 10, sort: 'completed', direction: 'desc' }

function Profit({ value, className = '' }) {
  return <span className={`${value < 0 ? 'loss' : value > 0 ? 'gain' : ''} ${className}`}>{signed(value)} <small>gp</small></span>
}

function Chart({ points, selected, setSelected, total, count, compactHeader }) {
  const id = useId().replaceAll(':', '')
  const svg = useRef(null)
  const [width, setWidth] = useState(800)
  useEffect(() => {
    const observer = new ResizeObserver(() => setWidth(Math.max(280, svg.current.getBoundingClientRect().width)))
    observer.observe(svg.current.parentElement)
    return () => observer.disconnect()
  }, [])
  const at = Math.min(selected ?? points.length - 1, points.length - 1)
  const current = points[at]
  const low = Math.min(0, ...points.map(p => p.profit))
  const high = Math.max(1, ...points.map(p => p.profit))
  const pad = (high - low) * .12
  const height = width < 600 ? 260 : 350
  const y = value => height - 35 - (value - low + pad) / (high - low + pad * 2) * (height - 65)
  const x = index => 55 + index / Math.max(1, points.length - 1) * (width - 70)
  const path = points.map((p, i) => `${i ? 'L' : 'M'}${x(i)},${y(p.profit)}`).join(' ')
  const ticks = [low, low + (high - low) / 2, high]
  return <section className="chart-block" aria-label="Cumulative profit chart">
    <div className="chart-top"><div><h2>Cumulative profit <span className="chart-tax">after tax</span></h2>{compactHeader && <div className="chart-summary"><Profit value={total} className="total"/><span>{number(count)} completed Flips</span></div>}</div><span className="chart-key">Profit · gp</span></div>
    <div className="chart-readout" aria-live="polite"><span>{date(current.at, { hour: 'numeric', minute: '2-digit' })}</span><Profit value={current.profit} /></div>
    <p id={`${id}-help`} className="sr-only">Cumulative profit starts at zero and ends at {signed(points.at(-1).profit)} gold after tax. Losses move the line down. Use Left and Right arrows to explore each value. Home and End select the first and last value.</p>
    <svg ref={svg} viewBox={`0 0 ${width} ${height}`} role="slider" tabIndex="0" aria-label="Cumulative profit" aria-describedby={`${id}-help`} aria-valuemin={0} aria-valuemax={points.length - 1} aria-valuenow={at} aria-valuetext={`${date(current.at, { hour: 'numeric', minute: '2-digit' })}, ${signed(current.profit)} gold`} onKeyDown={event => { if (!['ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown', 'Home', 'End'].includes(event.key)) return; event.preventDefault(); event.stopPropagation(); setSelected(event.key === 'Home' ? 0 : event.key === 'End' ? points.length - 1 : Math.max(0, Math.min(points.length - 1, at + (['ArrowRight', 'ArrowUp'].includes(event.key) ? 1 : -1)))) }} onPointerMove={event => { const rect = event.currentTarget.getBoundingClientRect(); setSelected(Math.max(0, Math.min(points.length - 1, Math.round(((event.clientX - rect.left) / rect.width * width - 55) / (width - 70) * (points.length - 1))))) }} onPointerDown={event => { const rect = event.currentTarget.getBoundingClientRect(); setSelected(Math.max(0, Math.min(points.length - 1, Math.round(((event.clientX - rect.left) / rect.width * width - 55) / (width - 70) * (points.length - 1))))) }}>
      <defs><linearGradient id={id} x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stopColor="#91cfc9" stopOpacity=".18"/><stop offset="100%" stopColor="#91cfc9" stopOpacity="0"/></linearGradient></defs>
      {ticks.map((tick, i) => <g key={i}><line x1="55" x2={width - 15} y1={y(tick)} y2={y(tick)} className="gridline"/><text x="43" y={y(tick) + 4} textAnchor="end">{compact(tick)}</text></g>)}
      <path d={`${path} L${width - 15},${y(0)} L55,${y(0)} Z`} fill={`url(#${id})`}/>
      <path d={path} className="profit-line"/>
      <line x1={x(at)} x2={x(at)} y1="20" y2={height - 30} className="cursor-line"/>
      <circle cx={x(at)} cy={y(current.profit)} r="5" className="chart-dot"/>
      {[0, Math.floor((points.length - 1) / 2), points.length - 1].map((i, n) => <text key={n} x={x(i)} y={height - 7} textAnchor={n === 0 ? 'start' : n === 2 ? 'end' : 'middle'}>{date(points[i].at)}</text>)}
    </svg>
    <table className="sr-only"><caption>Cumulative profit after tax. Exact values at each interval.</caption><thead><tr><th scope="col">Through</th><th scope="col">Profit</th><th scope="col">Cumulative</th></tr></thead><tbody>{points.map((p, i) => <tr key={i}><th scope="row">{date(p.at, { hour: 'numeric', minute: '2-digit' })}</th><td>{signed(p.delta)}</td><td>{signed(p.profit)} gp</td></tr>)}</tbody></table>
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
  const parts = [['Buy cost', number(flip.cost)], ['Sale total', number(flip.gross)], ['GE tax', `−${number(flip.tax)}`], ['Received after tax', number(flip.net)], ['Buy price / item', number(flip.buy)], ['Sell price / item', number(flip.sell)]]
  return <div className="flip-detail" id={`details-${flip.id}`}>
    {flip.sold !== flip.qty && <p className="partial-note">Buy costs are known for {number(flip.qty)} of {number(flip.sold)} items sold. These figures cover only those {number(flip.qty)} items.</p>}
    <dl>{parts.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value} <small>gp</small></dd></div>)}</dl>
    <div className="detail-bottom"><p>Time held <strong>{flip.holding === null ? 'Unknown — buy time unavailable' : `${Math.floor(flip.holding / 60)}h ${flip.holding % 60}m`}</strong></p><p>Profit after tax <Profit value={flip.profit}/></p></div>
    {flip.lots > 1 && <details className="lot-details"><summary>{flip.lots} purchases</summary>{Array.from({ length: flip.lots }, (_, i) => { const qty = Math.floor(flip.qty / flip.lots) + (i === 0 ? flip.qty % flip.lots : 0); return <p key={i}><span>Purchase {i + 1} · {number(qty)} items</span><span>{number(qty * flip.buy)} gp</span></p> })}</details>}
  </div>
}

function FlipList({ rows, view, update, total }) {
  const columns = [['name', 'Item'], ['completed', 'Completed'], ['qty', 'Quantity'], ['profit', 'Profit']]
  const sorted = [...rows].sort((a, b) => {
    const compared = view.sort === 'name' ? a.name.localeCompare(b.name) : a[view.sort] - b[view.sort]
    return compared ? compared * (view.direction === 'asc' ? 1 : -1) : b.completed - a.completed || a.id.localeCompare(b.id)
  })
  const sort = key => update({ sort: key, direction: view.sort === key ? (view.direction === 'asc' ? 'desc' : 'asc') : key === 'name' ? 'asc' : 'desc', limit: 10, open: null })
  const sortLabel = `${columns.find(([key]) => key === view.sort)?.[1]}, ${view.direction === 'asc' ? 'ascending' : 'descending'}`
  return <section className="flip-list">
    <div className="table-summary"><h2>{number(rows.length)} completed Flips</h2><span>Profit after tax <Profit value={total}/></span></div>
    <div className="mobile-sort"><label>Sort by <select aria-label="Sort Flips by" value={view.sort} onChange={event => sort(event.target.value)}>{columns.map(([key, label]) => <option key={key} value={key}>{label}</option>)}</select></label><button aria-label={`Sort ${view.direction === 'asc' ? 'descending' : 'ascending'}`} onClick={() => sort(view.sort)}>{view.direction === 'asc' ? '↑ Ascending' : '↓ Descending'}</button></div>
    <span className="sr-only" role="status">Sorted by {sortLabel}</span>
    <table className="flips-table"><caption className="sr-only">Completed Flips, sorted by {sortLabel}. Select a column heading to sort. Expand a Flip for buy cost, sale, and tax details.</caption><thead><tr>{columns.map(([key, label]) => <th key={key} scope="col" className={`column-${key}`} aria-sort={view.sort === key ? (view.direction === 'asc' ? 'ascending' : 'descending') : undefined}><button onClick={() => sort(key)}>{label}<span aria-hidden="true" className={view.sort === key ? 'active-sort' : 'sort-icon'}>{view.sort === key ? (view.direction === 'asc' ? '↑' : '↓') : '↕'}</span></button></th>)}<th scope="col"><span className="sr-only">Details</span></th></tr></thead>
      <tbody>{sorted.slice(0, view.limit).map(flip => <Fragment key={flip.id}><tr className={`flip-data-row ${view.open === flip.id ? 'is-open' : ''}`} onClick={() => update({ open: view.open === flip.id ? null : flip.id })}>
        <td className="column-name"><div className="item"><img src={icons[flip.itemId]} alt=""/><span><strong>{flip.name}</strong><small className="mobile-item-meta">{date(flip.completed, { hour: 'numeric', minute: '2-digit' })} · {number(flip.qty)} items</small>{flip.qty !== flip.sold && <small className="partial-label">Partial record</small>}</span></div></td>
        <td className="column-completed"><time dateTime={new Date(flip.completed).toISOString()}>{date(flip.completed)}<small>{date(flip.completed, { hour: 'numeric', minute: '2-digit' }).split(', ').at(-1)}</small></time></td>
        <td className="column-qty">{number(flip.qty)}</td><td className="column-profit"><Profit value={flip.profit}/></td>
        <td className="column-expand"><button className="row-expand" aria-label={`${view.open === flip.id ? 'Collapse' : 'Expand'} ${flip.name}, ${date(flip.completed, { hour: 'numeric', minute: '2-digit' })}`} aria-expanded={view.open === flip.id} aria-controls={`details-${flip.id}`}>{view.open === flip.id ? '−' : '+'}</button></td>
      </tr>{view.open === flip.id && <tr className="detail-row"><td colSpan={5}><FlipDetails flip={flip}/></td></tr>}</Fragment>)}</tbody>
    </table>
    <div className="list-bottom"><span>Showing {Math.min(view.limit, rows.length)} of {rows.length}</span>{view.limit < rows.length && <button onClick={() => update({ limit: view.limit + 10 })}>Load more Flips ↓</button>}</div>
  </section>
}

export default function HistoryPrototype() {
  const [view, setView] = useState(() => ({ ...defaults, ...window.history.state?.historyPrototype }))
  const [variant, setVariant] = useState(() => variants[new URLSearchParams(location.search).get('variant')] ? new URLSearchParams(location.search).get('variant') : 'A')
  const [compare, setCompare] = useState(() => new URLSearchParams(location.search).get('compare') === '1')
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
      if (!compare || !['ArrowLeft', 'ArrowRight'].includes(event.key) || event.target.closest('input, textarea, select, button, [contenteditable], [role="tablist"], [role="slider"]')) return
      event.preventDefault()
      const keys = Object.keys(variants)
      switchVariant(keys[(keys.indexOf(variant) + (event.key === 'ArrowRight' ? 1 : 2)) % 3])
    }
    window.addEventListener('keydown', key)
    return () => window.removeEventListener('keydown', key)
  })
  const [from, to] = bounds(view.range, view.start, view.end)
  const invalid = !Number.isFinite(from) || !Number.isFinite(to) || from >= to
  const rows = (scenario === 'empty' || invalid ? [] : flips).filter(f => f.completed >= from && f.completed < to && f.name.toLowerCase().includes(view.query.trim().toLowerCase()))
  const total = rows.reduce((sum, flip) => sum + flip.profit, 0)
  const points = invalid ? [] : series(rows, from, to, view.range === '24h')
  useEffect(() => {
    console.info('[History prototype]', { variant, ...view, scenario, timezone: zone, from, to, completedFlips: rows.length, realizedProfit: total, chart: points, mockSnapshot: now })
  })
  const summary = <Summary total={total} count={rows.length} onFlips={() => update({ tab: 'flips' })}/>
  const chart = <Chart points={points} selected={selected} setSelected={setSelected} total={total} count={rows.length} compactHeader={variant === 'A'}/>
  const daily = <Daily points={points} selected={selected} setSelected={setSelected}/>
  const reset = () => { filter({ range: '7d', query: '', start: defaults.start, end: defaults.end }); setScenario('normal') }
  return <div className={`history-prototype variant-${variant}`}>
    <a className="skip" href="#history-content">Skip to History</a>
    <header className="site-header"><a className="brand" href="/history" aria-label="Flip History"><span>↗</span> flip<span className="brand-caption">FOR RUNELITE</span></a><nav aria-label="Primary"><a href="/history" aria-current="page">History</a><span className="account-placeholder" title="Account is outside this prototype">Account</span><span className="avatar" aria-label="Sample account">Z</span></nav></header>
    <main className="page-wrap" id="history-content">
      <div className="page-heading"><h1>History</h1><div className="header-tools"><span className="mock-badge">Mock data</span><div className="refresh-control"><button disabled={refreshing} onClick={() => { setRefreshing(true); window.setTimeout(() => { setRefreshing(false); setReceived(Date.now()); if (scenario === 'stale' || scenario === 'loading') setScenario('normal') }, 500) }}>{refreshing ? 'Refreshing…' : '↻ Refresh'}</button><span title={'Browser receipt only; sample records remain fixed at ' + date(now, { hour: 'numeric', minute: '2-digit' })}>Received {date(received, { hour: 'numeric', minute: '2-digit' })}</span></div></div></div>
      <div className="tabs" role="tablist" aria-label="History view" onKeyDown={event => { if (['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) { event.preventDefault(); const next = event.key === 'Home' ? 'overview' : event.key === 'End' ? 'flips' : view.tab === 'overview' ? 'flips' : 'overview'; update({ tab: next }); document.getElementById('tab-' + next).focus() } }}>{[['overview', 'Overview'], ['flips', 'Flips']].map(([key, label]) => <button role="tab" id={'tab-' + key} aria-selected={view.tab === key} aria-controls="history-panel" tabIndex={view.tab === key ? 0 : -1} key={key} onClick={() => update({ tab: key })}>{label}</button>)}</div>
      <div role="tabpanel" id="history-panel" aria-labelledby={'tab-' + view.tab}>
        <div className="filters"><div className="range-controls" role="group" aria-label="Date range">{[['24h', '24 hours'], ['7d', '7 days'], ['30d', '30 days'], ['all', 'All time'], ['custom', 'Custom']].map(([key, label]) => <button key={key} aria-pressed={view.range === key} onClick={() => filter({ range: key })}>{label}</button>)}</div><div className="search-controls"><label className="search"><span aria-hidden="true">⌕</span><input aria-label="Search historical items" placeholder="Search items…" list="historical-items" value={view.query} onChange={event => filter({ query: event.target.value })}/>{view.query && <button aria-label="Clear item search" onClick={() => filter({ query: '' })}>×</button>}</label><datalist id="historical-items">{items.map(item => <option key={item.id} value={item.name}/>)}</datalist></div></div>
        {view.range === 'custom' && <div className="custom-dates"><label>From <input type="date" value={view.start} max={view.end} onChange={event => filter({ start: event.target.value })}/></label><label>Through <input type="date" value={view.end} min={view.start} max="2026-10-10" onChange={event => filter({ end: event.target.value })}/></label></div>}
        <div className="range-note"><span>{invalid ? 'Choose a valid start and end date.' : date(from, { year: 'numeric', hour: 'numeric', minute: '2-digit' }) + ' – ' + date(to, { year: 'numeric', hour: 'numeric', minute: '2-digit' })} <span className="timezone">· {zone}</span></span>{(view.query || view.range !== '7d') && <button onClick={reset}>Clear filters ×</button>}</div>
        {scenario === 'stale' && <div className="stale" role="status">Couldn’t refresh. Showing the last received results. <button onClick={() => setScenario('normal')}>Retry</button></div>}
        {scenario === 'loading' ? <div className="loading" role="status"><div/><div/><p>Loading History…</p></div> : invalid ? <div className="empty"><h2>Check your date range</h2><p>The start must be before the end and within the mock snapshot.</p></div> : !rows.length ? <div className="empty"><span className="empty-mark">↗</span><h2>{scenario === 'empty' ? 'Your first Flip starts here' : 'No Flips match these filters'}</h2><p>{scenario === 'empty' ? 'Connect the RuneLite Plugin and complete a buy and sell. Your results will appear here.' : 'Try a different item or date range.'}</p><button onClick={reset}>{scenario === 'empty' ? 'Explore sample History' : 'Clear filters'}</button></div> : view.tab === 'flips' ? <FlipList rows={rows} view={view} update={update} total={total}/> : variant === 'A' ? <div className="overview overview-a">{chart}</div> : variant === 'B' ? <div className="overview overview-b">{summary}{chart}</div> : <div className="overview overview-c">{summary}<div className="daily-layout">{chart}{daily}</div></div>}
      </div>
      {import.meta.env.DEV && <footer className="prototype-footer"><span>Prototype · {variants[variant]}</span><div><label>Preview <select aria-label="Preview state" value={scenario} onChange={event => setScenario(event.target.value)}><option value="normal">Populated</option><option value="empty">First use</option><option value="loading">Loading</option><option value="stale">Failed refresh</option></select></label><button onClick={() => { const next = !compare; setCompare(next); const url = new URL(location.href); if (next) url.searchParams.set('compare', '1'); else url.searchParams.delete('compare'); window.history.replaceState({ historyPrototype: view }, '', url) }}>{compare ? 'Hide comparison' : 'Compare layouts'}</button></div></footer>}
    </main>
    {import.meta.env.DEV && compare && <div className="prototype-tools"><div className="prototype-switcher"><button aria-label="Previous variant" onClick={() => switchVariant(Object.keys(variants)[(Object.keys(variants).indexOf(variant) + 2) % 3])}>←</button><div><small>HISTORY PROTOTYPE</small><span>{variant} · {variants[variant]}</span></div><button aria-label="Next variant" onClick={() => switchVariant(Object.keys(variants)[(Object.keys(variants).indexOf(variant) + 1) % 3])}>→</button></div></div>}
  </div>
}
