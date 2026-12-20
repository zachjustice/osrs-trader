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
const storedContextSchema = z.object({
  kind: z
    .enum(['authorization', 'connection', 'purchase'])
    .default('authorization'),
  handle: handleSchema,
  started: z.number().finite(),
  status: z.enum(['remembered', 'settled']).default('remembered'),
})
const storedSchema = z.array(storedContextSchema).max(5)
const metadataSchema = z.array(storedContextSchema)
const storageKey = 'flip.authorizationRequests'
const metadataStorageKey = 'flip.pluginContextMetadata'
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
type StoredContext = z.infer<typeof storedSchema>[number]
// Both kinds of context expire on the server 30 minutes after the Plugin
// started them.
const contextLifetime = 30 * 60_000
function isLive(entry: StoredContext, now: number) {
  return (
    entry.status === 'remembered' &&
    entry.started <= now &&
    now - entry.started < contextLifetime
  )
}
function storedContexts(): StoredContext[] {
  try {
    const parsed: unknown = JSON.parse(
      window.localStorage.getItem(storageKey) ?? '[]',
    )
    const result = storedSchema.safeParse(parsed)
    return result.success ? result.data : []
  } catch {
    return []
  }
}
function storedMetadata(): StoredContext[] {
  try {
    const parsed: unknown = JSON.parse(
      window.localStorage.getItem(metadataStorageKey) ?? '[]',
    )
    const result = metadataSchema.safeParse(parsed)
    return result.success ? result.data : []
  } catch {
    return []
  }
}
// Context slots are capped, but their lifetimes and settled state are not.
// Existing slots seed the metadata so upgrading a browser does not renew one.
function contextMetadata() {
  const byHandle = new Map<string, StoredContext>()
  for (const entry of storedContexts()) byHandle.set(entry.handle, entry)
  for (const entry of storedMetadata()) byHandle.set(entry.handle, entry)
  return [...byHandle.values()]
}
function storeMetadata(entries: StoredContext[]) {
  window.localStorage.setItem(metadataStorageKey, JSON.stringify(entries))
}
// Retired entries stay as tombstones so revisiting their handle cannot start
// them again. They are evicted before any live context; metadata retains their
// status and original start after the five context slots fill.
function store(entries: StoredContext[]) {
  const now = Date.now()
  const ordered = [
    ...entries.filter((entry) => !isLive(entry, now)),
    ...entries.filter((entry) => isLive(entry, now)),
  ]
  window.localStorage.setItem(storageKey, JSON.stringify(ordered.slice(-5)))
}
// Revisiting a handle keeps its original start and status: the server's
// deadline does not move, and a settled context stays settled.
function remember(context: PluginContext) {
  if (!authorizationHandle(context.handle)) return
  try {
    const now = Date.now()
    const entries = storedContexts()
    const metadata = contextMetadata()
    const previous = metadata.find((entry) => entry.handle === context.handle)
    const entry = {
      ...context,
      started: previous && previous.started <= now ? previous.started : now,
      status: previous?.status ?? 'remembered',
    } satisfies StoredContext
    storeMetadata([
      ...metadata.filter((known) => known.handle !== context.handle),
      entry,
    ])
    store([
      ...entries.filter((known) => known.handle !== context.handle),
      entry,
    ])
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
  if (!authorizationHandle(handle)) return
  try {
    const entries = storedContexts()
    const metadata = contextMetadata()
    const previous = metadata.find((entry) => entry.handle === handle)
    const settled = previous
      ? { ...previous, status: 'settled' as const }
      : {
          kind: 'authorization' as const,
          handle,
          started: Date.now(),
          status: 'settled' as const,
        }
    storeMetadata([
      ...metadata.filter((entry) => entry.handle !== handle),
      settled,
    ])
    store([...entries.filter((entry) => entry.handle !== handle), settled])
  } catch {
    /* Expiry still retires the handle. */
  }
}
export function clearPluginContexts() {
  try {
    window.localStorage.removeItem(storageKey)
    window.localStorage.removeItem(metadataStorageKey)
  } catch {
    /* Storage may be unavailable; expired handles still cannot grant access. */
  }
}
function recentPluginContexts() {
  const now = Date.now()
  return storedContexts().filter((entry) => isLive(entry, now))
}
// Several open contexts are ambiguous; the Plugin can start the chosen one again.
export function pendingPluginContext() {
  const recent = recentPluginContexts()
  return recent.length === 1 && recent[0] ? contextPath(recent[0]) : null
}
export function signInDestination(returnTo: unknown) {
  const safe = safeReturnPath(returnTo)
  const direct = safe ? pluginContext(safe) : null
  if (direct) {
    const remembered = contextMetadata().find(
      (entry) => entry.handle === direct.handle,
    )
    if (!remembered || isLive(remembered, Date.now()))
      return contextPath(direct)
    return pendingPluginContext() ?? '/history'
  }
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
