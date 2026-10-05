import { loginPath } from './returnTo.js'

// Issue #98's opaque Plugin authorization-request handles, kept in
// localStorage so registration and email verification can return to the
// request that started them. Only the handle is stored, never the request.
const storedRequests = 'flip.authorizationRequests'

export const previewPath = handle => `/authorize?request_id=${encodeURIComponent(handle)}`
export const requestLoginPath = handle => handle ? loginPath(previewPath(handle)) : '/login'

export function recentRequests() {
  try {
    const entries = JSON.parse(localStorage.getItem(storedRequests) || '[]')
    if (Array.isArray(entries)) return entries.filter(entry =>
      typeof entry.handle === 'string' && Date.now() - entry.started < 30 * 60 * 1000)
  } catch { /* Discard invalid local state. */ }
  return []
}

export function rememberRequest(handle) {
  const entries = recentRequests().filter(entry => entry.handle !== handle)
  entries.push({ handle, started: Date.now() })
  try {
    localStorage.setItem(storedRequests, JSON.stringify(entries.slice(-5)))
  } catch { /* The URL still carries the handle during sign-in. */ }
}

// requestHandle finds the pending request a page is about: its own
// request_id, the one inside a sign-in page's return path, or -- after email
// verification -- the only recent one.
export function requestHandle({ pathname, search }) {
  const query = new URLSearchParams(search)
  if (query.size === 1 && query.get('request_id')) return query.get('request_id')
  if (pathname === '/login' && query.size === 1 && query.get('return_to')) {
    try {
      const target = new URL(query.get('return_to'), location.origin)
      if (target.origin === location.origin && target.pathname === '/authorize' &&
          target.searchParams.size === 1) return target.searchParams.get('request_id')
    } catch { return null }
  }
  if (pathname === '/verify-email') {
    const entries = recentRequests()
    return entries.length === 1 ? entries[0].handle : null
  }
  return null
}
