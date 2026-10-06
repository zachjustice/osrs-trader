import { useRef, useState } from 'react'
import { api, shapes } from '../api.js'
import Link from '../Link.jsx'
import { fieldFor, useFocusOnError } from '../accountForm.js'
import { AccountField } from './AccountField.jsx'
import Notice from './Notice.jsx'

// AccountEmail proposes a new address. The server answers every accepted
// request the same way, registered address or not, and this page adds
// nothing to it: the current address stays shown as the authoritative one,
// with a note that a confirmation is pending.
export default function AccountEmail({ session }) {
  const form = useRef(null)
  const [state, setState] = useState({ kind: 'idle' })
  const [focus, setFocus] = useState({ n: 0, field: 'new_email' })
  useFocusOnError(form, focus)
  async function submit(event) {
    event.preventDefault()
    const values = new FormData(form.current)
    setState({ kind: 'working' })
    try {
      const { message } = await api.post('/api/me/email', { new_email: values.get('new_email'), current_password: values.get('current_password') }, shapes.message)
      form.current.reset()
      setState({ kind: 'sent', message })
    } catch (error) {
      if (error.kind === 'aborted') return
      const field = fieldFor(error, ['new_email', 'current_password'], 'current_password')
      if (field === 'current_password') form.current.elements.namedItem('current_password').value = ''
      setState({ kind: 'error', error, field })
      if (field) setFocus(({ n }) => ({ n: n + 1, field }))
    }
  }
  const failed = state.kind === 'error'
  const errorFor = name => failed && state.field === name ? (state.error.code === 'invalid_credentials' ? 'The password is incorrect.' : state.error.detail) : undefined
  return <><p className="eyebrow">Browser account</p><h1 id="page-title">Change email address</h1><p className="detail">Your current address, <strong>{session.user.email}</strong>, stays your sign-in address until you open the confirmation link sent to the new one.</p>
    <form ref={form} className="auth-form" onSubmit={submit} noValidate>
      <AccountField label="New email address" name="new_email" type="email" autoComplete="email" error={errorFor('new_email')} />
      <AccountField label="Current password" name="current_password" type="password" autoComplete="current-password" error={errorFor('current_password')} />
      {failed && !state.field && <Notice tone="error">{state.error.kind === 'unavailable' && state.error.detail ? state.error.detail : state.error.message}</Notice>}
      {state.kind === 'sent' && <Notice tone="accent">{state.message}</Notice>}
      <button type="submit" disabled={state.kind === 'working'}>{state.kind === 'working' ? 'Sending…' : 'Send confirmation link'}</button>
    </form>
    {state.kind === 'sent' && <p className="account-line">Email change: confirmation pending. Signed in as <strong>{session.user.email}</strong> until then.</p>}
    <Link className="text-link" to="/account">Back to Account</Link>
  </>
}
