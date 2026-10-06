import { useState } from 'react'
import { api, shapes } from '../api.js'
import { useErrorFocus } from '../useErrorFocus.js'
import Notice, { ErrorNotice } from './Notice.jsx'

// ResendVerification asks for a fresh verification link. The server answers
// every address alike, so the acknowledgement says nothing about whether one
// was sent. A signed-in pending Account passes its own address; otherwise the
// form asks for one.
export default function ResendVerification({ email }) {
  const [state, setState] = useState({ kind: 'idle' })
  const errorRef = useErrorFocus(state)
  async function submit(event) {
    event.preventDefault()
    const address = email ?? new FormData(event.currentTarget).get('email')
    setState({ kind: 'working' })
    try {
      const { message } = await api.post('/api/auth/email/verification', { email: address }, shapes.message, { scope: 'public' })
      setState({ kind: 'sent', message })
    } catch (error) {
      if (error.kind !== 'aborted') setState({ kind: 'error', error })
    }
  }
  if (state.kind === 'sent') return <Notice tone="accent">{state.message}</Notice>
  return <form className="auth-form resend-form" onSubmit={submit} aria-label="Resend verification email">
    <p className="detail">Lost the link? Send a new one.</p>
    {email === undefined && <label>Email address<input name="email" type="email" autoComplete="email" required /></label>}
    {state.kind === 'error' && <ErrorNotice innerRef={errorRef}>{state.error.message}</ErrorNotice>}
    <button type="submit" disabled={state.kind === 'working'}>{state.kind === 'working' ? 'Please wait…' : 'Resend verification email'}</button>
  </form>
}
