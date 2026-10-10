import { useEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { api, shapes } from '../api.js'
import Link from '../Link.jsx'
import { quoteFieldOrder, validateQuote } from '../quoteRequest.js'

// QuoteLookup is the workspace's transient research tool (issue #187): one
// GET /api/quote/{item_id} for any item, rendered exactly as received. It is
// separate from Recommendations on purpose -- it shares no state with the
// current run, never requests a run or a Decision, and its result has no
// Decision controls. Nothing here sends a request until a deliberate lookup.
// Changing an input discards a reply still on its way.

const counts = new Intl.NumberFormat()
const gp = value => `${counts.format(value)} gp`
const gpDecimal = value => `${value} gp`
const NO_PROPOSAL = 'No market proposal'

function horizonLabel(minutes) {
  return minutes % 60 === 0 ? `${minutes / 60} h (${minutes} minutes)` : `${minutes} minutes`
}

const seconds = count => `${count} ${count === 1 ? 'second' : 'seconds'}`

function failure(error) {
  switch (error.kind) {
    case 'not_found': return ['Unknown item', 'Flip does not list an item with this id. Check the id and look it up again.']
    case 'invalid': return ['Flip rejected these inputs', 'No Quote was produced. Correct the inputs and look up again.', error.detail]
    case 'rate_limited': return ['Too many Quote lookups', `Quotes were requested too often for this Account. ${error.retryAfter ? `Look up again in ${seconds(error.retryAfter)}.` : 'Try again shortly.'}`]
    case 'unavailable': return ['Market scoring is unavailable', 'Flip cannot price this item right now. Try again later, after the next market update.', error.detail]
    case 'verification_required': return ['Verify your email', 'Your Account must be verified before Flip can quote items. Open the verification link sent to your email, then return here.']
    case 'network': return ['Connection lost', 'Flip did not answer, so no Quote is shown. Look up again.']
    case 'parse':
    case 'shape': return ['Unreadable response', 'Flip sent a response this page could not read, so no Quote is shown. Look up again.']
    case 'server': return ['Quote could not be produced', 'Flip hit an error. Look up again.']
    default: return ['Quote could not be requested', error.message]
  }
}

function Fact({ term, children }) {
  return <div className="fact"><dt>{term}</dt><dd>{children}</dd></div>
}

const orNone = (value, format) => value === null ? NO_PROPOSAL : format(value)

function QuoteResult({ quote, headingRef }) {
  const noLiveCapacity = quote.live_capped && quote.qty === 0
  return <section className="quote-outcome quote-result" aria-labelledby="quote-title">
    <h3 id="quote-title" ref={headingRef} tabIndex={-1}>{quote.name}<span className="item-id">Item {quote.item_id}</span></h3>
    <p className="quote-note">Research only. A Quote is not a Recommendation and cannot be accepted or skipped.</p>
    {quote.rejected !== null && <div className="quote-rejected" role="note">
      <strong>Rejected: {quote.rejected}</strong>
      <span> Flip would not recommend this item, but it is still priced below.</span>
    </div>}
    {quote.live_capped && <div className="quote-capped" role="note">
      <strong>{noLiveCapacity ? 'No live capacity.' : 'Limited live capacity.'}</strong>
      <span> {quote.full_qty === null ? '' : `The market plan fits ${counts.format(quote.full_qty)} units, but `}your gold, free Slots, holdings or buy limit {noLiveCapacity ? 'leave nothing to buy right now.' : `leave ${counts.format(quote.qty)} units available to buy right now.`}</span>
    </div>}
    <div className="suggestion-groups">
      <section className="price-group passive" aria-label="Quote plan">
        <p className="group-label">Passive plan</p>
        <dl>
          <Fact term="Passive buy">{orNone(quote.buy, gp)}</Fact>
          <Fact term="Passive sell">{orNone(quote.sell, gp)}</Fact>
          <Fact term="Quantity">{orNone(quote.qty, counts.format)}</Fact>
          <Fact term="Net per unit">{orNone(quote.net_unit, gpDecimal)}</Fact>
          <Fact term="Expected profit">{orNone(quote.e_profit, gpDecimal)}</Fact>
          <Fact term="Score">{orNone(quote.score, String)}</Fact>
          <Fact term="Full quantity">{orNone(quote.full_qty, counts.format)}</Fact>
        </dl>
      </section>
      <section className="price-group instant" aria-label="Quote instant prices">
        <p className="group-label">Instant prices · market, not your offer</p>
        <dl>
          <Fact term="Instant buy">{quote.insta_buy === null ? 'Unknown' : gp(quote.insta_buy)}</Fact>
          <Fact term="Instant sell">{quote.insta_sell === null ? 'Unknown' : gp(quote.insta_sell)}</Fact>
        </dl>
      </section>
      <section className="price-group history" aria-label="Quote history and limits">
        <p className="group-label">Your history and limits</p>
        <dl>
          <Fact term="Your last buy">{quote.last_buy_price === null ? 'No buys yet' : gp(quote.last_buy_price)}</Fact>
          <Fact term="Your last sell">{quote.last_sell_price === null ? 'No sells yet' : gp(quote.last_sell_price)}</Fact>
          <Fact term="Remaining buy limit">{counts.format(quote.remaining_buy_limit)}</Fact>
          <Fact term="Gold counted">{gp(quote.remaining_gold)}</Fact>
          <Fact term="Free Slots counted">{quote.remaining_slots}</Fact>
          <Fact term="Open Offers">{quote.open_offers}</Fact>
        </dl>
      </section>
    </div>
  </section>
}

function QuoteFailure({ error, headingRef }) {
  const [title, text, detail] = failure(error)
  return <section className="quote-outcome quote-failure" role="alert" aria-labelledby="quote-title">
    <h3 id="quote-title" ref={headingRef} tabIndex={-1}>{title}</h3>
    <p>{text}</p>
    {detail && <p className="server-detail">Flip said: {detail}</p>}
    {error.kind === 'verification_required' && <Link className="text-link" to="/verify-email">Enter a verification link</Link>}
  </section>
}

const labels = {
  item: ['Quote item id', 'The numeric id of any item, such as 561 for Nature rune.'],
  gold: ['Quote gold', 'Coins to size the plan with.'],
  activeOffers: ['Quote live Offers', 'Complete active buy and sell snapshot as JSON. Enter [] for none. Each Offer: {"slot":0,"item_id":555,"is_buy":true}.'],
  slots: ['Quote Slots', 'Grand Exchange Slots free for it, 0 to 8.'],
  horizon: ['Quote Horizon'],
}

export default function QuoteLookup({ preferences }) {
  const available = preferences.available_horizons
  const savedDefault = preferences.default_horizon_minutes
  const defaultOffered = available.includes(savedDefault)
  const [fields, setFields] = useState(() => ({ item: '', gold: '', slots: '', activeOffers: '', horizon: defaultOffered ? String(savedDefault) : '' }))
  const [errors, setErrors] = useState({})
  const [lookup, setLookup] = useState({ kind: 'idle' })
  const inputs = useRef({})
  const outcome = useRef(null)
  // active is synchronous so an input event discards an in-flight reply
  // before React schedules its updates.
  const active = useRef(null)

  useEffect(() => { if (lookup.kind === 'result' || lookup.kind === 'failed') outcome.current?.focus() }, [lookup])
  useEffect(() => () => active.current?.abort(), [])

  function change(name) {
    return event => {
      const value = event.target.value
      setFields(current => ({ ...current, [name]: value }))
      setErrors(current => { const { [name]: _, ...rest } = current; return rest })
      active.current?.abort()
      active.current = null
      setLookup(current => current.kind === 'working' ? { kind: 'idle' } : current)
    }
  }

  async function submit(event) {
    event.preventDefault()
    if (active.current) return
    const checked = validateQuote(fields, available)
    if (checked.errors) {
      flushSync(() => setErrors(checked.errors))
      inputs.current[quoteFieldOrder.find(name => checked.errors[name])]?.focus()
      return
    }
    setErrors({})
    const controller = new AbortController()
    active.current = controller
    setLookup({ kind: 'working' })
    try {
      const quote = await api.get(checked.path, shapes.quote, { signal: controller.signal })
      if (active.current !== controller) return
      active.current = null
      setLookup({ kind: 'result', quote })
    } catch (error) {
      if (active.current !== controller) return
      active.current = null
      if (error.kind === 'aborted' || error.kind === 'unauthorized') return
      setLookup({ kind: 'failed', error })
    }
  }

  function control(name) {
    const described = [`quote-${name}-hint`, errors[name] && `quote-${name}-error`].filter(Boolean).join(' ')
    return { id: `quote-${name}`, name: `quote-${name}`, value: fields[name], onChange: change(name), ref: element => { inputs.current[name] = element }, 'aria-invalid': errors[name] ? true : undefined, 'aria-describedby': described }
  }

  function field(name, input, hint) {
    return <div className={`workspace-field field-quote-${name}`}>
      <label htmlFor={`quote-${name}`}>{labels[name][0]}</label>
      {input}
      <small id={`quote-${name}-hint`}>{hint ?? labels[name][1]}</small>
      {errors[name] && <p id={`quote-${name}-error`} className="field-error">{errors[name]}</p>}
    </div>
  }

  const working = lookup.kind === 'working'
  return <section className="quote-lookup" aria-labelledby="quote-lookup-title">
    <h2 id="quote-lookup-title">Quote lookup</h2>
    <p className="detail">Price any item, inside or outside the recommendation pool. A Quote is research: it does not change the run above and is never saved.</p>
    <form className="workspace-form" noValidate onSubmit={submit} aria-label="Look up a Quote">
      {field('item', <input {...control('item')} inputMode="numeric" autoComplete="off" />)}
      {field('gold', <input {...control('gold')} inputMode="numeric" autoComplete="off" />)}
      {field('activeOffers', <textarea {...control('activeOffers')} rows={2} autoComplete="off" />)}
      {field('slots', <input {...control('slots')} inputMode="numeric" autoComplete="off" />)}
      {field('horizon', <select {...control('horizon')}>
        {!defaultOffered && <option value="" disabled>Choose a Horizon</option>}
        {available.map(minutes => <option key={minutes} value={String(minutes)}>{horizonLabel(minutes)}</option>)}
      </select>, defaultOffered ? `Your saved default is ${horizonLabel(savedDefault)}.` : `Your saved default, ${horizonLabel(savedDefault)}, is not offered now; choose another.`)}
      <div className="workspace-actions">
        <button type="submit" disabled={working}>{working ? 'Looking up…' : 'Look up Quote'}</button>
      </div>
    </form>
    {working && <div className="notice-box" role="status">Looking up Quote…</div>}
    {lookup.kind === 'result' && <QuoteResult quote={lookup.quote} headingRef={outcome} />}
    {lookup.kind === 'failed' && <QuoteFailure error={lookup.error} headingRef={outcome} />}
  </section>
}
