// safeReturnPath accepts only a normalized same-origin absolute path, the
// client's copy of the server's safeReturnDestination: encoded separators,
// backslashes, dot segments, and anything protocol-relative are refused
// before any decoding order can turn them into another origin.
export function safeReturnPath(target) {
  if (typeof target !== 'string' || !target.startsWith('/') || target.startsWith('//') || target.includes('#')) return null
  let path = target.split('?')[0]
  for (let pass = 0; pass < 16; pass++) {
    if (path.includes('\\') || /%2f|%5c/i.test(path)) return null
    let decoded
    try { decoded = decodeURIComponent(path) } catch { return null }
    if (decoded === path) {
      const parts = path.split('/')
      if (path.startsWith('//') || path.includes('//') || parts.some(part => part === '.' || part === '..')) return null
      return target
    }
    path = decoded
  }
  return null
}

// loginPath is the sign-in page, returning to target when it is safe.
export function loginPath(target) {
  return target && safeReturnPath(target) ? `/login?return_to=${encodeURIComponent(target)}` : '/login'
}
