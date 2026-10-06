import { useEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { api, shapes } from '../api.js'
import { adoptDisplay } from '../display.js'
import { fieldForDetail, fieldsFrom, preferencesFieldOrder, themes, timezoneSuggestions, validate } from '../preferencesForm.js'
import Time from '../Time.jsx'
import Notice from './Notice.jsx'

// Settings is the verified Personal preferences page (issue #190): it loads
// GET /api/preferences, lets the operator edit every field but the
// notification settings, and saves the complete document with PUT
// /api/preferences against the version it loaded. The response becomes the
// new truth -- form, version and the app-wide theme and timezone
// (display.js). Saving runs no market scoring and sends no Recommendation,
// Quote or market request.
//
// Browser fill alerts are out of scope: the loaded notifications are sent
// back unchanged and have no controls.
//
// A 409 means the preferences changed elsewhere. The attempted values are
// kept, separately, exactly as they were sent; the current server values are
// fetched and become the base the next save is made against; and a
// reconciliation view shows both. Nothing is overwritten automatically and
// the attempt is never discarded: the form still holds it, to review and
// resubmit, unless the operator chooses the saved values instead.

const horizonLabel = minutes => minutes % 60 === 0 ? `${minutes / 60} h (${minutes} minutes)` : `${minutes} minutes`
const themeLabels = { system: 'System (follow this device)', light: 'Light', dark: 'Dark' }
const counts = new Intl.NumberFormat()

const labels = {
  horizon: ['Default Horizon', 'Preselected when you request Recommendations or a Quote.'],
  members: ['Include members items', 'When off, Flip suggests only free-to-play items.'],
  blacklist: ['Blacklisted item ids', 'Item ids Flip never suggests, separated by commas or spaces.'],
  minProfit: ['Minimum profit per Slot', 'Coins a Suggestion must expect to earn in each Slot it uses.'],
  minMargin: ['Minimum net margin', 'A fraction from 0 to 1 after tax, such as 0.05 for 5%.'],
  theme: ['Theme', 'System follows your device’s light or dark setting.'],
  timezone: ['Timezone', 'Every personal time is shown in this IANA timezone, such as Europe/London or UTC.'],
}

// rows are the values the reconciliation view compares, as text.
const rows = [
  ['Default Horizon', document => horizonLabel(document.default_horizon_minutes)],
  ['Members items', document => document.members ? 'Included' : 'Excluded'],
  ['Blacklisted item ids', document => document.blacklist_ids.length ? document.blacklist_ids.join(', ') : 'None'],
  ['Minimum profit per Slot', document => `${counts.format(document.min_profit_per_slot)} gp`],
  ['Minimum net margin', document => String(document.min_net_margin)],
  ['Theme', document => themeLabels[document.display.theme] ?? document.display.theme],
  ['Timezone', document => document.display.timezone],
]

function saveFailure(error) {
  switch (error.kind) {
    case 'invalid': return ['Flip rejected these settings', 'Nothing was saved. Correct the settings and save again.', error.detail]
    case 'rate_limited': return ['Too many saves', `Preferences were saved too often for this Account, and nothing was saved. ${error.retryAfter ? `Try again in ${error.retryAfter} ${error.retryAfter === 1 ? 'second' : 'seconds'}.` : 'Try again shortly.'}`]
    case 'csrf': return ['Your browser session could not be confirmed', 'Nothing was saved. Reload the page and try again.']
    case 'verification_required': return ['Verify your email', 'Your Account must be verified before Flip can save preferences.']
    case 'network': return ['Connection lost', 'Flip did not answer, so these settings may or may not have been saved. Save again: if they were, Flip will show that your settings changed.']
    case 'parse':
    case 'shape': return ['Unreadable response', 'Flip sent a response this page could not read. Save again: if the settings were saved, Flip will show that your settings changed.']
    default: return ['Preferences could not be saved', error.message]
  }
}

function Reconciliation({ conflict, base, onRetry, onUseSaved, locked, headingRef }) {
  return <section className="reconcile" role="alert" aria-labelledby="reconcile-title">
    <h2 id="reconcile-title" ref={headingRef} tabIndex={-1}>Your settings changed elsewhere</h2>
    <p>Another browser or tab saved your preferences after this page loaded them, so your changes were not saved and nothing was overwritten. Your values are still in the form below. Review them against what is saved now, then save again or use the saved values.</p>
    {conflict.current === null && !conflict.error && <Notice>Loading the settings saved now…</Notice>}
    {conflict.error && <div className="reconcile-error">
      <p>The settings saved now could not be loaded: {conflict.error.message}</p>
      <button className="text-button" type="button" onClick={onRetry}>Try again</button>
    </div>}
    {conflict.current && <>
      <table className="reconcile-table">
        <caption>Your unsaved values beside preferences version {base.version}</caption>
        <thead><tr><th scope="col">Setting</th><th scope="col">Your unsaved values</th><th scope="col">Saved now (version {base.version})</th></tr></thead>
        <tbody>{rows.map(([name, format]) => {
          const mine = format(conflict.attempt)
          const saved = format(conflict.current)
          return <tr key={name} className={mine === saved ? '' : 'reconcile-differs'}>
            <th scope="row">{name}</th><td>{mine}</td><td>{saved}{mine === saved ? '' : <span className="visually-hidden"> (differs)</span>}</td>
          </tr>
        })}</tbody>
      </table>
      <p>Saving now replaces version {base.version} with the values in the form.</p>
      <button className="text-button" type="button" onClick={onUseSaved} disabled={locked}>Use the saved values instead</button>
    </>}
  </section>
}

function PreferencesForm({ initial, generation }) {
  const [base, setBase] = useState(initial)
  const [fields, setFields] = useState(() => fieldsFrom(initial))
  const [errors, setErrors] = useState({})
  // save: idle | saving | saved | failed { error }
  const [save, setSave] = useState({ kind: 'idle' })
  // conflict: null | { attempt, current, error } -- attempt is the document
  // the refused save sent; current the server's values, once fetched.
  const [conflict, setConflict] = useState(null)
  const inputs = useRef({})
  const outcome = useRef(null)
  const reconcile = useRef(null)
  const busy = useRef(false)
  const mounted = useRef(true)
  useEffect(() => { mounted.current = true; return () => { mounted.current = false } }, [])
  useEffect(() => { if (save.kind === 'saved' || save.kind === 'failed') outcome.current?.focus() }, [save])
  const attempted = conflict?.attempt
  useEffect(() => { if (attempted) reconcile.current?.focus() }, [attempted])

  function adopt(preferences) {
    setBase(preferences)
    adoptDisplay(preferences, generation)
  }

  function change(name) {
    return event => {
      const value = event.target.type === 'checkbox' ? event.target.checked : event.target.value
      setFields(current => ({ ...current, [name]: value }))
      setErrors(current => { const { [name]: _, ...rest } = current; return rest })
      setSave(current => current.kind === 'saved' ? { kind: 'idle' } : current)
    }
  }

  async function fetchCurrent(attempt) {
    setConflict({ attempt, current: null, error: null })
    try {
      const current = await api.get('/api/preferences', shapes.preferences)
      if (!mounted.current) return
      adopt(current)
      setConflict({ attempt, current, error: null })
    } catch (error) {
      if (!mounted.current || error.kind === 'aborted' || error.kind === 'unauthorized') return
      setConflict({ attempt, current: null, error })
    }
  }

  async function submit(event) {
    event.preventDefault()
    if (busy.current || (conflict && !conflict.current)) return
    const checked = validate(fields, base)
    if (checked.errors) {
      flushSync(() => setErrors(checked.errors))
      inputs.current[preferencesFieldOrder.find(name => checked.errors[name])]?.focus()
      return
    }
    setErrors({})
    busy.current = true
    setSave({ kind: 'saving' })
    try {
      const saved = await api.put('/api/preferences', checked.document, shapes.preferences)
      busy.current = false
      if (!mounted.current) return
      adopt(saved)
      setFields(fieldsFrom(saved))
      setConflict(null)
      setSave({ kind: 'saved' })
    } catch (error) {
      busy.current = false
      if (!mounted.current || error.kind === 'aborted' || error.kind === 'unauthorized') return
      if (error.kind === 'conflict') {
        setSave({ kind: 'idle' })
        fetchCurrent(checked.document)
        return
      }
      const field = error.kind === 'invalid' ? fieldForDetail(error.detail) : null
      if (field) setErrors({ [field]: `Flip rejected this value: ${error.detail}` })
      setSave({ kind: 'failed', error })
    }
  }

  function takeSaved() {
    setFields(fieldsFrom(conflict.current))
    setErrors({})
    setConflict(null)
  }

  // Controls stay disabled from submit until the PUT and any conflict refetch
  // settle, so no edit made after submission is replaced by the response or
  // drifts from the attempt the reconciliation view shows.
  const locked = save.kind === 'saving' || (conflict !== null && conflict.current === null && !conflict.error)

  function control(name) {
    const described = [`settings-${name}-hint`, errors[name] && `settings-${name}-error`].filter(Boolean).join(' ')
    return { id: `settings-${name}`, name, disabled: locked, onChange: change(name), ref: element => { inputs.current[name] = element }, 'aria-invalid': errors[name] ? true : undefined, 'aria-describedby': described }
  }

  function field(name, input, hint = labels[name][1], wide = false) {
    return <div className={`workspace-field settings-field-${name}${wide ? ' settings-wide' : ''}`}>
      <label htmlFor={`settings-${name}`}>{labels[name][0]}</label>
      {input}
      <small id={`settings-${name}-hint`}>{hint}</small>
      {errors[name] && <p id={`settings-${name}-error`} className="field-error">{errors[name]}</p>}
    </div>
  }

  const available = base.available_horizons
  const defaultOffered = available.includes(base.default_horizon_minutes)
  const saving = save.kind === 'saving'
  const waiting = conflict !== null && conflict.current === null
  const failure = save.kind === 'failed' ? saveFailure(save.error) : null
  return <>
    {conflict && <Reconciliation conflict={conflict} base={base} onRetry={() => fetchCurrent(conflict.attempt)} onUseSaved={takeSaved} locked={locked} headingRef={reconcile} />}
    <form className="workspace-form settings-form" noValidate onSubmit={submit} aria-label="Personal preferences">
      <h2 className="settings-group">Trading</h2>
      {field('horizon', <select {...control('horizon')} value={fields.horizon}>
        {!available.includes(Number(fields.horizon)) && <option value="" disabled>Choose a Horizon</option>}
        {available.map(minutes => <option key={minutes} value={String(minutes)}>{horizonLabel(minutes)}</option>)}
      </select>, defaultOffered ? labels.horizon[1] : `Your saved default, ${horizonLabel(base.default_horizon_minutes)}, is no longer offered; choose another.`)}
      <div className="workspace-field settings-field-members">
        <label className="settings-check" htmlFor="settings-members">
          <input type="checkbox" {...control('members')} checked={fields.members} />
          <span>{labels.members[0]}</span>
        </label>
        <small id="settings-members-hint">{labels.members[1]}</small>
      </div>
      {field('minProfit', <input {...control('minProfit')} value={fields.minProfit} inputMode="numeric" autoComplete="off" />)}
      {field('minMargin', <input {...control('minMargin')} value={fields.minMargin} inputMode="decimal" autoComplete="off" />)}
      {field('blacklist', <textarea {...control('blacklist')} value={fields.blacklist} rows={3} autoComplete="off" />, undefined, true)}
      <h2 className="settings-group">Display</h2>
      {field('theme', <select {...control('theme')} value={fields.theme}>
        {themes.map(theme => <option key={theme} value={theme}>{themeLabels[theme]}</option>)}
      </select>)}
      {field('timezone', <><input {...control('timezone')} value={fields.timezone} list="settings-timezones" autoComplete="off" spellCheck={false} />
        <datalist id="settings-timezones">{timezoneSuggestions.map(zone => <option key={zone} value={zone} />)}</datalist></>)}
      <div className="workspace-actions">
        <button type="submit" disabled={saving || waiting}>{saving ? 'Saving…' : conflict ? `Save my values over version ${base.version}` : 'Save preferences'}</button>
        <span>Preferences version {base.version} · last saved <Time ms={base.updated_at_ms} timeStyle="short" /></span>
      </div>
    </form>
    {save.kind === 'saved' && <p className="settings-saved" role="status" tabIndex={-1} ref={outcome}>Saved. Your preferences are now version {base.version}.</p>}
    {failure && <section className="run-outcome run-failure" role="alert" aria-labelledby="settings-failure-title">
      <h2 id="settings-failure-title" ref={outcome} tabIndex={-1}>{failure[0]}</h2>
      <p>{failure[1]}</p>
      {failure[2] && <p className="server-detail">Flip said: {failure[2]}</p>}
    </section>}
  </>
}

export default function Settings({ session }) {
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
    <h1 id="page-title">Personal preferences</h1>
    <p className="detail">Choose how Flip filters Suggestions for you and how this site looks. Saving changes your settings only; it does not run Recommendations.</p>
    {preferences.kind === 'loading' && <Notice>Loading your preferences…</Notice>}
    {preferences.kind === 'error' && <section className="run-outcome run-failure" role="alert">
      <h2>Preferences could not be loaded</h2><p>{preferences.error.message}</p>
      <button className="text-button" type="button" onClick={() => { setPreferences({ kind: 'loading' }); setLoads(count => count + 1) }}>Try again</button>
    </section>}
    {preferences.kind === 'ready' && <PreferencesForm initial={preferences.data} generation={session.generation} />}
  </>
}
