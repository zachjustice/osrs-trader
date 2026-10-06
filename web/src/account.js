import { flushSync } from 'react-dom'
import { api, shapes } from './api.js'
import { currentLocation, navigate } from './router.js'
import { capture, newGeneration, publish, sessionState } from './session.js'

// account.js holds the actions that change who is signed in. Each one follows
// session.js's Account generation invariant.

let resolving = null
let loggingOut = Promise.resolve()

const verified = user => user.status === 'active' && user.email_verified

// resolveSession asks GET /api/me who is signed in, for the navigation whose
// key is navigationKey. A protected page renders only once this has resolved
// for its own navigation. A different user id than the one already known
// starts a new generation; a 401 has already signed the browser out (api.js).
export function resolveSession(navigationKey, { retry = false } = {}) {
  const { generation } = sessionState()
  if (!retry && resolving?.key === navigationKey && resolving.generation === generation) return
  resolving = { key: navigationKey, generation }
  publish({ checkedKey: null, error: null })
  const started = capture()
  api.get('/api/me', shapes.me, { scope: 'session' }).then(({ user }) => {
    if (sessionState().generation !== started.generation || currentLocation().key !== navigationKey) return
    if (started.userId !== null && started.userId !== user.user_id) newGeneration()
    publish({ status: verified(user) ? 'verified' : 'pending', user, checkedKey: navigationKey, error: null })
  }, error => {
    if (error.kind === 'aborted' || error.kind === 'unauthorized' || sessionState().generation !== started.generation || currentLocation().key !== navigationKey) return
    publish({ checkedKey: navigationKey, error })
  })
}

// login signs in with credentials and returns the user the server answered
// with. Starting it and completing it each start a new generation; the
// Account is still resolved through /api/me by whatever page comes next.
export async function login(credentials) {
  await loggingOut
  newGeneration('anonymous')
  const { user } = await api.post('/api/auth/login', credentials, shapes.login, { scope: 'public' })
  newGeneration('unknown')
  return user
}

// clearLocally is the sign-out both logout and a revoked current session take:
// the Account is cleared and sign-in shown -- with no return path, since
// nothing private should be reopened by the next person to sign in -- before
// the server is even asked.
function clearLocally() {
  flushSync(() => {
    newGeneration('anonymous')
    navigate('/login')
  })
}

// logout clears the Account locally; the CSRF-protected request that ends the
// session is best effort. A later login waits for it, so its expired cookie
// cannot land on top of the new session's.
export function logout() {
  clearLocally()
  loggingOut = api.post('/api/auth/logout', undefined, shapes.noContent, { scope: 'detached' }).catch(() => {})
  return loggingOut
}

// endCurrentSession is revoking this browser's own session from the session
// list: the same local clearing as logout, then a best-effort DELETE.
export function endCurrentSession(id) {
  clearLocally()
  loggingOut = api.delete(`/api/sessions/${encodeURIComponent(id)}`, shapes.noContent, { scope: 'detached' }).catch(() => {})
  return loggingOut
}
