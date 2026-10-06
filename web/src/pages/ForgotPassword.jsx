import { useState } from 'react'
import { api, shapes } from '../api.js'
import Link from '../Link.jsx'
import { useErrorFocus } from '../useErrorFocus.js'
import Notice, { ErrorNotice } from './Notice.jsx'

// ForgotPassword asks for a reset link. Every syntactically valid address
// gets the server's one generic answer, so the page reveals nothing about
// which addresses hold an Account.
export default function ForgotPassword() {
  const [state, setState] = useState({ kind: 'idle' })
  const errorRef = useErrorFocus(state)
  async function submit(event) {
    event.preventDefault()
    const email = new FormData(event.currentTarget).get('email')
    setState({ kind: 'working' })
    try {
      const { message } = await api.post('/api/auth/password/reset-request', { email }, shapes.message, { scope: 'public' })
      setState({ kind: 'sent', message })
    } catch (error) {
      if (error.kind !== 'aborted') setState({ kind: 'error', error })
    }
  }
  return <><p className="eyebrow">Account recovery</p><h1 id="page-title">Reset your password</h1><p className="detail">Enter the email address of your Account and Flip will send a reset link if it can.</p>
    {state.kind === 'sent' ? <Notice tone="accent">{state.message}</Notice> : <form className="auth-form" onSubmit={submit}>
      <label>Email address<input name="email" type="email" autoComplete="email" required /></label>
      {state.kind === 'error' && <ErrorNotice innerRef={errorRef}>{state.error.message}</ErrorNotice>}
      <button type="submit" disabled={state.kind === 'working'}>{state.kind === 'working' ? 'Please wait…' : 'Send reset link'}</button>
    </form>}
    <p className="switch-link"><Link to="/login">Back to sign in</Link></p>
  </>
}
