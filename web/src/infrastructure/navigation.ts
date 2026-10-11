import { z } from 'zod'
import { referrerPolicyFor } from './referrer-policy'

const destinations = new Set([
  '/',
  '/history',
  '/account',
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
export function signInDestination(returnTo: unknown) {
  const safe = safeReturnPath(returnTo)
  if (safe?.startsWith('/authorize?')) return safe
  const recent = recentAuthorizations()
  if (recent.length === 1 && recent[0])
    return '/authorize?request_id=' + encodeURIComponent(recent[0].handle)
  return safe ?? '/history'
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
