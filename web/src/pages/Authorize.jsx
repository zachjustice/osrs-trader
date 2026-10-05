import { useEffect, useState } from 'react'
import { api, formCsrfToken, shapes } from '../api.js'
import { previewPath, rememberRequest, requestHandle } from '../authorizationRequests.js'
import Link from '../Link.jsx'
import Notice from './Notice.jsx'

// Authorize is the read-only preview of a pending RuneLite Plugin connection
// (issue #90) with its approve and deny forms (issue #91). The forms are
// native posts, since the server answers them with a redirect to the
// Plugin's loopback listener; the client only fetches their CSRF token.
export default function Authorize({ here, session }) {
  const handle = requestHandle(here)
  const pending = session.status === 'pending'
  const [state, setState] = useState(() => handle && !pending ? { kind: 'loading' } : { kind: pending ? 'pending' : 'unavailable' })
  const [csrfToken, setCSRFToken] = useState('')
  useEffect(() => { if (handle) rememberRequest(handle) }, [handle])
  useEffect(() => {
    if (!handle || pending) return
    const controller = new AbortController()
    api.get(`/api/auth/authorize/preview?request_id=${encodeURIComponent(handle)}`, shapes.preview, { signal: controller.signal })
      .then(data => setState({ kind: 'ready', data }), error => {
        if (error.kind === 'aborted' || error.kind === 'unauthorized') return
        if (error.kind === 'verification_required') setState({ kind: 'pending' })
        else setState({ kind: error.kind === 'not_found' || error.kind === 'invalid' ? 'unavailable' : 'error', error })
      })
    return () => controller.abort()
  }, [handle, pending])
  useEffect(() => {
    if (state.kind !== 'ready') return
    let live = true
    formCsrfToken().then(token => { if (live) setCSRFToken(token) }, () => { if (live) setCSRFToken('') })
    return () => { live = false }
  }, [state.kind])

  if (state.kind === 'loading') return <><h1 id="page-title">Loading request</h1><Notice>Checking the pending Plugin request…</Notice></>
  if (state.kind === 'pending') return <><h1 id="page-title">Verify your email</h1><p className="detail">Your Account must be verified before you can review this Plugin request.</p>{session.user?.email && <p className="account-line">Signed in as <strong>{session.user.email}</strong></p>}<Notice>Open the verification link sent to your email, then return here. The request expires 30 minutes after it was opened.</Notice><Link className="text-link" to="/verify-email">Enter a verification link</Link></>
  if (state.kind === 'unavailable') return <><h1 id="page-title">Request unavailable</h1><p className="detail">This Plugin request may have expired or can no longer be used. Start a new connection from RuneLite.</p></>
  if (state.kind === 'error') return <><h1 id="page-title">Unable to load request</h1><p className="detail">{state.error.message}</p><Link className="text-link" to={previewPath(handle)}>Try again</Link></>

  const { account, device_name, scopes, expires_at_ms, device_hint } = state.data
  const expiry = new Date(expires_at_ms)
  return <>
    <p className="eyebrow">RuneLite / Connection request</p><h1 id="page-title">Review this connection</h1>
    <p className="detail">A RuneLite installation is asking to connect to your Flip Account. Review the details before taking any action.</p>
    <div className="preview-grid">
      <section className="preview-panel" aria-label="Account and installation"><p className="panel-kicker">01 / Identity</p><div className="field"><span>Account to connect</span><strong>{account.display_name}</strong><small>{account.email}</small></div><div className="field"><span>Installation label <em>Untrusted</em></span><strong>{device_name}</strong><small>This label was supplied by the Plugin. Check that you recognize it.</small></div></section>
      <section className="preview-panel" aria-label="Requested access"><p className="panel-kicker">02 / Access</p><div className="field"><span>Canonical scopes</span><ul className="scope-list">{scopes.map(scope => <li key={scope}>{scope}</li>)}</ul></div><div className="field"><span>Request expires</span><strong><time dateTime={expiry.toISOString()}>{expiry.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })}</time></strong></div></section>
    </div>
    <Notice tone="accent">{device_hint === 'reauthorization' ? 'This request would reconnect a device already linked to this Account.' : device_hint === 'revoked' ? 'This device was previously linked to this Account and is now revoked.' : 'This request is not a same-Account device reauthorization.'}</Notice>
    <p className="completion-note">Choose whether to connect this installation. No access has been granted yet.</p>
    <div className="decision-actions">
      {['approve', 'deny'].map(decision => <form key={decision} method="post" action={`/api/auth/authorize/${decision}`}>
        <input type="hidden" name="request_id" value={handle} />
        <input type="hidden" name="gorilla.csrf.Token" value={csrfToken} />
        <button type="submit" disabled={!csrfToken}>{decision === 'approve' ? 'Approve connection' : 'Deny connection'}</button>
      </form>)}
    </div>
  </>
}
