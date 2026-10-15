import type {
  HistoryFilters,
  HistorySnapshot,
} from '../../infrastructure/session'

const whole = new Intl.NumberFormat()
const fraction = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 })

export const amount = (value: number) => whole.format(value)
export const signed = (value: number) =>
  `${value > 0 ? '+' : ''}${whole.format(value)}`
export const fullDate = (ms: number, zone: string) =>
  new Intl.DateTimeFormat(undefined, {
    timeZone: zone,
    dateStyle: 'medium',
    timeStyle: 'short',
  }).format(ms)

// Unit prices are derived from exact matched totals, so a split purchase
// shows an approximate average instead of a rounded fill price.
export const perItem = (total: number, quantity: number) =>
  total % quantity === 0
    ? whole.format(total / quantity)
    : '≈' + fraction.format(total / quantity)

export function duration(ms: number) {
  const minutes = Math.floor(ms / 60_000)
  if (minutes < 1) return 'under a minute'
  const days = Math.floor(minutes / 1440)
  const hours = Math.floor((minutes % 1440) / 60)
  const rest = minutes % 60
  const unit = (n: number, word: string) =>
    n ? `${n} ${word}${n === 1 ? '' : 's'}` : ''
  return (
    days
      ? [unit(days, 'day'), unit(hours, 'hour')]
      : [unit(hours, 'hour'), unit(rest, 'minute')]
  )
    .filter(Boolean)
    .join(' ')
}

export function Profit({ value }: { value: number }) {
  return (
    <span
      className={
        value < 0 ? 'text-danger' : value > 0 ? 'text-teal' : 'text-ink'
      }
    >
      {signed(value)} gp
    </span>
  )
}

export const defaultFilters: HistoryFilters = {
  range: '7d',
  startDate: '',
  endDate: '',
  itemId: null,
  query: '',
}
export const rangeLabels: Record<HistoryFilters['range'], string> = {
  '24h': '24 hours',
  '7d': '7 days',
  '30d': '30 days',
  all: 'All time',
  custom: 'Custom',
}
// localDate is the Account-zone calendar date of ms as YYYY-MM-DD, the form
// custom ranges and native date inputs share.
export function localDate(ms: number, timeZone: string) {
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).formatToParts(ms)
  const part = (type: Intl.DateTimeFormatPartTypes) =>
    parts.find((p) => p.type === type)?.value ?? ''
  return `${part('year')}-${part('month')}-${part('day')}`
}
export function shiftDate(date: string, days: number) {
  return new Date(Date.parse(date) + days * 86_400_000)
    .toISOString()
    .slice(0, 10)
}

// customProblem mirrors the server's custom-range grammar so an unfinished
// choice is explained instead of requested.
export function customProblem(filters: HistoryFilters) {
  if (filters.range !== 'custom') return null
  const shape = /^\d{4}-\d{2}-\d{2}$/
  if (!shape.test(filters.startDate) || !shape.test(filters.endDate))
    return 'Choose a start and end date.'
  if (filters.startDate < '1970-01-01') return 'Choose dates from 1970 onward.'
  if (filters.startDate > filters.endDate)
    return 'The start date must be on or before the end date.'
  const dates =
    (Date.parse(filters.endDate) - Date.parse(filters.startDate)) / 86_400_000 +
    1
  if (dates > 366) return 'Choose at most 366 dates, or use All time.'
  return null
}

export function filtersActive(filters: HistoryFilters) {
  return (
    filters.range !== defaultFilters.range ||
    filters.itemId !== null ||
    filters.query.trim() !== ''
  )
}

const intervalNames: Record<HistorySnapshot['bucket_interval'], string> = {
  hour: 'hour',
  calendar_day: 'day',
  calendar_week: 'week',
  calendar_month: 'month',
  calendar_year: 'year',
}
export const intervalName = (interval: HistorySnapshot['bucket_interval']) =>
  intervalNames[interval]

export function bucketLabel(
  bucket: HistorySnapshot['buckets'][number],
  interval: HistorySnapshot['bucket_interval'],
  timeZone: string,
) {
  const format = (options: Intl.DateTimeFormatOptions, ms: number) =>
    new Intl.DateTimeFormat(undefined, { timeZone, ...options }).format(ms)
  switch (interval) {
    case 'hour':
      return `Through ${format({ month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' }, bucket.end_ms)}`
    case 'calendar_week':
      return `Week of ${format({ dateStyle: 'medium' }, bucket.start_ms)}`
    case 'calendar_month':
      return format({ month: 'long', year: 'numeric' }, bucket.start_ms)
    case 'calendar_year':
      return format({ year: 'numeric' }, bucket.start_ms)
    default:
      return format({ dateStyle: 'medium' }, bucket.start_ms)
  }
}
