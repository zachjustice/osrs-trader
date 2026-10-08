// THROWAWAY: Does showing potential flips first make installation compelling?
// Three structurally different landing pages on /?variant=A|B|C in dev prototype mode.
import { useEffect, useState } from 'react'
import strength from './assets/super-strength.png'
import bracelet from './assets/regen-bracelet.png'
import scales from './assets/zulrah-scales.png'
import rune from './assets/death-rune.png'
import './prototype.css'

const items = [
  { name: 'Super strength(4)', category: 'Potion', image: strength, buy: 4210, sell: 4490, qty: 100, time: '20–40 min', path: '0,38 15,30 30,34 45,21 60,26 75,14 90,19 105,8 120,12' },
  { name: 'Regen bracelet', category: 'Equipment', image: bracelet, buy: 2185000, sell: 2260000, qty: 5, time: '1–2 hours', path: '0,40 15,35 30,37 45,28 60,31 75,18 90,22 105,12 120,5' },
  { name: "Zulrah's scales", category: 'Resource', image: scales, buy: 182, sell: 191, qty: 10000, time: '30–60 min', path: '0,35 15,25 30,30 45,22 60,26 75,12 90,17 105,9 120,11' },
  { name: 'Death rune', category: 'Rune', image: rune, buy: 192, sell: 201, qty: 10000, time: '30–60 min', path: '0,40 15,32 30,35 45,23 60,28 75,20 90,24 105,11 120,8' },
]
const number = n => n.toLocaleString('en-US')
const profit = i => (i.sell - Math.floor(i.sell * .02) - i.buy) * i.qty
const names = { A: 'The exchange', B: 'Merchant’s notebook', C: 'One good flip' }
const readVariant = () => { const v = new URLSearchParams(location.search).get('variant'); return names[v] ? v : 'C' }
function Icon({ item }) { return <span className="item-icon"><img src={item.image} alt="" /></span> }
function Trend({ item }) { return <svg className="trend" viewBox="0 0 120 48" role="img" aria-label="Illustrative price trend"><polyline points={item.path} fill="none" stroke="currentColor" strokeWidth="2" /></svg> }
function Figures({ item }) { return <dl className="figures"><div><dt>Buy at</dt><dd>{number(item.buy)} <small>gp</small></dd></div><div><dt>Sell at</dt><dd>{number(item.sell)} <small>gp</small></dd></div><div><dt>Quantity</dt><dd>{number(item.qty)}</dd></div></dl> }
function Detail({ item }) { return <div className="offer-detail"><Figures item={item} /><p>Buy cost <b>{number(item.buy * item.qty)} gp</b> · GE tax <b>{number(Math.floor(item.sell * .02) * item.qty)} gp</b></p><p>Illustrative hold: {item.time}. Prices can move and offers may not fill.</p><a className="text-link" href="#install">Get suggestions in RuneLite ↗</a></div> }
function InstallLink({ label = 'Get flip for RuneLite', className = '' }) { return <a className={`cta ${className}`} href="#install">{label}<span aria-hidden="true">↗</span></a> }
function Header() { return <header className="site-header"><a href="#" className="brand" aria-label="flip home"><span className="brand-mark">ƒ</span>flip<span className="brand-game">FOR RUNELITE</span></a><nav aria-label="Main"><a href="#pricing">Membership</a><a href="#install" className="header-install">Get the Plugin ↗</a></nav></header> }
function VariantA({ expanded, setExpanded }) { return <><section className="exchange-hero"><div className="eyebrow"><span className="status-dot" /> THE GRAND EXCHANGE, WITH A PLAN</div><h1>Flips worth<br /><em>logging in for.</em></h1><p className="intro">Your next flip starts here. Find an opportunity,<br className="desktop-break" /> put in an offer, get back to playing.</p></section><section className="exchange-board" aria-label="Example flip opportunities"><div className="board-heading"><h2>On the exchange</h2><span className="sample-label">MOCK LIVE FEED</span></div><div className="opportunity-grid">{items.map((item, idx) => <article className="opportunity" key={item.name}><div className="item-heading"><Icon item={item} /><div><span className="muted small">{item.category}</span><h3>{item.name}</h3></div><span className="item-index">0{idx + 1}</span></div><div className="profit-line"><div><span className="muted small">Potential profit · after tax</span><div className="profit">+{number(profit(item))}<small> gp</small></div></div><Trend item={item} /></div><Figures item={item} /><button className="card-action" aria-expanded={expanded === idx} onClick={() => setExpanded(expanded === idx ? null : idx)}>{expanded === idx ? 'Close breakdown' : 'See this flip'}<span>{expanded === idx ? '−' : '↗'}</span></button>{expanded === idx && <Detail item={item} />}</article>)}</div><p className="feed-note">Sample opportunities, hardcoded for this preview. Potential profit assumes the full quantity fills at these prices.</p></section><div className="conversion"><div><h2>Less searching. More flipping.</h2><p>Your gold, your slots, a plan beside your GE offers.</p></div><InstallLink /></div></> }
function VariantB({ expanded, setExpanded }) { return <section className="notebook"><div className="edition"><span>THE MERCHANT’S NOTEBOOK</span><span>VOL. 01 / SAMPLE EDITION</span></div><h1>A little market knowledge.<br /><em>A better next offer.</em></h1><div className="notebook-intro"><p>Flip for RuneLite finds opportunities for your gold.<br />Here’s what your next session could look like.</p><InstallLink label="Bring flip to your GE" /></div><div className="ledger-title"><h2>Today’s watchlist</h2><span className="sample-label">MOCK LIVE FEED</span></div><div className="ledger-columns"><span>THE OPPORTUNITY</span><span>BUY → SELL / GP</span><span>POTENTIAL / AFTER TAX</span></div>{items.map((item, idx) => <article className="ledger-entry" key={item.name}><button onClick={() => setExpanded(expanded === idx ? null : idx)} aria-expanded={expanded === idx} className="ledger-row"><span className="ledger-item"><span className="row-number">0{idx + 1}</span><Icon item={item} /><span><b>{item.name}</b><small>{number(item.qty)} to buy · {item.category}</small></span></span><span className="ledger-prices">{number(item.buy)} <span>→</span> {number(item.sell)}</span><span className="ledger-profit">+{number(profit(item))}<small>gp after tax ↗</small></span></button>{expanded === idx && <Detail item={item} />}</article>)}<p className="feed-note">Illustrative prices and quantities. Tap an item for the maths. These are examples, not current market quotes.</p><div className="notebook-note"><span>↳</span><p>You place the offers.<br /><em>We help you find the ones worth placing.</em></p></div></section> }
// Hourly mock observations from 12 hours ago through now. Last points match offers.
const histories = [
  { buy: [4050,4080,4070,4110,4160,4140,4100,4120,4170,4200,4180,4220,4210], sell: [4330,4360,4340,4390,4420,4410,4370,4410,4450,4480,4450,4500,4490] },
  { buy: [2110000,2125000,2118000,2140000,2160000,2150000,2135000,2155000,2175000,2190000,2180000,2195000,2185000], sell: [2190000,2200000,2195000,2215000,2230000,2240000,2225000,2235000,2250000,2265000,2255000,2270000,2260000] },
  { buy: [190,189,191,188,187,188,186,184,185,183,181,183,182], sell: [202,200,201,198,197,199,196,194,195,193,192,193,191] },
  { buy: [188,190,189,191,188,187,190,192,191,193,191,193,192], sell: [198,200,199,202,199,198,200,203,201,204,202,203,201] },
]
const shortPrice = value => value >= 1000000 ? `${(value / 1000000).toFixed(2)}m` : number(Math.round(value))
function PriceHistory({ item, history }) {
  const [hour, setHour] = useState(12)
  const values = [...history.buy, ...history.sell]
  const padding = (Math.max(...values) - Math.min(...values)) * .2
  const low = Math.min(...values) - padding
  const high = Math.max(...values) + padding
  const x = index => 50 + index * 25
  const y = price => 153 - (price - low) / (high - low) * 130
  const points = series => series.map((price, index) => `${x(index)},${y(price)}`).join(' ')
  const label = hour === 12 ? 'Now' : `${12 - hour}h ago`
  return <div className="price-history">
    <div className="chart-heading"><h3>Price history</h3><span>LAST 12 HOURS · MOCK</span></div>
    <div className="chart-quotes"><span className="buy-key">Buy <b>{number(history.buy[hour])}</b></span><span className="sell-key">Sell <b>{number(history.sell[hour])}</b></span><small>{label} · gp</small></div>
    <svg viewBox="0 0 370 187" role="img" aria-label={`${item.name}, mock buy and sell prices over the last 12 hours. At ${label}: buy ${number(history.buy[hour])} gp, sell ${number(history.sell[hour])} gp.`} onPointerMove={event => { const box = event.currentTarget.getBoundingClientRect(); setHour(Math.max(0, Math.min(12, Math.round(((event.clientX - box.left) / box.width * 370 - 50) / 25)))) }}>
      {[0, .5, 1].map(fraction => { const price = low + fraction * (high - low); return <g key={fraction}><line x1="50" x2="350" y1={y(price)} y2={y(price)} className="chart-grid" /><text x="40" y={y(price) + 4} textAnchor="end">{shortPrice(price)}</text></g> })}
      <polyline points={points(history.sell)} className="sell-line" />
      <polyline points={points(history.buy)} className="buy-line" />
      <line x1={x(hour)} x2={x(hour)} y1="18" y2="155" className="chart-cursor" />
      <circle cx={x(hour)} cy={y(history.sell[hour])} r="4" className="sell-dot" />
      <circle cx={x(hour)} cy={y(history.buy[hour])} r="4" className="buy-dot" />
      {[0, 6, 12].map(index => <text key={index} x={x(index)} y="178" textAnchor={index === 0 ? 'start' : index === 12 ? 'end' : 'middle'}>{index === 12 ? 'Now' : `${12 - index}h ago`}</text>)}
    </svg>
    <label className="chart-scrubber">Explore prices <input type="range" min="0" max="12" value={hour} onChange={event => setHour(Number(event.target.value))} aria-label="Hour in price history" aria-valuetext={`${label}: buy ${number(history.buy[hour])} gp, sell ${number(history.sell[hour])} gp`} /></label>
  </div>
}
function VariantC({ selected, setSelected }) {
  const item = items[selected]
  const [paused, setPaused] = useState(false)
  const [hovered, setHovered] = useState(false)
  const [focused, setFocused] = useState(false)
  const [hidden, setHidden] = useState(document.hidden)
  const [reduced, setReduced] = useState(() => matchMedia('(prefers-reduced-motion: reduce)').matches)
  const playing = !paused && !hovered && !focused && !hidden && !reduced
  useEffect(() => {
    const media = matchMedia('(prefers-reduced-motion: reduce)')
    const motion = () => setReduced(media.matches)
    const visibility = () => setHidden(document.hidden)
    media.addEventListener('change', motion)
    document.addEventListener('visibilitychange', visibility)
    return () => { media.removeEventListener('change', motion); document.removeEventListener('visibilitychange', visibility) }
  }, [])
  useEffect(() => {
    if (!playing) return
    const timer = setTimeout(() => setSelected(index => (index + 1) % items.length), 7000)
    return () => clearTimeout(timer)
  }, [playing, selected, setSelected])
  useEffect(() => { console.info('Opportunity carousel state', { selected, paused, hovered, focused, hidden, reduced, playing, intervalMs: 7000, history: histories[selected] }) }, [selected, paused, hovered, focused, hidden, reduced, playing])
  return <section className="focus-hero">
    <div className="focus-copy"><div className="eyebrow">FLIP FOR RUNELITE</div><h1>Your next <br /><em>good flip.</em></h1><p>Start with one opportunity. <br />Keep the plan right beside your offers.</p></div>
    <article className="spotlight" aria-label="Example flip opportunities" aria-roledescription="carousel" onPointerEnter={event => { if (event.pointerType === 'mouse') setHovered(true) }} onPointerLeave={() => setHovered(false)} onFocusCapture={() => setFocused(true)} onBlurCapture={event => { if (!event.currentTarget.contains(event.relatedTarget)) setFocused(false) }}>
      <div className="spotlight-top"><span className="sample-label">MOCK OPPORTUNITY</span><span>0{selected + 1} / 04</span></div>
      <div key={selected} className="opportunity-slide" role="group" aria-roledescription="slide" aria-label={`${selected + 1} of 4: ${item.name}`}>
        <div className="opportunity-summary"><div className="spotlight-item"><Icon item={item} /><span>{item.category}</span><h2>{item.name}</h2></div><div className="spotlight-profit"><span>Potential profit after tax</span><strong>+{number(profit(item))}<small> gp</small></strong></div><Figures item={item} /></div>
        <PriceHistory item={item} history={histories[selected]} />
      </div>
      <div className="carousel-controls"><div className="item-picker" aria-label="Choose example item">{items.map((i, idx) => <button key={i.name} aria-label={i.name} aria-pressed={idx === selected} onClick={() => setSelected(idx)}><Icon item={i} /></button>)}</div><button className="rotation-toggle" aria-label={paused ? 'Resume automatic slides' : 'Pause automatic slides'} aria-pressed={paused} disabled={reduced} onClick={() => setPaused(value => !value)}>{paused || reduced ? '▷' : 'Ⅱ'} <span>{reduced ? 'Manual' : paused ? 'Resume' : 'Pause'}</span></button></div>
      <div className="slide-progress" aria-hidden="true"><span key={`${selected}-${playing}`} className={playing ? 'running' : ''} /></div>
      <p className="feed-note">Hardcoded example. Assumes all {number(item.qty)} buy and sell. Offers may not fill.</p>
    </article>
    <div className="focus-cta"><InstallLink /><p>Find a flip. Place your offer. Carry on playing.</p></div>
  </section>
}
function BelowFold() { return <><section className="how-it-works" id="how"><div><span className="eyebrow">MADE FOR YOUR GE SESSION</span><h2>A plan in RuneLite.<br /><em>The offers are yours.</em></h2></div><ol><li><span>01</span><div><h3>Find your next item</h3><p>Suggestions for the gold and GE slots you have available.</p></div></li><li><span>02</span><div><h3>Keep the numbers beside you</h3><p>Buy price, sell price and quantity, right where you play. You place every offer.</p></div></li><li><span>03</span><div><h3>See what you kept</h3><p>Review completed flips and profit after tax when your session is over.</p></div></li></ol></section><section className="install-section" id="install"><span className="eyebrow">YOUR NEXT SESSION</span><h2>Take flip to the exchange.</h2><p>Install the Plugin, connect your account, then set your budget in RuneLite.</p><div className="availability"><b>Installation preview</b><p>The release link is still to be confirmed. This prototype doesn’t install a Plugin or connect an account.</p></div></section><section className="membership" id="pricing"><h2>Membership, without the mystery.</h2><div><p>Paid memberships aren’t available yet.</p><p>Pricing, included features and renewal terms will be shown here before purchase.</p></div></section><footer><a className="brand" href="#">ƒ flip</a><p>A companion for manual Grand Exchange trading.</p><span>DESIGN PROTOTYPE · MOCK DATA</span></footer></> }
function PrototypeSwitcher({ variant, change }) { return <aside className="prototype-switcher" aria-label="Prototype variants"><button aria-label="Previous design" onClick={() => change(-1)}>←</button><div><small>PROTOTYPE · {variant} / C</small><span aria-live="polite">{names[variant]}</span></div><button aria-label="Next design" onClick={() => change(1)}>→</button></aside> }
export default function LandingPrototype() {
  const [variant, setVariant] = useState(readVariant)
  const [expanded, setExpanded] = useState(null)
  const [selected, setSelected] = useState(0)
  function change(direction) { const keys = Object.keys(names); const next = keys[(keys.indexOf(variant) + direction + 3) % 3]; const url = new URL(location.href); url.searchParams.set('variant', next); url.hash = ''; history.replaceState(null, '', url); setVariant(next); setExpanded(null); window.scrollTo(0, 0) }
  useEffect(() => { document.title = 'flip — Landing page prototype'; const sync = () => setVariant(readVariant()); window.addEventListener('popstate', sync); return () => window.removeEventListener('popstate', sync) }, [])
  useEffect(() => { const key = e => { if (e.target.closest('input,textarea,select,[contenteditable]')) return; if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') { e.preventDefault(); change(e.key === 'ArrowLeft' ? -1 : 1) } }; window.addEventListener('keydown', key); return () => window.removeEventListener('keydown', key) })
  useEffect(() => { console.info('Landing prototype state', { variant, name: names[variant], expanded, selected, mockItems: items, persistence: false }) }, [variant, expanded, selected])
  return <div className={`landing-prototype variant-${variant}`}><a className="skip-link" href="#content">Skip to content</a><div className="page-wrap"><Header /><main id="content">{variant === 'A' ? <VariantA expanded={expanded} setExpanded={setExpanded} /> : variant === 'B' ? <VariantB expanded={expanded} setExpanded={setExpanded} /> : <VariantC selected={selected} setSelected={setSelected} />}<BelowFold /></main></div>{import.meta.env.DEV && <PrototypeSwitcher variant={variant} change={change} />}</div>
}
