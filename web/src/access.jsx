import { useEffect, useRef, useState } from 'react'
import Notice from './pages/Notice.jsx'

// access.jsx is what the session and Linked-device pages render in common
// (issue #192): timestamps, the list states, and the confirmed revoke
// control (accessList.js has their data side). Nothing here reads a token, digest or family -- the API sends
// none, and the pages render only the fields api.js's shapes admit.

const formatter = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

// Time renders a millisecond timestamp, or the words for its absence.
export function Time({ ms, none }) {
  if (ms === null || ms === undefined) return <>{none}</>
  return <time dateTime={new Date(ms).toISOString()}>{formatter.format(ms)}</time>
}

export function ListState({ state, retry, noun, children }) {
  if (state.status === 'loading') return <Notice>Loading {noun}…</Notice>
  if (state.status === 'error') return <><Notice tone="error">{state.error.message}</Notice><button className="text-button" type="button" onClick={retry}>Try again</button></>
  return children(state.body)
}

// RevokeControl is a destructive action behind an explicit confirmation:
// the first button only asks; nothing is sent until Confirm.
export function RevokeControl({ subject, consequence, onConfirm }) {
  const [confirming, setConfirming] = useState(false)
  const [busy, setBusy] = useState(false)
  const opener = useRef(null)
  const cancel = useRef(null)
  const cancelled = useRef(false)
  useEffect(() => {
    if (confirming) cancel.current?.focus()
    else if (cancelled.current) { cancelled.current = false; opener.current?.focus() }
  }, [confirming])

  const close = () => { cancelled.current = true; setConfirming(false) }
  const confirm = async () => {
    setBusy(true)
    try { await onConfirm() } finally { setBusy(false); setConfirming(false) }
  }

  if (!confirming) return <button ref={opener} className="danger-button" type="button" onClick={() => setConfirming(true)}>Revoke<span className="visually-hidden"> {subject}</span></button>
  return <div className="revoke-confirm" role="group" aria-label={`Confirm revoking ${subject}`}>
    <p>{consequence}</p>
    <div className="revoke-actions">
      <button className="danger-button solid" type="button" disabled={busy} onClick={confirm}>{busy ? 'Revoking…' : 'Confirm revoke'}</button>
      <button ref={cancel} className="text-button" type="button" disabled={busy} onClick={close}>Cancel</button>
    </div>
  </div>
}
