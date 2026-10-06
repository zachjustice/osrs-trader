import { useSyncExternalStore } from 'react'
import { api, shapes } from './api.js'
import { useSession } from './session.js'

// display.js applies the signed-in Account's display preferences -- theme and
// timezone -- across the whole app (issue #190).
//
// Display values belong to one Account generation (session.js). They are
// adopted only from a GET or PUT /api/preferences answered within that
// generation, and are ignored the moment it ends, so nothing of one Account's
// display can show for the next. Until the current generation's preferences
// have loaded -- signed out, pending, still loading, or a failed load -- the
// app uses the system theme (prefers-color-scheme) and the browser's own
// timezone.
//
// Within a generation the highest preferences version wins: a GET that was
// already in flight when a save returned cannot put the older values back.
//
// Nothing is persisted. The theme could be, but the safer default -- the
// system appearance until authenticated preferences arrive -- needs no
// storage that an Account change would have to clear.
//
// Timestamps keep their millisecond values; only their formatting follows the
// selected timezone (Time.jsx).

export const systemDisplay = Object.freeze({ theme: 'system', timezone: undefined })

const listeners = new Set()
let state = null
let loading = null

function subscribe(listener) {
  listeners.add(listener)
  return () => listeners.delete(listener)
}

function snapshot() {
  return state
}

// adoptDisplay applies preferences answered within generation. A page passes
// the generation it is mounted under, so a late answer for an older one is
// dropped.
export function adoptDisplay(preferences, generation) {
  if (state && state.generation === generation && state.version > preferences.version) return
  if (state && state.generation > generation) return
  state = { generation, version: preferences.version, theme: preferences.display.theme, timezone: preferences.display.timezone }
  for (const listener of listeners) listener()
}

// loadDisplay reads the current generation's preferences once, so the theme
// and timezone apply on every page, not only the pages that read preferences
// themselves. A failure leaves the system defaults and is tried again on the
// next navigation.
export function loadDisplay(generation) {
  if (state?.generation === generation || loading === generation) return
  loading = generation
  api.get('/api/preferences', shapes.preferences).then(
    preferences => adoptDisplay(preferences, generation),
    () => {},
  ).finally(() => { if (loading === generation) loading = null })
}

// useDisplay is the display in effect for the current generation.
export function useDisplay() {
  const { generation } = useSession()
  const current = useSyncExternalStore(subscribe, snapshot)
  return current && current.generation === generation ? current : systemDisplay
}
