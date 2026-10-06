import { useState } from 'react'

// historyFilters.js is the history page's filter model (issue #189): a range
// and an exact item name, turned into the millisecond query the derived
// history routes accept -- start_ms and end_ms, the half-open
// [start_ms, end_ms), and item for GET /api/flips alone. Nothing here ever
// sends the retired seconds-granularity start or end.
//
// A filter is { range, from, to, item }:
//   range  -- 'all', '7d', '30d' or 'custom';
//   from, to -- for 'custom', inclusive local calendar days ('YYYY-MM-DD'),
//            either may be '' for an open bound;
//   item   -- an exact item name, '' for every item.
// Days are the browser's local days, so "to 2026-03-09" ends at the local
// midnight that begins 2026-03-10. A preset is the last N local days
// including today, resolved again on every refresh round.
//
// Filters live in sessionStorage under the signed-in Account's user id, so
// they survive Refresh, in-app navigation and a reload of the tab, and a
// different Account -- whose id does not match -- starts from none.

export const presets = { '7d': 7, '30d': 30 }
export const noFilters = Object.freeze({ range: 'all', from: '', to: '', item: '' })

const storageKey = 'flip.historyFilters'
const day = /^(\d{4})-(\d{2})-(\d{2})$/

// dayStart is Unix milliseconds at local midnight beginning the given day
// plus offset days, or null for anything that is not a real day from 1970
// through 9999.
export function dayStart(value, offset = 0) {
  const match = day.exec(value)
  if (!match) return null
  const [year, month, date] = match.slice(1).map(Number)
  const at = new Date(year, month - 1, date)
  if (year < 1970 || year > 9999 || at.getFullYear() !== year || at.getMonth() !== month - 1 || at.getDate() !== date) return null
  at.setDate(at.getDate() + offset)
  const ms = at.getTime()
  return Number.isSafeInteger(ms) && ms >= 0 ? ms : null
}

// rangeProblem explains why a custom range cannot be applied, or is ''.
export function rangeProblem(from, to) {
  if (from && dayStart(from) === null) return 'Enter a start date from 1970 to 9999.'
  if (to && dayStart(to, 1) === null) return 'Enter an end date from 1970 to 9999.'
  if (from && to && from > to) return 'The start date must be on or before the end date.'
  return ''
}

function valid(filters) {
  if (filters === null || typeof filters !== 'object' || typeof filters.item !== 'string') return false
  if (filters.range === 'all' || Object.hasOwn(presets, filters.range)) return filters.from === '' && filters.to === ''
  return filters.range === 'custom' && typeof filters.from === 'string' && typeof filters.to === 'string' &&
    (filters.from !== '' || filters.to !== '') && rangeProblem(filters.from, filters.to) === ''
}

// interval resolves filters to { start_ms, end_ms } (each omitted when
// unbounded) at the moment now.
export function interval(filters, now) {
  if (Object.hasOwn(presets, filters.range)) {
    const today = new Date(now)
    return { start_ms: new Date(today.getFullYear(), today.getMonth(), today.getDate() - (presets[filters.range] - 1)).getTime() }
  }
  if (filters.range !== 'custom') return {}
  const bounds = {}
  if (filters.from) bounds.start_ms = dayStart(filters.from)
  if (filters.to) bounds.end_ms = dayStart(filters.to, 1)
  return bounds
}

// historyPath is path with the interval and, when given, the item.
export function historyPath(path, bounds, item = '') {
  const query = new URLSearchParams()
  if (item) query.set('item', item)
  if (bounds.start_ms !== undefined) query.set('start_ms', String(bounds.start_ms))
  if (bounds.end_ms !== undefined) query.set('end_ms', String(bounds.end_ms))
  const search = query.toString()
  return search ? `${path}?${search}` : path
}

function load(userId) {
  try {
    const stored = JSON.parse(sessionStorage.getItem(storageKey) ?? 'null')
    if (stored?.userId === userId && valid(stored.filters)) return stored.filters
  } catch {
    // Unreadable or unavailable storage holds no filters.
  }
  return noFilters
}

function save(userId, filters) {
  try {
    sessionStorage.setItem(storageKey, JSON.stringify({ userId, filters }))
  } catch {
    // Filters still apply to this page; they just do not outlive it.
  }
}

// useHistoryFilters is the signed-in Account's filters and a setter that
// keeps them.
export function useHistoryFilters(userId) {
  const [filters, setFilters] = useState(() => load(userId))
  return [filters, next => {
    const value = valid(next) ? next : noFilters
    if (['range', 'from', 'to', 'item'].every(key => value[key] === filters[key])) return
    save(userId, value)
    setFilters(value)
  }]
}
