import { useDisplay } from '../display.js'
import { gp } from '../format.js'
import Notice from './Notice.jsx'

// HistoryPanel.jsx holds what every view on the history page shares: how
// numbers, times and nulls read, and the panel frame around one view's slot
// in the shared refresh round (refresh.js). A panel that has received
// nothing shows its loading notice, or its failure with a retry; one that
// has received data shows when the browser received it and, when the latest
// round's read of it failed, says it is stale -- that panel only.
//
// Times are shown in the Account's selected timezone (display.js), keeping
// their milliseconds, as Time.jsx does for the rest of the app.

const timeOptions = {
  year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit', fractionalSecondDigits: 3,
}

export function Time({ ms }) {
  const { timezone } = useDisplay()
  const date = new Date(ms)
  let text
  try {
    text = date.toLocaleString(undefined, { ...timeOptions, timeZone: timezone })
  } catch {
    text = date.toLocaleString(undefined, timeOptions)
  }
  return <time dateTime={date.toISOString()}>{text}</time>
}

export function Missing({ children = 'Not recorded' }) {
  return <span className="ledger-null">{children}</span>
}

// Profit is a signed gp amount, coloured by its sign.
export function Profit({ value }) {
  return <span className={value < 0 ? 'loss' : value > 0 ? 'gain' : ''}>{value > 0 ? '+' : ''}{gp(value)}</span>
}

function loadFailure(error, title, noun) {
  if (error.kind === 'network') return ['Connection lost', `Flip could not be reached, so your ${noun} could not be loaded.`]
  return [`${title} could not be loaded`, error.message]
}

// Panel frames the view named name in round. children is called with the
// panel's data once there is some.
export function Panel({ round, name, title, noun, children }) {
  const panel = round.panels[name]
  const titleId = `${name}-title`
  if (panel.data === null) {
    if (!panel.error) return <Notice>Loading your {noun}…</Notice>
    const [heading, text] = loadFailure(panel.error, title, noun)
    return <section className="run-outcome run-failure" role="alert" aria-labelledby={titleId} data-panel={name}>
      <h2 id={titleId}>{heading}</h2>
      <p>{text}</p>
      <button className="text-button" type="button" onClick={round.refresh} disabled={round.running}>{round.running ? 'Retrying…' : 'Retry'}</button>
    </section>
  }
  const stale = panel.error !== null
  return <section className={`ledger-panel ${stale ? 'is-stale' : ''}`} aria-labelledby={titleId} data-panel={name}>
    <header className="ledger-panel-head">
      <h2 id={titleId}>{title}</h2>
      {stale && <span className="stale-badge">Stale</span>}
      <p className="received">Last received <Time ms={panel.receivedAt} /></p>
    </header>
    {stale && <p className="stale-note" role="alert">
      The latest refresh of this view failed ({panel.error.message}). It still shows the {noun} received at <Time ms={panel.receivedAt} />, which may be out of date.
    </p>}
    {children(panel.data)}
  </section>
}
