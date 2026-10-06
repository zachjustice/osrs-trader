// takeFragmentToken reads the single-use token an emailed link carries in its
// URL fragment and removes the fragment from the address bar, synchronously,
// before the page makes any request or loads any resource. It is idempotent
// per navigation key, so React's double render in development reads the same
// token instead of finding the fragment already gone.
let taken = { key: null, token: '' }

export function takeFragmentToken(key) {
  if (taken.key === key) return taken.token
  const token = location.hash.slice(1)
  if (location.hash) history.replaceState(null, '', location.pathname + location.search)
  taken = { key, token }
  return token
}
