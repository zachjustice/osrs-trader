import { useSyncExternalStore } from 'react'
import { flushSync } from 'react-dom'
import { currentLocation, navigate } from './router.js'
import { loginPath } from './returnTo.js'

// session.js holds the one signed-in Account the app knows about, and the
// Account generation invariant every request and page relies on.
//
// The Account generation is a counter. Starting a login, a successful login,
// logout, any 401, and any observed change of user id each start a new
// generation (newGeneration), which -- synchronously, before anything else
// runs -- aborts every request still in flight for the old one, forgets the
// Account and the CSRF token, and changes the key protected pages are
// mounted under, so every piece of Account-derived React state is dropped
// with them. A request captures the generation and user id it started under
// (capture); its response commits only while both still match (isCurrent).
// Anything that arrives later is discarded as aborted, never rendered.
//
// The Account itself is only ever learned from GET /api/me, resolved again on
// every navigation to a protected page (resolveSession in account.js). A
// cookie, the login response, a cached object, or the route the browser came
// from is never treated as proof of sign-in.
//
// status is
//   unknown   -- nothing resolved in this generation yet;
//   anonymous -- signed out (or a sign-in is under way);
//   pending   -- signed in, email not yet verified;
//   verified  -- signed in, active and verified.
// checkedKey is the navigation key /api/me last resolved for, and error the
// failure (network, unreadable response, ...) of that resolution, if any.

const listeners = new Set()
let controller = new AbortController()
let state = { generation: 0, status: 'unknown', user: null, checkedKey: null, error: null }

export function sessionState() {
  return state
}

function subscribe(listener) {
  listeners.add(listener)
  return () => listeners.delete(listener)
}

export function useSession() {
  return useSyncExternalStore(subscribe, sessionState)
}

export function publish(changes) {
  state = { ...state, ...changes }
  for (const listener of listeners) listener()
}

export function signedIn() {
  return state.status === 'pending' || state.status === 'verified'
}

// newGeneration is the invariant's only entry point: everything belonging to
// the previous generation is aborted and cleared before it returns.
export function newGeneration(status = 'unknown') {
  controller.abort()
  controller = new AbortController()
  state = { generation: state.generation + 1, status, user: null, checkedKey: null, error: null }
  for (const listener of listeners) listener()
}

export function capture() {
  return { generation: state.generation, userId: state.user?.user_id ?? null, signal: controller.signal }
}

export function isCurrent(captured) {
  return captured.generation === state.generation && captured.userId === (state.user?.user_id ?? null)
}

// A page the browser puts into its back/forward cache keeps nothing of its
// Account: the generation ends as the page is hidden, so the frozen page
// holds only the loading state, and a restored one resolves the Account
// again like any other navigation (router.js).
addEventListener('pagehide', event => {
  if (event.persisted) flushSync(() => newGeneration())
})

// expire handles an involuntary sign-out (any 401): the Account is cleared
// and the browser goes to sign-in, keeping the current path when it is safe
// to return to.
export function expire() {
  const { pathname, search } = currentLocation()
  flushSync(() => {
    newGeneration('anonymous')
    navigate(pathname === '/login' ? `${pathname}${search}` : loginPath(`${pathname}${search}`), { replace: true })
  })
}
