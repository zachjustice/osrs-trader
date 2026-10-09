import { flushSync } from 'react-dom'
import { api, shapes } from './api.js'
import { currentLocation, loadsDocument, navigate } from './router.js'
import { capture, isCurrent, newGeneration, publish, sessionState, signedIn } from './session.js'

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

// signOut clears the Account and shows sign-in, synchronously, then sends
// request (if any) best effort; a later login waits for it. Sign-in from
// /authorize is a document load (router.js), which would cancel the request
// under way, so that load waits for the request to settle instead.
function signOut(request) {
  const loading = loadsDocument('/login')
  flushSync(() => {
    newGeneration('anonymous')
    if (!loading) navigate('/login')
  })
  const sent = request ? request().catch(() => {}) : Promise.resolve()
  if (request) loggingOut = sent
  if (loading) sent.then(() => navigate('/login'))
  return sent
}

// sessionRevoked is for a success that the server answered by revoking every
// session including this one (a password change): there is nothing to log
// out of, so no request is sent -- the Account and the CSRF token are
// cleared and sign-in shown, with no return path.
export function sessionRevoked() {
  signOut()
}

// identityEnded clears the Account this tab knew, if any, without leaving
// the page: a confirmed email change ended every session of the Account, so
// nothing the UI still holds about it may outlive the confirmation.
export function identityEnded() {
  if (signedIn()) newGeneration('anonymous')
}

// updateUser replaces the signed-in Account's User with one the server just
// returned for it. started is capture()'s result from before the request: a
// different generation or user id means the Account moved on meanwhile, and
// the response is dropped.
export function updateUser(started, user) {
  if (!isCurrent(started) || user.user_id !== sessionState().user?.user_id) return
  publish({ user })
}

// logout clears the Account and shows sign-in -- with no return path, since
// nothing private should be reopened by the next person to sign in -- before
// the server is even asked; the CSRF-protected request that ends the session
// is best effort. A later login waits for it, so its expired cookie cannot
// land on top of the new session's.
export function logout() {
  return signOut(() => api.post('/api/auth/logout', undefined, shapes.noContent, { scope: 'detached' }))
}

// endCurrentSession is revoking this browser's own session from the session
// list: the same local clearing as logout, then a best-effort DELETE.
export function endCurrentSession(id) {
  return signOut(() => api.delete(`/api/sessions/${encodeURIComponent(id)}`, shapes.noContent, { scope: 'detached' }))
}
