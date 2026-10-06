import { useRef, useState } from 'react'
import { sessionRevoked } from '../account.js'
import { api, shapes } from '../api.js'
import Link from '../Link.jsx'
import { fieldFor, useFocusOnError } from '../accountForm.js'
import { AccountField } from './AccountField.jsx'
import Notice from './Notice.jsx'

// AccountPassword changes the password. A success has revoked every session,
// this one included, so the page does not stay: sessionRevoked clears the
// Account and shows sign-in. Nothing typed here is kept in React state, and
// neither value is trimmed or normalized.
export default function AccountPassword() {
  const form = useRef(null)
  const [state, setState] = useState({ kind: 'idle' })
  const [focus, setFocus] = useState({ n: 0, field: 'current_password' })
  useFocusOnError(form, focus)
  async function submit(event) {
    event.preventDefault()
    const values = new FormData(form.current)
    setState({ kind: 'working' })
    try {
      await api.put('/api/me/password', { current_password: values.get('current_password'), new_password: values.get('new_password') }, shapes.noContent)
      form.current.reset()
      sessionRevoked()
    } catch (error) {
      if (error.kind === 'aborted') return
      const field = fieldFor(error, ['current_password', 'new_password'], 'current_password')
      if (field === 'current_password') form.current.elements.namedItem('current_password').value = ''
      setState({ kind: 'error', error, field })
      if (field) setFocus(({ n }) => ({ n: n + 1, field }))
    }
  }
  const failed = state.kind === 'error'
  const errorFor = name => failed && state.field === name ? (name === 'current_password' && state.error.code === 'invalid_credentials' ? 'The current password is incorrect.' : state.error.detail) : undefined
  return <><p className="eyebrow">Browser account</p><h1 id="page-title">Change password</h1><p className="detail">Changing your password signs you out everywhere, this browser included. Sign in again with the new one.</p>
    <form ref={form} className="auth-form" onSubmit={submit} noValidate>
      <AccountField label="Current password" name="current_password" type="password" autoComplete="current-password" error={errorFor('current_password')} />
      <AccountField label="New password" name="new_password" type="password" autoComplete="new-password" error={errorFor('new_password')} hint="15 to 128 characters. Spaces and pasted text are kept exactly as typed." />
      {failed && !state.field && <Notice tone="error">{state.error.message}</Notice>}
      <button type="submit" disabled={state.kind === 'working'}>{state.kind === 'working' ? 'Changing…' : 'Change password'}</button>
    </form>
    <Link className="text-link" to="/account">Back to Account</Link>
  </>
}
