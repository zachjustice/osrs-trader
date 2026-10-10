// zone.js places calendar days in an IANA time zone with Intl alone, so the
// history page can say what "a day" is in the Account's zone rather than the
// browser's (issue #219). The host's own zone is never an input: every
// function takes the zone it works in.
//
// The page sends the same zone to GET /api/timeseries as tz, and the server
// buckets days there, so a range's instants and the graph's days agree.
// Days are counted as calendar days, not 24-hour spans: a daylight saving day
// is 23 or 25 hours, and a fixed offset would start every later day an hour
// out.

const msPerDay = 86_400_000

const formatters = new Map()

function formatter(zone) {
  let found = formatters.get(zone)
  if (!found) {
    found = new Intl.DateTimeFormat('en-US', {
      timeZone: zone, hourCycle: 'h23', year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric', second: 'numeric',
    })
    formatters.set(zone, found)
  }
  return found
}

// wallClock is the zone's clock reading at the instant ms, written as the
// Unix milliseconds that same reading would be in UTC.
function wallClock(ms, zone) {
  const parts = {}
  for (const { type, value } of formatter(zone).formatToParts(ms)) parts[type] = Number(value)
  return Date.UTC(parts.year, parts.month - 1, parts.day, parts.hour, parts.minute, parts.second)
}

// civilDate is the calendar day the instant ms falls on in zone.
export function civilDate(ms, zone) {
  const at = new Date(wallClock(ms, zone))
  return { year: at.getUTCFullYear(), month: at.getUTCMonth() + 1, day: at.getUTCDate() }
}

// zoneDayStart is Unix milliseconds at the first instant of the calendar day
// year-month-day in zone. An overflowing day or month rolls over as Date.UTC
// does (day 0 is the day before the 1st), so callers can add days to a date.
//
// A day's midnight happens at one of the two offsets the zone has around it,
// so those are the only candidates. If the clock reads midnight at one, that
// is the start (the earliest, if a fall-back makes it read midnight twice).
// If neither does, the zone springs forward over midnight and the day opens at
// the jump.
export function zoneDayStart(year, month, day, zone) {
  const target = Date.UTC(year, month - 1, day)
  const offsetAt = ms => wallClock(ms, zone) - Math.floor(ms / 1000) * 1000
  const candidates = [...new Set([offsetAt(target - msPerDay), offsetAt(target + msPerDay)])].map(offset => target - offset).sort((a, b) => a - b)
  const reads = candidates.filter(ms => wallClock(ms, zone) === target)
  return reads.length > 0 ? reads[0] : candidates.at(-1)
}

// isZone reports whether name is an IANA zone the server accepts as tz: not
// empty, not "Local", not an offset such as -04:00 (which Intl allows), and one
// this browser knows.
export function isZone(name) {
  if (typeof name !== 'string' || name === '' || name === 'Local' || /^[+-]/.test(name)) return false
  try {
    formatter(name)
    return true
  } catch {
    return false
  }
}

// chosenZone is the zone the page reads days in: the Account's, or the
// browser's own until the Account's preferences have loaded and whenever its
// zone is unknown to this browser. This fallback is the client's alone; the
// server never defaults a zone.
export function chosenZone(accountZone) {
  if (isZone(accountZone)) return accountZone
  const browser = Intl.DateTimeFormat().resolvedOptions().timeZone
  return isZone(browser) ? browser : 'UTC'
}
