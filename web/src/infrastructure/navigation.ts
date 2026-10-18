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
  '/billing',
])
const handleSchema = z.string().regex(/^[a-zA-Z0-9_-]{1,128}$/)
// An opaque handle the Plugin started on the website: an authorization
// request to approve, or a detected Character connection to confirm. Entries
// stored before connections existed have no kind and are authorizations.
type PluginContext = {
  kind: 'authorization' | 'connection' | 'purchase'
  handle: string
}
const storedSchema = z
  .array(
    z.object({
      kind: z
        .enum(['authorization', 'connection', 'purchase'])
        .default('authorization'),
      handle: handleSchema,
      started: z.number().finite(),
    }),
  )
  .max(5)
const storageKey = 'flip.authorizationRequests'
const contextPages = {
  authorization: ['/authorize', 'request_id'],
  connection: ['/characters/confirm', 'connection'],
  purchase: ['/billing', 'purchase_context'],
} as const
export function authorizationHandle(value: unknown) {
  const result = handleSchema.safeParse(value)
  return result.success ? result.data : null
}
function contextPath({ kind, handle }: PluginContext) {
  const [path, parameter] = contextPages[kind]
  return path + '?' + parameter + '=' + encodeURIComponent(handle)
}
// The Plugin context a path names, when it is exactly one handle on its page.
function pluginContext(value: string): PluginContext | null {
  for (const kind of ['authorization', 'connection', 'purchase'] as const) {
    const [path, parameter] = contextPages[kind]
    if (!value.startsWith(path + '?')) continue
    const query = new URLSearchParams(value.slice(path.length + 1))
    const handle = authorizationHandle(query.get(parameter))
    return handle && query.size === 1 ? { kind, handle } : null
  }
  return null
}
export function isPluginContext(path: string) {
  return pluginContext(path) !== null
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
  const context = pluginContext(value)
  if (context) return contextPath(context)
  if (pathname && destinations.has(pathname)) return pathname
  return null
}
function remember(context: PluginContext) {
  if (!authorizationHandle(context.handle)) return
  try {
    const entries = recentPluginContexts().filter(
      (entry) => entry.handle !== context.handle,
    )
    window.localStorage.setItem(
      storageKey,
      JSON.stringify(
        [...entries, { ...context, started: Date.now() }].slice(-5),
      ),
    )
  } catch {
    /* The validated return URL also carries the opaque handle. */
  }
}
export function rememberAuthorization(handle: string) {
  remember({ kind: 'authorization', handle })
}
export function rememberConnection(handle: string) {
  remember({ kind: 'connection', handle })
}
export function rememberPurchase(handle: string) {
  remember({ kind: 'purchase', handle })
}
// A Plugin context named by a sign-in or registration return is remembered so
// verification, possibly in a later document, can resume it.
export function rememberReturn(returnTo: unknown) {
  const safe = safeReturnPath(returnTo)
  const context = safe ? pluginContext(safe) : null
  if (context) remember(context)
}
// A decided or unavailable context no longer outranks ordinary destinations.
export function forgetPluginContext(handle: string) {
  try {
    window.localStorage.setItem(
      storageKey,
      JSON.stringify(
        recentPluginContexts().filter((entry) => entry.handle !== handle),
      ),
    )
  } catch {
    /* Expiry still retires the handle. */
  }
}
export function clearPluginContexts() {
  try {
    window.localStorage.removeItem(storageKey)
  } catch {
    /* Storage may be unavailable; expired handles still cannot grant access. */
  }
}
// Both kinds of context expire on the server 30 minutes after the Plugin
// started them.
function recentPluginContexts() {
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
// Several open contexts are ambiguous; the Plugin can start the chosen one again.
export function pendingPluginContext() {
  const recent = recentPluginContexts()
  return recent.length === 1 && recent[0] ? contextPath(recent[0]) : null
}
export function signInDestination(returnTo: unknown) {
  const safe = safeReturnPath(returnTo)
  if (safe && isPluginContext(safe)) return safe
  return pendingPluginContext() ?? safe ?? '/history'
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
