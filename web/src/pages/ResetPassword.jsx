import { useState } from 'react'
import { api, shapes } from '../api.js'
import { takeFragmentToken } from '../fragmentToken.js'
import Link from '../Link.jsx'
import { go } from '../router.js'
import { useErrorFocus } from '../useErrorFocus.js'
import { ErrorNotice } from './Notice.jsx'

// ResetPassword redeems the token an emailed link carries in its fragment.
// The fragment is removed while the page first renders, before any request.
// The new password is sent exactly as typed: it is not trimmed or normalized.
export default function ResetPassword({ here }) {
  const [token] = useState(() => takeFragmentToken(here.key))
  const [state, setState] = useState({ kind: token ? 'idle' : 'unusable' })
  const errorRef = useErrorFocus(state, ['error', 'unusable'])
  async function submit(event) {
    event.preventDefault()
    const newPassword = new FormData(event.currentTarget).get('new_password')
    setState({ kind: 'working' })
    try {
      await api.post('/api/auth/password/reset', { token, new_password: newPassword }, shapes.noContent, { scope: 'public' })
      go('/login')
    } catch (error) {
      if (error.kind === 'aborted') return
      setState(error.code === 'invalid_action' ? { kind: 'unusable' } : { kind: 'error', error })
    }
  }
  return <><p className="eyebrow">Account recovery</p><h1 id="page-title">Choose a new password</h1>
    {state.kind === 'unusable' ? <><ErrorNotice innerRef={errorRef}>This reset link is no longer usable.</ErrorNotice><Link className="text-link" to="/forgot-password">Request a new reset link</Link></> : <form className="auth-form" onSubmit={submit}>
      <label>New password<input name="new_password" type="password" autoComplete="new-password" required minLength={15} aria-describedby="password-rule" /></label>
      <p id="password-rule" className="field-hint">Use 15 to 128 characters. Spaces count and are kept exactly as typed.</p>
      {state.kind === 'error' && <ErrorNotice innerRef={errorRef}>{state.error.message}</ErrorNotice>}
      <button type="submit" disabled={state.kind === 'working'}>{state.kind === 'working' ? 'Please wait…' : 'Reset password'}</button>
    </form>}
  </>
}
