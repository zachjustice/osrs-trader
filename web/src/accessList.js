import { useCallback, useEffect, useState } from 'react'
import { api } from './api.js'

// useList loads path once and again on reload(). A reload keeps showing the
// current list; only the first load, and a retry, show the loading state.
export function useList(path, expect) {
  const [state, setState] = useState({ status: 'loading' })
  const load = useCallback(() => api.get(path, expect).then(
    body => setState({ status: 'ready', body }),
    error => { if (error.kind !== 'aborted') setState({ status: 'error', error }) },
  ), [path, expect])
  useEffect(() => { load() }, [load])
  const retry = () => { setState({ status: 'loading' }); load() }
  return [state, load, retry]
}

// revoke runs one DELETE and turns its outcome into the notice a page shows.
// A 404 -- missing, already revoked, or never this Account's -- is the same
// "already gone"; the caller refreshes after either it or success.
export async function revoke(path, { done, gone }) {
  try {
    await api.delete(path, value => value === undefined)
    return { ok: true, notice: { text: done } }
  } catch (error) {
    if (error.kind === 'aborted') return { ok: false, notice: null }
    if (error.kind === 'not_found') return { ok: true, notice: { text: gone } }
    return { ok: false, notice: { tone: 'error', text: error.message } }
  }
}
