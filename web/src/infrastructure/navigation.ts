import { z } from 'zod'
import { referrerPolicyFor } from './referrer-policy'

const destinations = new Set([
  '/',
  '/history',
  '/account',
  '/account/identity',
  '/account/email',
  '/account/password',
  '/account/profile',
  '/account/sessions',
  '/account/devices',
  '/settings',
])
const handleSchema = z.string().regex(/^[a-zA-Z0-9_-]{1,128}$/)
const storedSchema = z
  .array(z.object({ handle: handleSchema, started: z.number().finite() }))
  .max(5)
const storageKey = 'flip.authorizationRequests'
export function authorizationHandle(value: unknown) {
  const result = handleSchema.safeParse(value)
  return result.success ? result.data : null
}
export function safeReturnPath(value: unknown): string | null {
  if (
    typeof value !== 'string' ||
    !value.startsWith('/') ||
    /[\\#\s]/.test(value)
  )
    return null
  // Ordinary return destinations may carry page-local search state. The
  // allowlisted pathname is enough to restore the requested page.
  const pathname = value.split('?')[0]
  if (pathname && destinations.has(pathname)) return pathname
  if (!value.startsWith('/authorize?')) return null
  const query = new URLSearchParams(value.slice('/authorize?'.length))
  const handle = authorizationHandle(query.get('request_id'))
  return handle && query.size === 1
    ? '/authorize?request_id=' + encodeURIComponent(handle)
    : null
}
export function rememberAuthorization(handle: string) {
  if (!authorizationHandle(handle)) return
  try {
    const entries = recentAuthorizations().filter(
      (entry) => entry.handle !== handle,
    )
    window.localStorage.setItem(
      storageKey,
      JSON.stringify([...entries, { handle, started: Date.now() }].slice(-5)),
    )
  } catch {
    /* The validated return URL also carries the opaque handle. */
  }
}
// A Plugin request named by a sign-in or registration return is remembered so
// verification, possibly in a later document, can resume it.
export function rememberReturn(returnTo: unknown) {
  const safe = safeReturnPath(returnTo)
  if (!safe?.startsWith('/authorize?')) return
  const handle = authorizationHandle(
    new URLSearchParams(safe.slice('/authorize?'.length)).get('request_id'),
  )
  if (handle) rememberAuthorization(handle)
}
// A decided or unavailable request no longer outranks ordinary destinations.
export function forgetAuthorization(handle: string) {
  try {
    window.localStorage.setItem(
      storageKey,
      JSON.stringify(
        recentAuthorizations().filter((entry) => entry.handle !== handle),
      ),
    )
  } catch {
    /* Expiry still retires the handle. */
  }
}
export function clearAuthorizationRequests() {
  try {
    window.localStorage.removeItem(storageKey)
  } catch {
    /* Storage may be unavailable; expired handles still cannot grant access. */
  }
}
export function recentAuthorizations() {
  try {
    const parsed: unknown = JSON.parse(
      window.localStorage.getItem(storageKey) ?? '[]',
    )
    const result = storedSchema.safeParse(parsed)
    return result.success
      ? result.data.filter(
          (entry) =>
            entry.started <= Date.now() &&
            Date.now() - entry.started < 30 * 60_000,
        )
      : []
  } catch {
    return []
  }
}
// Several open requests are ambiguous; the Plugin can start the chosen one again.
export function pendingAuthorization() {
  const recent = recentAuthorizations()
  return recent.length === 1 && recent[0]
    ? '/authorize?request_id=' + encodeURIComponent(recent[0].handle)
    : null
}
export function signInDestination(returnTo: unknown) {
  const safe = safeReturnPath(returnTo)
  if (safe?.startsWith('/authorize?')) return safe
  return pendingAuthorization() ?? safe ?? '/history'
}
export function returnSearch(returnTo: unknown) {
  const safe = safeReturnPath(returnTo)
  return safe ? '?return_to=' + encodeURIComponent(safe) : ''
}

// Emailed action links carry a single-use credential in the fragment. It is
// taken before the router starts and kept only in memory, so it never reaches
// the address bar, browser history or a request URL. Reactivation links are
// retired: their credential is removed and discarded.
const actionPages = new Set([
  '/verify-email',
  '/reset-password',
  '/change-email/confirm',
  '/reactivate',
])
const tokenSchema = z.string().regex(/^[A-Za-z0-9_-]{16,256}$/)
let emailed: { path: string; token: string } | null = null
export function takeEmailedToken() {
  const path = window.location.pathname
  if (!actionPages.has(path) || !window.location.hash) return
  const token = tokenSchema.safeParse(window.location.hash.slice(1))
  window.history.replaceState(null, '', path + window.location.search)
  emailed =
    token.success && path !== '/reactivate' ? { path, token: token.data } : null
}
export function emailedToken(path: string) {
  return emailed?.path === path ? emailed.token : null
}
export function spendEmailedToken() {
  emailed = null
}
export function crossesAuthorizationBoundary(from: string, to: string) {
  return (
    referrerPolicyFor(from.split('?')[0] ?? '/') !==
    referrerPolicyFor(to.split('?')[0] ?? '/')
  )
}

export function prepareDocumentNavigation(path: string) {
  if (
    location.pathname === '/authorize' &&
    crossesAuthorizationBoundary(location.pathname, path)
  ) {
    const meta = document.querySelector('meta[name="referrer"]')
    meta?.setAttribute('content', 'no-referrer')
  }
}
export function loadDocument(path: string) {
  prepareDocumentNavigation(path)
  window.location.assign(path)
}
