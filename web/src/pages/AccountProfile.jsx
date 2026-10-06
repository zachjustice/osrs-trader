import { useRef, useState } from 'react'
import { updateUser } from '../account.js'
import { api, shapes } from '../api.js'
import { capture } from '../session.js'
import Link from '../Link.jsx'
import { fieldFor, useFocusOnError } from '../accountForm.js'
import { AccountField } from './AccountField.jsx'
import Notice from './Notice.jsx'

// AccountProfile changes the display name. The User the server answers with
// replaces the header identity only while this Account is still the current
// one (updateUser).
export default function AccountProfile({ session }) {
  const form = useRef(null)
  const [state, setState] = useState({ kind: 'idle' })
  const [focus, setFocus] = useState({ n: 0, field: 'display_name' })
  useFocusOnError(form, focus)
  async function submit(event) {
    event.preventDefault()
    const started = capture()
    setState({ kind: 'working' })
    try {
      const { user } = await api.put('/api/me/profile', { display_name: new FormData(form.current).get('display_name') }, shapes.login)
      updateUser(started, user)
      setState({ kind: 'saved' })
    } catch (error) {
      if (error.kind === 'aborted') return
      const field = fieldFor(error, ['display_name'])
      setState({ kind: 'error', error, field })
      if (field) setFocus(({ n }) => ({ n: n + 1, field }))
    }
  }
  const fieldError = state.kind === 'error' && state.field ? state.error.detail : undefined
  return <><p className="eyebrow">Browser account</p><h1 id="page-title">Change display name</h1><p className="detail">The name Flip shows beside your email address. It is not unique and not used to sign in.</p>
    <form ref={form} className="auth-form" onSubmit={submit} noValidate>
      <AccountField label="Display name" name="display_name" autoComplete="name" defaultValue={session.user.display_name} error={fieldError} hint="1 to 80 characters." />
      {state.kind === 'error' && !state.field && <Notice tone="error">{state.error.message}</Notice>}
      {state.kind === 'saved' && <Notice tone="accent">Your display name was updated.</Notice>}
      <button type="submit" disabled={state.kind === 'working'}>{state.kind === 'working' ? 'Saving…' : 'Save display name'}</button>
    </form>
    <Link className="text-link" to="/account">Back to Account</Link>
  </>
}
