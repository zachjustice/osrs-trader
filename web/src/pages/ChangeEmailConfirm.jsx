import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { identityEnded } from '../account.js'
import { api, shapes } from '../api.js'
import Link from '../Link.jsx'
import Notice from './Notice.jsx'

const unusable = 'This link can no longer be used. Request a new confirmation link from your Account page.'

// ChangeEmailConfirm redeems the token an email-change link carries in its
// fragment. The fragment is read once, and the history entry is replaced
// without it in a layout effect -- before any effect that sends a request, and
// before the first paint -- so the token is in no address bar, history entry
// or later request URL. The page holds it in memory only, and sends the
// confirmation itself, once; a transient failure can be retried from here.
//
// Every failure a link holder can cause is one message: used, expired,
// superseded and unknown tokens are not told apart. A success ends every
// session of the Account, so whatever identity this tab still holds is
// cleared (identityEnded) and the person is invited to sign in.
export default function ChangeEmailConfirm() {
  const [token] = useState(() => location.hash.slice(1))
  const [state, setState] = useState({ kind: token ? 'working' : 'unusable' })
  const sent = useRef(false)
  useLayoutEffect(() => { if (location.hash) history.replaceState(null, '', location.pathname + location.search) }, [])
  const confirm = useCallback(() => {
    setState({ kind: 'working' })
    api.post('/api/auth/email/change-confirm', { token }, shapes.noContent, { scope: 'public' }).then(() => {
      identityEnded()
      setState({ kind: 'confirmed' })
    }, error => {
      if (error.kind === 'aborted') return
      setState(error.code === 'invalid_action' ? { kind: 'unusable' } : { kind: 'error', error })
    })
  }, [token])
  useEffect(() => {
    if (!token || sent.current) return
    sent.current = true
    confirm()
  }, [token, confirm])
  return <><p className="eyebrow">Account email</p><h1 id="page-title">Confirm your new email</h1>
    {state.kind === 'working' && <Notice>Confirming your new address…</Notice>}
    {state.kind === 'confirmed' && <><Notice tone="accent">Your email address was changed and every session was signed out. Sign in with your new address to continue.</Notice><Link className="text-link" to="/login">Go to sign in</Link></>}
    {state.kind === 'unusable' && <><Notice tone="error">{unusable}</Notice><Link className="text-link" to="/account/email">Go to your Account</Link></>}
    {state.kind === 'error' && <><Notice tone="error">{state.error.message}</Notice><button className="text-button" type="button" onClick={confirm}>Try again</button></>}
  </>
}
