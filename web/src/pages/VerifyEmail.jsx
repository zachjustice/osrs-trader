import { useEffect, useState } from 'react'
import { api, shapes } from '../api.js'
import { recentRequests, requestHandle, requestLoginPath } from '../authorizationRequests.js'
import Link from '../Link.jsx'
import { useErrorFocus } from '../useErrorFocus.js'
import Notice, { ErrorNotice } from './Notice.jsx'
import ResendVerification from './ResendVerification.jsx'

// VerifyEmail redeems the token an emailed link carries in its fragment. The
// fragment is dropped from the address bar as soon as it has been read.
export default function VerifyEmail({ here }) {
  const handle = requestHandle(here)
  const [state, setState] = useState({ kind: 'idle' })
  const [token] = useState(() => location.hash.slice(1))
  const [requests] = useState(recentRequests)
  const errorRef = useErrorFocus(state)
  useEffect(() => { if (location.hash) history.replaceState(null, '', location.pathname) }, [])
  async function submit(event) {
    event.preventDefault()
    setState({ kind: 'working' })
    try {
      await api.post('/api/auth/email/verify', { token: new FormData(event.currentTarget).get('token') }, shapes.message, { scope: 'public' })
      setState({ kind: 'verified' })
    } catch (error) {
      if (error.kind !== 'aborted') setState({ kind: 'error', error })
    }
  }
  return <><p className="eyebrow">Account verification</p><h1 id="page-title">Verify your email</h1><p className="detail">Confirm your address to continue reviewing the RuneLite request.</p>
    {state.kind === 'verified' ? <><Notice tone="accent">Your email is verified. Sign in to continue.</Notice>{requests.length > 1 ? <div className="return-list"><p>Choose the Plugin request you want to review:</p>{requests.map((entry, index) => <Link key={entry.handle} className="text-link" to={requestLoginPath(entry.handle)}>Request {index + 1} · opened {new Date(entry.started).toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit' })}</Link>)}</div> : <Link className="text-link" to={requestLoginPath(handle)}>Continue to sign in</Link>}</> : <form className="auth-form" onSubmit={submit}><label>Verification token<input name="token" defaultValue={token} autoComplete="off" required /></label>{state.kind === 'error' && <ErrorNotice innerRef={errorRef}>{state.error.message}</ErrorNotice>}<button type="submit" disabled={state.kind === 'working'}>{state.kind === 'working' ? 'Verifying…' : 'Verify email'}</button></form>}
    {state.kind !== 'verified' && <ResendVerification />}
  </>
}
