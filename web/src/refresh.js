import { useCallback, useEffect, useRef, useState } from 'react'
import { api } from './api.js'

// refresh.js is the history page's shared refresh round (issue #188). Every
// view on the page names its read in one sources object --
// { name: { path, expect } }, each an owned GET of the signed-in Account's
// history -- and one round re-reads all of them together. sources may
// instead be a function returning that object, called once as each round
// starts, so paths that depend on the time (a "last 7 days" filter, issue
// #189) are resolved once per round and every view reads the same interval.
// Its names must not change between calls; a new sources value (a changed
// filter) starts a new round. Nothing here can
// import, name a file path, or ask the server to scan anything: a round is
// only those GETs, through api.js, so they carry the browser's cookies and
// never an Authorization header.
//
// A round commits all at once, after every read has settled, so the views on
// screen always come from the same round and agree with each other. Per view
// it keeps:
//   data       -- the last body received, or null before the first success;
//   receivedAt -- when the BROWSER received that body (Date.now() as its
//                 response arrived), not any server time;
//   error      -- the ApiError of the latest round's read, or null. A view
//                 with both data and an error is stale: it shows what it last
//                 received, and must say so;
//   path       -- the resolved request path of the latest read of this view
//                 that succeeded, or that failed with nothing to keep (null
//                 before any read). A failed read keeps the old data as
//                 stale only when its path is the one now being read (a plain
//                 Refresh, an override reload, a preset that resolves to the
//                 same interval); when the view's own request changed, the
//                 data is dropped, so stale data is never from a different
//                 range. A filter change that leaves a view's path alone (the
//                 unfiltered ledger) never costs that view its data.
// and for the round:
//   running    -- a round is in flight;
//   settled    -- at least one round has committed;
//   failed     -- the names whose read failed in the latest round. A round
//                 is current only when this is empty, so a partial failure
//                 never claims everything is current.
//
// A new round supersedes one still running (its replies are discarded), and
// a round ended by the Account generation (aborted, or a 401 that signed the
// browser out) commits nothing: the page is about to be dropped with it.

const resolve = sources => typeof sources === 'function' ? sources() : sources

function initial(sources) {
  const panels = {}
  for (const name of Object.keys(resolve(sources))) panels[name] = { data: null, receivedAt: null, error: null, path: null }
  return { panels, running: true, settled: false, failed: [] }
}

export function useRefreshRound(sources) {
  const [state, setState] = useState(() => initial(sources))
  const active = useRef(null)

  const refresh = useCallback(() => {
    active.current?.abort()
    const controller = new AbortController()
    active.current = controller
    setState(current => current.running ? current : { ...current, running: true })
    const round = resolve(sources)
    const names = Object.keys(round)
    Promise.allSettled(names.map(name => api.get(round[name].path, round[name].expect, { signal: controller.signal })
      .then(data => ({ data, receivedAt: Date.now() }))))
      .then(results => {
        if (active.current !== controller) return
        active.current = null
        if (results.some(result => result.status === 'rejected' && ['aborted', 'unauthorized'].includes(result.reason.kind))) return
        setState(current => {
          const panels = { ...current.panels }
          const failed = []
          results.forEach((result, index) => {
            const name = names[index]
            if (result.status === 'fulfilled') panels[name] = { ...result.value, error: null, path: round[name].path }
            else {
              panels[name] = panels[name].path === round[name].path
                ? { ...panels[name], error: result.reason }
                : { data: null, receivedAt: null, error: result.reason, path: round[name].path }
              failed.push(name)
            }
          })
          return { panels, running: false, settled: true, failed }
        })
      })
  }, [sources])

  useEffect(() => {
    refresh()
    return () => active.current?.abort()
  }, [refresh])

  return { ...state, refresh }
}
