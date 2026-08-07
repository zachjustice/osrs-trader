// Global filter state (date range + item), persisted to the URL query
// string so a reload / shared link preserves the view. No router library:
// we read/write `location.search` directly via the History API.
//
// URL scheme:
//   ?range=7d              -- preset, last 7 days (computed relative to now)
//   ?range=30d             -- preset, last 30 days
//   ?range=all             -- no range bound (default when `range` is absent)
//   ?start=<epoch_s>&end=<epoch_s>  -- custom range (epoch SECONDS, matching
//                              the /api/flips query params directly)
//   &item=<name-or-id>     -- trade-log-only item filter (see FlipLog)
//
// A custom range omits `range` entirely; presets omit `start`/`end` (they're
// recomputed from "now" on each read so a bookmarked "7d" link always means
// "the last 7 days from whenever you open it", not a frozen window).

export const PRESETS = {
  '7d': 7 * 86400,
  '30d': 30 * 86400,
};

export function readFilters(search = window.location.search) {
  const params = new URLSearchParams(search);
  const range = params.get('range');
  const item = params.get('item') || '';

  if (range === '7d' || range === '30d') {
    return { range, start: null, end: null, item };
  }

  const startParam = params.get('start');
  const endParam = params.get('end');
  if (startParam || endParam) {
    return {
      range: 'custom',
      start: startParam ? Number(startParam) : null,
      end: endParam ? Number(endParam) : null,
      item,
    };
  }

  return { range: 'all', start: null, end: null, item };
}

export function writeFilters(filters, { replace = false } = {}) {
  const params = new URLSearchParams();
  if (filters.range === '7d' || filters.range === '30d') {
    params.set('range', filters.range);
  } else if (filters.range === 'custom') {
    if (filters.start !== null && filters.start !== undefined) {
      params.set('start', String(filters.start));
    }
    if (filters.end !== null && filters.end !== undefined) {
      params.set('end', String(filters.end));
    }
  }
  // range === 'all' -> no range params at all
  if (filters.item) params.set('item', filters.item);

  const qs = params.toString();
  const url = qs ? `${window.location.pathname}?${qs}` : window.location.pathname;
  const method = replace ? 'replaceState' : 'pushState';
  window.history[method](null, '', url);
}

// Resolve `{range, start, end}` to concrete epoch-SECONDS bounds (or null)
// for use as /api/... query params. Presets are computed relative to now.
export function resolveRange(filters, now = Date.now()) {
  if (filters.range === '7d' || filters.range === '30d') {
    const seconds = PRESETS[filters.range];
    return { start: Math.floor(now / 1000) - seconds, end: null };
  }
  if (filters.range === 'custom') {
    return { start: filters.start ?? null, end: filters.end ?? null };
  }
  return { start: null, end: null };
}
