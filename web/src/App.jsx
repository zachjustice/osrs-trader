import { useEffect, useState } from 'react'
import './App.css'

const storedRequests = 'flip.authorizationRequests'
const previewURL = handle => `/authorize?request_id=${encodeURIComponent(handle)}`
const loginURL = handle => handle ? `/login?return_to=${encodeURIComponent(previewURL(handle))}` : '/login'

function recentRequests() {
  try {
    const entries = JSON.parse(localStorage.getItem(storedRequests) || '[]')
    if (Array.isArray(entries)) return entries.filter(entry =>
      typeof entry.handle === 'string' && Date.now() - entry.started < 30 * 60 * 1000)
  } catch { /* Discard invalid local state. */ }
  return []
}

function rememberRequest(handle) {
  const entries = recentRequests().filter(entry => entry.handle !== handle)
  entries.push({ handle, started: Date.now() })
  try {
    localStorage.setItem(storedRequests, JSON.stringify(entries.slice(-5)))
  } catch { /* The URL still carries the handle during sign-in. */ }
}

function requestHandle() {
  const query = new URLSearchParams(location.search)
  if (query.size === 1 && query.get('request_id')) return query.get('request_id')
  if (location.pathname === '/login' && query.size === 1 && query.get('return_to')) {
    try {
      const target = new URL(query.get('return_to'), location.origin)
      if (target.origin === location.origin && target.pathname === '/authorize' &&
          target.searchParams.size === 1) return target.searchParams.get('request_id')
    } catch { return null }
  }
  if (location.pathname === '/verify-email') {
    const entries = recentRequests()
    return entries.length === 1 ? entries[0].handle : null
  }
  return null
}

function returnDestination() {
  const target = new URLSearchParams(location.search).get('return_to')
  if (!target?.startsWith('/') || target.startsWith('//') || target.includes('#')) return null
  let path = target.split('?')[0]
  for (let pass = 0; pass < 16; pass++) {
    if (path.includes('\\') || /%2f|%5c/i.test(path)) return null
    let decoded
    try { decoded = decodeURIComponent(path) } catch { return null }
    if (decoded === path) {
      const parts = path.split('/')
      if (path.startsWith('//') || path.includes('//') || parts.some(part => part === '.' || part === '..')) return null
      return target
    }
    path = decoded
  }
  return null
}

async function api(path, options) {
  const response = await fetch(path, { credentials: 'same-origin', cache: 'no-store', ...options })
  const data = await response.json().catch(() => ({}))
  if (!response.ok) {
    const error = new Error(data.detail || 'The request could not be completed.')
    Object.assign(error, { status: response.status, code: data.code, retryAfter: response.headers.get('Retry-After') })
    throw error
  }
  return data
}

async function post(path, body) {
  const { csrf_token } = await api('/api/auth/csrf')
  return api(path, { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf_token }, body: JSON.stringify(body) })
}

function errorText(error) {
  if (error?.status === 429) return `Too many attempts. Try again${error.retryAfter ? ` in ${error.retryAfter} seconds` : ' later'}.`
  if (error?.status === 503) return 'The service is temporarily unavailable. Try again later.'
  return error?.message || 'Something went wrong. Try again.'
}

function Notice({ children, tone = '' }) { return <div className={`notice-box ${tone}`} role="status">{children}</div> }

function Preview({ handle }) {
  const [state, setState] = useState({ kind: 'loading' })
  const [csrfToken, setCSRFToken] = useState('')
  useEffect(() => {
    if (!handle) { setState({ kind: 'unavailable' }); return }
    rememberRequest(handle)
    let live = true
    api(`/api/auth/authorize/preview?request_id=${encodeURIComponent(handle)}`)
      .then(data => { if (live) setState({ kind: 'ready', data }) })
      .catch(error => {
        if (!live) return
        if (error.status === 401) { location.assign(loginURL(handle)); return }
        if (error.status === 403 && error.code === 'email_verification_required') {
          api('/api/me').then(data => { if (live) setState({ kind: 'pending', user: data.user }) })
            .catch(() => { if (live) setState({ kind: 'pending' }) })
          return
        }
        setState({ kind: error.status === 404 || error.status === 422 ? 'unavailable' : 'error', error })
      })
    return () => { live = false }
  }, [handle])
  useEffect(() => {
    if (state.kind !== 'ready') return
    let live = true
    api('/api/auth/csrf').then(data => { if (live) setCSRFToken(data.csrf_token) }).catch(() => { if (live) setCSRFToken('') })
    return () => { live = false }
  }, [state.kind])

  if (state.kind === 'loading') return <><h1 id="page-title">Loading request</h1><Notice>Checking the pending Plugin request…</Notice></>
  if (state.kind === 'pending') return <><h1 id="page-title">Verify your email</h1><p className="detail">Your Account must be verified before you can review this Plugin request.</p>{state.user?.email && <p className="account-line">Signed in as <strong>{state.user.email}</strong></p>}<Notice>Open the verification link sent to your email, then return here. The request expires 30 minutes after it was opened.</Notice><a className="text-link" href="/verify-email">Enter a verification link</a></>
  if (state.kind === 'unavailable') return <><h1 id="page-title">Request unavailable</h1><p className="detail">This Plugin request may have expired or can no longer be used. Start a new connection from RuneLite.</p></>
  if (state.kind === 'error') return <><h1 id="page-title">Unable to load request</h1><p className="detail">{errorText(state.error)}</p><a className="text-link" href={previewURL(handle)}>Try again</a></>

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

function AccountForm({ handle, register }) {
  const [state, setState] = useState({ kind: 'idle' })
  useEffect(() => { if (handle) rememberRequest(handle) }, [handle])
  async function submit(event) {
    event.preventDefault()
    const fields = new FormData(event.currentTarget)
    setState({ kind: 'working' })
    try {
      if (register) {
        await post('/api/auth/register', { display_name: fields.get('display_name'), email: fields.get('email'), password: fields.get('password') })
        setState({ kind: 'sent' })
      } else {
        await post('/api/auth/login', { email: fields.get('email'), password: fields.get('password') })
        location.assign(handle ? previewURL(handle) : returnDestination() || '/')
      }
    } catch (error) { setState({ kind: 'error', error }) }
  }
  return <><p className="eyebrow">{register ? 'New Account' : 'Browser access'}</p><h1 id="page-title">{register ? 'Create your Account' : 'Sign in to continue'}</h1><p className="detail">{handle ? 'Sign in to review the pending RuneLite connection.' : 'Use your Flip Account to continue.'}</p>
    {state.kind === 'sent' ? <><Notice tone="accent">If this address can be used, a verification link has been sent. Open it, then sign in to review the request.</Notice><a className="text-link" href={loginURL(handle)}>Go to sign in</a></> : <form className="auth-form" onSubmit={submit}>
      {register && <label>Display name<input name="display_name" autoComplete="name" required /></label>}
      <label>Email address<input name="email" type="email" autoComplete="email" required /></label>
      <label>Password<input name="password" type="password" autoComplete={register ? 'new-password' : 'current-password'} required minLength={register ? 15 : undefined} /></label>
      {state.kind === 'error' && <Notice tone="error">{errorText(state.error)}</Notice>}
      <button type="submit" disabled={state.kind === 'working'}>{state.kind === 'working' ? 'Please wait…' : register ? 'Create Account' : 'Sign in'}</button>
    </form>}
    <p className="switch-link">{register ? 'Already have an Account?' : 'New to Flip?'} <a href={register ? loginURL(handle) : `/register${handle ? `?request_id=${encodeURIComponent(handle)}` : ''}`}>{register ? 'Sign in' : 'Create an Account'}</a></p>
  </>
}

function VerifyEmail({ handle }) {
  const [state, setState] = useState({ kind: 'idle' })
  const [token] = useState(() => location.hash.slice(1))
  const [requests] = useState(recentRequests)
  useEffect(() => { if (location.hash) history.replaceState(null, '', location.pathname) }, [])
  async function submit(event) {
    event.preventDefault()
    setState({ kind: 'working' })
    try { await post('/api/auth/email/verify', { token: new FormData(event.currentTarget).get('token') }); setState({ kind: 'verified' }) }
    catch (error) { setState({ kind: 'error', error }) }
  }
  return <><p className="eyebrow">Account verification</p><h1 id="page-title">Verify your email</h1><p className="detail">Confirm your address to continue reviewing the RuneLite request.</p>
    {state.kind === 'verified' ? <><Notice tone="accent">Your email is verified. Sign in to continue.</Notice>{requests.length > 1 ? <div className="return-list"><p>Choose the Plugin request you want to review:</p>{requests.map((entry, index) => <a key={entry.handle} className="text-link" href={loginURL(entry.handle)}>Request {index + 1} · opened {new Date(entry.started).toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit' })}</a>)}</div> : <a className="text-link" href={loginURL(handle)}>Continue to sign in</a>}</> : <form className="auth-form" onSubmit={submit}><label>Verification token<input name="token" defaultValue={token} autoComplete="off" required /></label>{state.kind === 'error' && <Notice tone="error">{errorText(state.error)}</Notice>}<button type="submit" disabled={state.kind === 'working'}>{state.kind === 'working' ? 'Verifying…' : 'Verify email'}</button></form>}
  </>
}

const shells = {
  '/': ['Verified trading access', 'Trading workspace', 'Research and manual Grand Exchange offer tools will open here.'],
  '/account': ['Browser account', 'Account settings', 'Profile and account controls will open here.'],
  '/account/sessions': ['Browser account', 'Session security', 'Active browser session controls will open here.'],
}

function App() {
  const path = location.pathname
  const handle = requestHandle()
  const shell = shells[path]
  return <main className="shell"><header className="masthead"><a className="wordmark" href="/" aria-label="Flip trading workspace"><span className="wordmark-mark" aria-hidden="true"><b>F</b></span><span><strong>flip</strong><small>Grand Exchange research</small></span></a><span className="build-label">Operator console</span></header><section className={`shell-body ${path === '/authorize' ? 'shell-body-wide' : ''}`} aria-labelledby="page-title">
    {path === '/authorize' ? <Preview handle={handle} /> : path === '/login' || path === '/register' ? <AccountForm handle={handle} register={path === '/register'} /> : path === '/verify-email' ? <VerifyEmail handle={handle} /> : shell ? <><p className="eyebrow">{shell[0]}</p><h1 id="page-title">{shell[1]}</h1><p className="detail">{shell[2]}</p></> : <h1 id="page-title">Page unavailable</h1>}
  </section><footer><span>Manual offers only</span><span aria-hidden="true">•</span><span>No automated play</span></footer></main>
}

export default App
