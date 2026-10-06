import { useSyncExternalStore } from 'react'
import { routes } from './routes.js'

// router.js is the app's whole client-side routing: the History API plus a
// location snapshot React subscribes to. A fixed set of paths need no routing
// library. Every navigation, back/forward included, gets a new key, so a
// protected page re-resolves the Account on each one rather than trusting
// the route it came from.

let key = 0
let current = read()
const listeners = new Set()

function read() {
  return { pathname: location.pathname, search: location.search, key: ++key }
}

function changed() {
  current = read()
  for (const listener of listeners) listener()
}

addEventListener('popstate', changed)
// A page restored from the back/forward cache is a navigation too.
addEventListener('pageshow', event => { if (event.persisted) changed() })

function subscribe(listener) {
  listeners.add(listener)
  return () => listeners.delete(listener)
}

export function useLocation() {
  return useSyncExternalStore(subscribe, () => current)
}

export function currentLocation() {
  return current
}

// navigate changes the page without a document load. Only same-origin
// relative targets reach it.
export function navigate(to, { replace = false } = {}) {
  history[replace ? 'replaceState' : 'pushState'](null, '', to)
  changed()
}

// go navigates within the app when the target is one of its pages and loads
// it as a document otherwise (a server-only page such as Swagger's UI).
export function go(to, options) {
  if (Object.hasOwn(routes, new URL(to, location.origin).pathname)) navigate(to, options)
  else location.assign(to)
}
