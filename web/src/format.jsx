// Shared formatting helpers used by App.jsx and FlipLog.jsx.

export function fmtGp(v) {
  if (v === null || v === undefined) return '-'
  return v.toLocaleString()
}

export function fmtProfit(v) {
  if (v === null || v === undefined) return '-'
  const s = v.toLocaleString()
  return <span className={v < 0 ? 'neg' : 'pos'}>{v > 0 ? '+' : ''}{s}</span>
}

export function fmtTime(ms) {
  if (!ms) return '-'
  return new Date(ms).toLocaleString()
}

// Formats a `YYYY-MM-DD` day-bucket key (as returned by /api/timeseries) for
// axis labels / tooltips. Constructed with explicit y/m/d (not `new
// Date(dateStr)`, which parses bare "YYYY-MM-DD" as UTC midnight and can
// shift the displayed day by one depending on the viewer's timezone) so the
// label always matches the LOCAL-day bucket the server computed.
export function fmtDate(dateStr) {
  if (!dateStr) return '-'
  const [y, m, d] = dateStr.split('-').map(Number)
  return new Date(y, m - 1, d).toLocaleDateString(undefined, {
    month: 'short',
    day: 'numeric',
  })
}

// Formats a ratio (e.g. 0.47 -> "+47.0%") for ROI display. `null` (e.g. a
// zero buy-cost item, see internal/tradelog/matching's RankItems) renders
// as '-', not 0% or Infinity%, so it can't be misread as "no profit" or
// sorted as a real number by mistake.
export function fmtPercent(v) {
  if (v === null || v === undefined) return '-'
  const pct = v * 100
  const s = pct.toLocaleString(undefined, { maximumFractionDigits: 1, minimumFractionDigits: 1 })
  return <span className={v < 0 ? 'neg' : 'pos'}>{v > 0 ? '+' : ''}{s}%</span>
}

export function fmtStanding(ms) {
  if (ms === null || ms === undefined) return 'unknown'
  const s = Math.round(ms / 1000)
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  const m = Math.floor((s % 3600) / 60)
  const parts = []
  if (d) parts.push(`${d}d`)
  if (h) parts.push(`${h}h`)
  if (m || (!d && !h)) parts.push(`${m}m`)
  return parts.join(' ')
}
