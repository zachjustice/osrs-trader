import { useEffect, useState } from 'react'
import { login } from '../account.js'
import { api, shapes } from '../api.js'
import { previewPath, rememberRequest, requestHandle, requestLoginPath } from '../authorizationRequests.js'
import Link from '../Link.jsx'
import { safeReturnPath } from '../returnTo.js'
import { go } from '../router.js'
import { useErrorFocus } from '../useErrorFocus.js'
import Notice, { ErrorNotice } from './Notice.jsx'

// AccountForm is the sign-in and registration page. Sign-in returns to the
// pending Plugin request, or to a validated relative return_to, or to the
// workspace.
export default function AccountForm({ here, register }) {
  const handle = requestHandle(here)
  const [state, setState] = useState({ kind: 'idle' })
  const errorRef = useErrorFocus(state)
  useEffect(() => { if (handle) rememberRequest(handle) }, [handle])
  async function submit(event) {
    event.preventDefault()
    const fields = new FormData(event.currentTarget)
    setState({ kind: 'working' })
    try {
      if (register) {
        await api.post('/api/auth/register', { display_name: fields.get('display_name'), email: fields.get('email'), password: fields.get('password') }, shapes.message, { scope: 'public' })
        setState({ kind: 'sent' })
      } else {
        await login({ email: fields.get('email'), password: fields.get('password') })
        go(handle ? previewPath(handle) : safeReturnPath(new URLSearchParams(here.search).get('return_to')) || '/')
      }
    } catch (error) {
      if (error.kind !== 'aborted') setState({ kind: 'error', error })
    }
  }
  return <><p className="eyebrow">{register ? 'New Account' : 'Browser access'}</p><h1 id="page-title">{register ? 'Create your Account' : 'Sign in to continue'}</h1><p className="detail">{handle ? 'Sign in to review the pending RuneLite connection.' : 'Use your Flip Account to continue.'}</p>
    {state.kind === 'sent' ? <><Notice tone="accent">If this address can be used, a verification link has been sent. Open it, then sign in to review the request.</Notice><Link className="text-link" to={requestLoginPath(handle)}>Go to sign in</Link></> : <form className="auth-form" onSubmit={submit}>
      {register && <label>Display name<input name="display_name" autoComplete="name" required /></label>}
      <label>Email address<input name="email" type="email" autoComplete="email" required /></label>
      <label>Password<input name="password" type="password" autoComplete={register ? 'new-password' : 'current-password'} required minLength={register ? 15 : undefined} /></label>
      {state.kind === 'error' && <ErrorNotice innerRef={errorRef}>{state.error.message}</ErrorNotice>}
      <button type="submit" disabled={state.kind === 'working'}>{state.kind === 'working' ? 'Please wait…' : register ? 'Create Account' : 'Sign in'}</button>
    </form>}
    {!register && state.kind !== 'sent' && <p className="switch-link"><Link to="/forgot-password">Forgot password?</Link></p>}
    <p className="switch-link">{register ? 'Already have an Account?' : 'New to Flip?'} <Link to={register ? requestLoginPath(handle) : `/register${handle ? `?request_id=${encodeURIComponent(handle)}` : ''}`}>{register ? 'Sign in' : 'Create an Account'}</Link></p>
  </>
}
