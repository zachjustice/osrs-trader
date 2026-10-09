import { useSyncExternalStore } from 'react'
import { referrerPolicyFor } from './referrerPolicy.js'
import { routes } from './routes.js'

// router.js is the app's whole client-side routing: the History API plus a
// location snapshot React subscribes to. A fixed set of paths need no routing
// library. Every navigation, back/forward included, gets a new key, so a
// protected page re-resolves the Account on each one rather than trusting
// the route it came from.
//
// A navigation stays in the document only while the target page shares the
// document's referrer policy (referrerPolicy.js); one that crosses it loads
// the target as a document, so every history entry of a document shares its
// policy and back/forward never crosses one without a load either.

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

// The policy the shell stated when this document loaded; leave (below) may
// tighten the live meta tag, never this.
const policyMeta = document.querySelector('meta[name="referrer"]')
const documentPolicy = policyMeta?.content ?? referrerPolicyFor(location.pathname)

addEventListener('popstate', changed)
// A page restored from the back/forward cache is a navigation too, under the
// policy its document loaded with.
addEventListener('pageshow', event => {
  if (!event.persisted) return
  if (policyMeta) policyMeta.content = documentPolicy
  changed()
})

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

// loadsDocument says whether navigate(to) has to load a new document: to's
// page has a different referrer policy than this document.
export function loadsDocument(to) {
  return referrerPolicyFor(new URL(to, location.href).pathname) !== documentPolicy
}

// leave loads to as a new document. The request for it, and so the next
// document's referrer, is sent under no-referrer whatever this document's
// policy: leaving /authorize discloses nothing either.
function leave(to, replace) {
  if (policyMeta) policyMeta.content = 'no-referrer'
  if (replace) location.replace(to)
  else location.assign(to)
}

// navigate changes the page, without a document load unless the target's
// referrer policy differs from this document's. Only same-origin relative
// targets reach it. replace keeps its meaning either way.
export function navigate(to, { replace = false } = {}) {
  if (loadsDocument(to)) return leave(to, replace)
  history[replace ? 'replaceState' : 'pushState'](null, '', to)
  changed()
}

// go navigates within the app when the target is one of its pages and loads
// it as a document otherwise (a server-only page such as Swagger's UI).
export function go(to, options) {
  if (Object.hasOwn(routes, new URL(to, location.origin).pathname)) navigate(to, options)
  else leave(to, options?.replace)
}
