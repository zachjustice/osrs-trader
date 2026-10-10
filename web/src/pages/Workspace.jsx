import { useEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { api, request, shapes } from '../api.js'
import Link from '../Link.jsx'
import { adoptDisplay } from '../display.js'
import { fieldOrder, validate } from '../recommendationRequest.js'
import Time from '../Time.jsx'
import Notice from './Notice.jsx'
import QuoteLookup from './QuoteLookup.jsx'

// Workspace is the verified trading page (issue #185): the operator enters
// spendable gold, free Slots, optional skip and holding ids and a Horizon,
// and asks POST /api/recommendations for a run, which is rendered exactly as
// the server returned it.
//
// A run is only ever requested by a deliberate submit or retry, never by
// rendering, focusing or navigating. Each submit is a new logical request
// with a fresh Idempotency-Key; Retry resends the current logical request --
// the identical serialized body under the same key -- so a request whose
// reply was lost cannot run twice. Changing any input ends the current
// logical request, so a retry can never send old inputs under a new meaning.
//
// Each Suggestion of the run on screen carries Accept and Skip. A click is one
// deliberate Decision: it mints a decision_id and serializes exactly the
// rendered values once, and a retry after a failure that may not have been
// answered resends that same id and text. Nothing mints a new id silently, and
// the controls stay disabled while a Decision is unresolved. A new run
// replaces the Suggestions and their controls (RunResult is keyed by its
// Recommendation).
//
// The Quote lookup below the form is a separate component with no state in
// common with the run: a Quote never touches the Suggestions on screen.
//
// Times are shown in the Account's selected timezone (Time.jsx), and the
// preferences this page loads also apply the Account's display app-wide.

const counts = new Intl.NumberFormat()
const gp = value => `${counts.format(value)} gp`
// Suggestions are an already-scored server response. Keep fractional values
// intact so the operator sees exactly the net unit, expected profit and score
// returned for this Recommendation.
const gpDecimal = value => `${value} gp`

function horizonLabel(minutes) {
  return minutes % 60 === 0 ? `${minutes / 60} h (${minutes} minutes)` : `${minutes} minutes`
}

function Fact({ term, children }) {
  return <div className="fact"><dt>{term}</dt><dd>{children}</dd></div>
}

// retryable failures saved nothing, or may not have been answered at all;
// resending the same body under the same key is safe for each of them.
const retryable = new Set(['network', 'parse', 'shape', 'server', 'unavailable', 'rate_limited'])

function failure(error) {
  switch (error.kind) {
    case 'unavailable': return ['Market scoring is unavailable', 'Flip has no current market score for this Horizon, so no Recommendations were run and nothing was saved. Try again later, after the next market update.', error.detail]
    case 'rate_limited': return ['Too many requests', `Recommendations were requested too often for this Account, and nothing was run. ${error.retryAfter ? `Retry in ${error.retryAfter} ${error.retryAfter === 1 ? 'second' : 'seconds'}.` : 'Try again shortly.'}`]
    case 'conflict': return ['This request was already used', 'Flip has already answered this request key for different inputs, so nothing new was run. Submit again to start a new request.']
    case 'invalid': return ['Flip rejected these inputs', 'Nothing was run. Correct the inputs and submit again.', error.detail]
    case 'verification_required': return ['Verify your email', 'Your Account must be verified before Flip can run Recommendations. Open the verification link sent to your email, then return here.']
    case 'network': return ['Connection lost', 'Flip did not answer, so this request may or may not have run. Retry sends the same request again, and Flip will not run it twice.']
    case 'parse':
    case 'shape': return ['Unreadable response', 'Flip sent a response this page could not read, so nothing is shown. Retry sends the same request again, and Flip will not run it twice.']
    case 'server': return ['Recommendations could not be created', 'Flip hit an error and saved nothing. Retry sends the same request again.']
    default: return ['Recommendations could not be requested', error.message]
  }
}

function RunFailure({ run, current, retry, headingRef }) {
  const [title, text, detail] = failure(run.error)
  const canRetry = retryable.has(run.error.kind) && run.sent === current
  return <section className="run-outcome run-failure" role="alert" aria-labelledby="run-title">
    <h2 id="run-title" ref={headingRef} tabIndex={-1}>{title}</h2>
    <p>{text}</p>
    {detail && <p className="server-detail">Flip said: {detail}</p>}
    {run.error.kind === 'verification_required' && <Link className="text-link" to="/verify-email">Enter a verification link</Link>}
    {canRetry && <button className="text-button" type="button" onClick={retry} disabled={run.waiting}>{run.waiting ? 'Retry available shortly' : 'Retry'}</button>}
  </section>
}

// decisionRetryable failures may not have been answered; resending the same
// id and body is safe for each of them.
const decisionRetryable = new Set(['network', 'parse', 'shape', 'server', 'unavailable', 'rate_limited'])

function decisionFailure(error, action) {
  const verb = action === 'accept' ? 'Accept' : 'Skip'
  switch (error.kind) {
    case 'conflict': return `Flip already recorded a different Decision under this Decision's id, so this ${verb} was not recorded. The values on screen were not changed.`
    case 'not_found': return `Flip no longer has this Suggestion for your Account, so this ${verb} was not recorded.`
    case 'invalid': return `Flip rejected the values on screen for this ${verb}, so it was not recorded.${error.detail ? ` Flip said: ${error.detail}` : ''}`
    case 'rate_limited': return `Decisions were sent too often for this Account. ${error.retryAfter ? `Retry in ${error.retryAfter} ${error.retryAfter === 1 ? 'second' : 'seconds'}.` : 'Try again shortly.'}`
    case 'csrf': return `Your browser session could not be confirmed, so this ${verb} was not recorded. Reload the page and try again.`
    case 'verification_required': return `Your Account must be verified before Flip can record Decisions.`
    case 'network': return `Flip did not answer, so this ${verb} may or may not have been recorded. Retry sends the same Decision again, and Flip will not record it twice.`
    case 'parse':
    case 'shape': return `Flip sent a response this page could not read, so this ${verb} may or may not have been recorded. Retry sends the same Decision again, and Flip will not record it twice.`
    case 'unavailable':
    case 'server': return `Flip could not record this ${verb}. Retry sends the same Decision again.`
    default: return error.message
  }
}

function Decision({ item, recommendationId }) {
  // state: idle | pending { attempt } | recorded { attempt, recorded } |
  // failed { attempt, error, waiting }. attempt is { id, action, bodyText }.
  const [state, setState] = useState({ kind: 'idle' })
  const busy = useRef(false)
  const mounted = useRef(true)
  const status = useRef(null)
  useEffect(() => { mounted.current = true; return () => { mounted.current = false } }, [])
  useEffect(() => {
    if (state.kind !== 'failed' || !state.waiting) return
    const timer = setTimeout(() => setState(current => current === state ? { ...state, waiting: false } : current), state.error.retryAfter * 1000)
    return () => clearTimeout(timer)
  }, [state])
  useEffect(() => { if (state.kind === 'recorded' || state.kind === 'failed') status.current?.focus() }, [state.kind, state.error])

  async function send(attempt) {
    busy.current = true
    setState({ kind: 'pending', attempt })
    try {
      const data = await request('/api/decisions', { method: 'POST', bodyText: attempt.bodyText, expect: shapes.decision })
      busy.current = false
      if (mounted.current) setState({ kind: 'recorded', attempt, recorded: data.recorded })
    } catch (error) {
      busy.current = false
      if (!mounted.current || error.kind === 'aborted' || error.kind === 'unauthorized') return
      setState({ kind: 'failed', attempt, error, waiting: error.kind === 'rate_limited' && error.retryAfter > 0 })
    }
  }

  function decide(action) {
    if (busy.current) return
    const bodyText = JSON.stringify({
      decision_id: crypto.randomUUID(), recommendation_id: recommendationId, item_id: item.item_id, action,
      buy: item.buy, sell: item.sell, qty: item.qty, net_unit: item.net_unit,
    })
    send({ id: JSON.parse(bodyText).decision_id, action, bodyText })
  }

  const retryable = state.kind === 'failed' && decisionRetryable.has(state.error.kind)
  // Accept and Skip are disabled while a Decision is unresolved -- in flight,
  // awaiting a retry of the same Decision -- and once one is recorded.
  const locked = state.kind === 'pending' || state.kind === 'recorded' || retryable
  return <div className="decision">
    <div className="decision-actions">
      <button type="button" className="decision-accept" disabled={locked} onClick={() => decide('accept')}>Accept</button>
      <button type="button" className="decision-skip" disabled={locked} onClick={() => decide('skip')}>Skip</button>
    </div>
    {state.kind === 'pending' && <p className="decision-status" role="status">Recording {state.attempt.action === 'accept' ? 'Accept' : 'Skip'}…</p>}
    {state.kind === 'recorded' && <p className="decision-status decision-recorded" role="status" tabIndex={-1} ref={status}>
      {state.attempt.action === 'accept' ? 'Accepted' : 'Skipped'} — recorded.
    </p>}
    {state.kind === 'failed' && <div className="decision-status decision-failed" role="alert" tabIndex={-1} ref={status}>
      <p>{decisionFailure(state.error, state.attempt.action)}</p>
      {retryable && <button className="text-button" type="button" disabled={state.waiting} onClick={() => send(state.attempt)}>{state.waiting ? 'Retry available shortly' : 'Retry'}</button>}
    </div>}
  </div>
}

function Suggestion({ item, index, recommendationId }) {
  const id = `suggestion-${index}`
  return <article className="suggestion" aria-labelledby={id}>
    <header><h3 id={id}>{item.name}</h3><span className="item-id">Item {item.item_id}</span></header>
    <div className="suggestion-groups">
      <section className="price-group passive" aria-label="Passive offer">
        <p className="group-label">Passive offer</p>
        <dl>
          <Fact term="Passive buy">{gp(item.buy)}</Fact>
          <Fact term="Passive sell">{gp(item.sell)}</Fact>
          <Fact term="Quantity">{counts.format(item.qty)}</Fact>
          <Fact term="Net per unit">{gpDecimal(item.net_unit)}</Fact>
          <Fact term="Expected profit">{gpDecimal(item.e_profit)}</Fact>
          <Fact term="Score">{item.score}</Fact>
        </dl>
      </section>
      <section className="price-group instant" aria-label="Instant prices">
        <p className="group-label">Instant prices · market, not your offer</p>
        <dl>
          <Fact term="Instant buy">{item.insta_buy === null ? 'Unknown' : gp(item.insta_buy)}</Fact>
          <Fact term="Instant sell">{item.insta_sell === null ? 'Unknown' : gp(item.insta_sell)}</Fact>
        </dl>
      </section>
      <section className="price-group history" aria-label="Your history and limits">
        <p className="group-label">Your history and limits</p>
        <dl>
          <Fact term="Your last buy">{item.last_buy_price === null ? 'No buys yet' : gp(item.last_buy_price)}</Fact>
          <Fact term="Your last sell">{item.last_sell_price === null ? 'No sells yet' : gp(item.last_sell_price)}</Fact>
          <Fact term="Full quantity">{counts.format(item.full_qty)}</Fact>
          <Fact term="Remaining buy limit">{counts.format(item.remaining_buy_limit)}</Fact>
        </dl>
      </section>
    </div>
    <Decision item={item} recommendationId={recommendationId} />
  </article>
}

function RunResult({ data, headingRef }) {
  return <section className="run-outcome run-result" aria-labelledby="run-title">
    <h2 id="run-title" ref={headingRef} tabIndex={-1}>Recommendation {data.recommendation_id}</h2>
    <dl className="run-facts">
      <Fact term="Scored at"><Time ms={data.score_generated_at_ms} /></Fact>
      <Fact term="Requested at"><Time ms={data.requested_at_ms} /></Fact>
      <Fact term="Horizon">{horizonLabel(data.horizon_minutes)}</Fact>
      <Fact term="Preferences version">{data.preferences_version}</Fact>
      <Fact term="Effective gold">{gp(data.remaining_gold)}</Fact>
      <Fact term="Free Slots">{data.remaining_slots}</Fact>
      <Fact term="Open Offers">{data.open_offers}</Fact>
    </dl>
    {data.items.length === 0
      ? <Notice>No Suggestions fit these inputs. The run succeeded and was saved; change the inputs to ask again.</Notice>
      : <ol className="suggestions">{data.items.map((item, index) => <li key={`${index}:${item.item_id}`}><Suggestion item={item} index={index} recommendationId={data.recommendation_id} /></li>)}</ol>}
  </section>
}

const labels = {
  gold: ['Spendable gold', 'Coins you can spend now, already net of anything committed.'],
  activeOffers: ['Active Offers', 'Complete active buy and sell snapshot as JSON. Enter [] for none. Each Offer: {"slot":0,"item_id":555,"is_buy":true}.'],
  slots: ['Free Slots', 'Grand Exchange Slots free right now, 0 to 8.'],
  skip: ['Skip item ids (optional)', 'Item ids never to suggest, separated by commas or spaces.'],
  holding: ['Holding item ids (optional)', 'Item ids you already hold, separated by commas or spaces.'],
  horizon: ['Horizon'],
}

function RecommendationForm({ preferences }) {
  const available = preferences.available_horizons
  const savedDefault = preferences.default_horizon_minutes
  const defaultOffered = available.includes(savedDefault)
  const [fields, setFields] = useState(() => ({ gold: '', slots: '', activeOffers: '', skip: '', holding: '', horizon: defaultOffered ? String(savedDefault) : '' }))
  const [errors, setErrors] = useState({})
  // attempt is the current logical request -- { key, bodyText } -- that a
  // retry resends; any input change ends it.
  const [attempt, setAttempt] = useState(null)
  const [run, setRun] = useState({ kind: 'idle' })
  const inputs = useRef({})
  const outcome = useRef(null)
  // activeRequest is deliberately synchronous: an input event must invalidate
  // an in-flight reply before React schedules its state updates.
  const activeRequest = useRef(null)

  useEffect(() => { if (run.kind === 'result' || run.kind === 'failed') outcome.current?.focus() }, [run.kind, run.sent])
  useEffect(() => {
    if (run.kind !== 'failed' || !run.waiting) return
    const timer = setTimeout(() => setRun(current => current === run ? { ...run, waiting: false } : current), run.error.retryAfter * 1000)
    return () => clearTimeout(timer)
  }, [run])

  function change(name) {
    return event => {
      const value = event.target.value
      setFields(current => ({ ...current, [name]: value }))
      setErrors(current => { const { [name]: _, ...rest } = current; return rest })
      activeRequest.current = null
      setAttempt(null)
      setRun(current => current.kind === 'working' ? { kind: 'idle' } : current)
    }
  }

  async function send(sent) {
    activeRequest.current = sent
    setRun({ kind: 'working', sent })
    try {
      const data = await request('/api/recommendations', { method: 'POST', bodyText: sent.bodyText, idempotencyKey: sent.key, expect: shapes.recommendation })
      if (activeRequest.current !== sent) return
      activeRequest.current = null
      setRun({ kind: 'result', data, sent })
    } catch (error) {
      if (activeRequest.current !== sent) return
      activeRequest.current = null
      if (error.kind === 'aborted' || error.kind === 'unauthorized') return
      setRun({ kind: 'failed', error, sent, waiting: error.kind === 'rate_limited' && error.retryAfter > 0 })
    }
  }

  function submit(event) {
    event.preventDefault()
    if (activeRequest.current) return
    const checked = validate(fields, available)
    if (checked.errors) {
      flushSync(() => setErrors(checked.errors))
      inputs.current[fieldOrder.find(name => checked.errors[name])]?.focus()
      return
    }
    setErrors({})
    const sent = { key: crypto.randomUUID(), bodyText: checked.bodyText }
    setAttempt(sent)
    send(sent)
  }

  function retry() {
    if (run.kind === 'failed' && run.sent === attempt) send(attempt)
  }

  const horizonHint = defaultOffered ? `Your saved default is ${horizonLabel(savedDefault)}.` : `Your saved default, ${horizonLabel(savedDefault)}, is not offered now; choose another.`
  const hint = name => name === 'horizon' ? horizonHint : labels[name][1]

  function control(name) {
    const described = [`${name}-hint`, errors[name] && `${name}-error`].filter(Boolean).join(' ')
    return { id: `field-${name}`, name, value: fields[name], onChange: change(name), ref: element => { inputs.current[name] = element }, 'aria-invalid': errors[name] ? true : undefined, 'aria-describedby': described }
  }

  function field(name, input) {
    return <div className={`workspace-field field-${name}`}>
      <label htmlFor={`field-${name}`}>{labels[name][0]}</label>
      {input}
      <small id={`${name}-hint`}>{hint(name)}</small>
      {errors[name] && <p id={`${name}-error`} className="field-error">{errors[name]}</p>}
    </div>
  }

  const working = run.kind === 'working'
  return <>
    <form className="workspace-form" noValidate onSubmit={submit} aria-label="Request Recommendations">
      {field('gold', <input {...control('gold')} inputMode="numeric" autoComplete="off" />)}
      {field('slots', <input {...control('slots')} inputMode="numeric" autoComplete="off" />)}
      {field('activeOffers', <textarea {...control('activeOffers')} rows={2} autoComplete="off" />)}
      {field('skip', <input {...control('skip')} autoComplete="off" />)}
      {field('holding', <input {...control('holding')} autoComplete="off" />)}
      {field('horizon', <select {...control('horizon')}>
        {!defaultOffered && <option value="" disabled>Choose a Horizon</option>}
        {available.map(minutes => <option key={minutes} value={String(minutes)}>{horizonLabel(minutes)}{minutes === savedDefault ? ' · saved default' : ''}</option>)}
      </select>)}
      <div className="workspace-actions">
        <button type="submit" disabled={working}>{working ? 'Requesting…' : 'Get Recommendations'}</button>
        <span>Preferences version {preferences.version}</span>
      </div>
    </form>
    {working && <Notice>Requesting Recommendations…</Notice>}
    {run.kind === 'result' && <RunResult key={run.data.recommendation_id} data={run.data} headingRef={outcome} />}
    {run.kind === 'failed' && <RunFailure run={run} current={attempt} retry={retry} headingRef={outcome} />}
  </>
}

export default function Workspace({ session }) {
  const [preferences, setPreferences] = useState({ kind: 'loading' })
  const [loads, setLoads] = useState(0)
  useEffect(() => {
    const controller = new AbortController()
    api.get('/api/preferences', shapes.preferences, { signal: controller.signal }).then(data => {
      adoptDisplay(data, session.generation)
      setPreferences({ kind: 'ready', data })
    }, error => {
      if (error.kind !== 'aborted' && error.kind !== 'unauthorized') setPreferences({ kind: 'error', error })
    })
    return () => controller.abort()
  }, [loads, session.generation])

  return <>
    <p className="eyebrow">Verified trading access</p>
    <h1 id="page-title">Trading workspace</h1>
    <p className="detail">Enter what you can spend right now and ask Flip for Recommendations. Flip saves every run it answers.</p>
    {preferences.kind === 'loading' && <Notice>Loading your preferences…</Notice>}
    {preferences.kind === 'error' && <section className="run-outcome run-failure" role="alert">
      <h2>Preferences could not be loaded</h2><p>{preferences.error.message}</p>
      <button className="text-button" type="button" onClick={() => { setPreferences({ kind: 'loading' }); setLoads(count => count + 1) }}>Try again</button>
    </section>}
    {preferences.kind === 'ready' && <RecommendationForm preferences={preferences.data} />}
    {preferences.kind === 'ready' && <QuoteLookup preferences={preferences.data} />}
  </>
}
