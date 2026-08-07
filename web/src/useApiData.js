import { useEffect, useState } from 'react'

// Shared fetch/loading/error hook with a stale-response guard. All three data
// tabs (FlipLog / TopEarners / Graph) use this so a slow response from a
// previous range can never overwrite a newer one after rapid range changes.
//
// `url` is the request URL (rebuild it when inputs change). `deps` is the
// dependency array that triggers a refetch (e.g. [url, refreshToken]). The
// AbortController cancels the in-flight request and the `cancelled` flag
// guards against a resolved-but-stale response landing after unmount/refetch.
export function useApiData(url, deps) {
  const [data, setData] = useState(null)
  const [error, setError] = useState(null)
  const [loading, setLoading] = useState(true)

  // `deps` is passed in by the caller: the intended, dynamic dependency list.
  // oxlint-disable-next-line react-hooks/exhaustive-deps
  useEffect(() => {
    let cancelled = false
    const controller = new AbortController()
    setLoading(true)
    setError(null)
    fetch(url, { signal: controller.signal })
      .then((res) => {
        if (!res.ok) throw new Error(`GET ${url} failed: ${res.status}`)
        return res.json()
      })
      .then((body) => {
        if (!cancelled) setData(body)
      })
      .catch((err) => {
        // An aborted request is an intentional cancellation, not an error.
        if (!cancelled && err.name !== 'AbortError') setError(err.message)
      })
      .finally(() => {
        if (!cancelled) setLoading(false)
      })
    return () => {
      cancelled = true
      controller.abort()
    }
    // oxlint-disable-next-line react-hooks/exhaustive-deps
  }, deps)

  return { data, error, loading }
}
