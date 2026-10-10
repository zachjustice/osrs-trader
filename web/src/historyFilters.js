import { useState } from 'react'
import { civilDate, zoneDayStart } from './zone.js'

// historyFilters.js is the history page's filter model (issue #189): a range
// and an exact item name, turned into the millisecond query the derived
// history routes accept -- start_ms and end_ms, the half-open
// [start_ms, end_ms), and item for GET /api/flips alone. Nothing here ever
// sends the retired seconds-granularity start or end.
//
// A filter is { range, from, to, item }:
//   range  -- 'all', '7d', '30d' or 'custom';
//   from, to -- for 'custom', inclusive calendar days ('YYYY-MM-DD'), either
//            may be '' for an open bound;
//   item   -- an exact item name, '' for every item.
// Days are calendar days in the zone the page reads them in (zone.js: the
// Account's, or the browser's until it loads), which the graph request also
// sends as tz. So "to 2026-03-09" ends at that zone's midnight that begins
// 2026-03-10, and a preset is the last N days of that zone including today,
// resolved again on every refresh round. Whether a day is real is the
// calendar's alone, so a filter's validity needs no zone.
//
// Filters live in memory for the Account generation (session.js) they were
// chosen in, so they survive Refresh and in-app navigation, back and forward
// included, and are dropped with the rest of the Account's state the moment
// it changes: a different Account starts from none. They are never written
// to browser storage, where they would sit beside the Account they belong to
// after it signed out (issue #194), so a reload of the tab starts from none.

export const presets = { '7d': 7, '30d': 30 }
export const noFilters = Object.freeze({ range: 'all', from: '', to: '', item: '' })

const day = /^(\d{4})-(\d{2})-(\d{2})$/

// parseDay is [year, month, date] for a real calendar day from 1970 through
// 9999, or null.
function parseDay(value) {
  const match = day.exec(value)
  if (!match) return null
  const [year, month, date] = match.slice(1).map(Number)
  const at = new Date(Date.UTC(year, month - 1, date))
  if (year < 1970 || year > 9999 || at.getUTCFullYear() !== year || at.getUTCMonth() !== month - 1 || at.getUTCDate() !== date) return null
  return [year, month, date]
}

// dayStart is Unix milliseconds at the midnight beginning the given day plus
// offset calendar days in zone, or null for anything that is not a real day
// from 1970 through 9999. The first day in a zone ahead of UTC begins before
// the epoch, which the server does not accept; nothing is recorded then, so
// it begins at 0.
export function dayStart(value, zone, offset = 0) {
  const parsed = parseDay(value)
  if (!parsed) return null
  const [year, month, date] = parsed
  const ms = zoneDayStart(year, month, date + offset, zone)
  return Number.isSafeInteger(ms) ? Math.max(ms, 0) : null
}

// rangeProblem explains why a custom range cannot be applied, or is ''.
export function rangeProblem(from, to) {
  if (from && parseDay(from) === null) return 'Enter a start date from 1970 to 9999.'
  if (to && parseDay(to) === null) return 'Enter an end date from 1970 to 9999.'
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
// unbounded) at the moment now, with days read in zone.
export function interval(filters, now, zone) {
  if (Object.hasOwn(presets, filters.range)) {
    const { year, month, day: today } = civilDate(now, zone)
    return { start_ms: Math.max(zoneDayStart(year, month, today - (presets[filters.range] - 1), zone), 0) }
  }
  if (filters.range !== 'custom') return {}
  const bounds = {}
  if (filters.from) bounds.start_ms = dayStart(filters.from, zone)
  if (filters.to) bounds.end_ms = dayStart(filters.to, zone, 1)
  return bounds
}

// historyPath is path with the interval and, when given, the item (the Flip
// Log's) and the tz the days are read in (the graph's).
export function historyPath(path, bounds, { item = '', tz = '' } = {}) {
  const query = new URLSearchParams()
  if (item) query.set('item', item)
  if (bounds.start_ms !== undefined) query.set('start_ms', String(bounds.start_ms))
  if (bounds.end_ms !== undefined) query.set('end_ms', String(bounds.end_ms))
  if (tz) query.set('tz', tz)
  const search = query.toString()
  return search ? `${path}?${search}` : path
}

let kept = { generation: null, filters: noFilters }

// useHistoryFilters is the current Account generation's filters and a setter
// that keeps them.
export function useHistoryFilters(generation) {
  const [filters, setFilters] = useState(() => kept.generation === generation ? kept.filters : noFilters)
  return [filters, next => {
    const value = valid(next) ? next : noFilters
    if (['range', 'from', 'to', 'item'].every(key => value[key] === filters[key])) return
    kept = { generation, filters: value }
    setFilters(value)
  }]
}
