// Phase 6: manual reclassification. One place owning the PUT call so every
// view triggers the same refetch afterwards (via App's refreshToken).

// Set or clear an override for one offer. `value` is 'not_flip' | 'force_flip'
// | null (null clears). Throws on a non-2xx response with the server's detail.
export async function setOverride(uuid, value) {
  const res = await fetch(`/api/overrides/${encodeURIComponent(uuid)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ override: value }),
  })
  if (!res.ok) {
    const body = await res.json().catch(() => ({}))
    throw new Error(body.detail || `PUT /api/overrides failed: ${res.status}`)
  }
  return res.json()
}
