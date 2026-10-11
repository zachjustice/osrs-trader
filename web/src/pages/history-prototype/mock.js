import { civilDate, zoneDayStart } from '../../zone.js'

export const zone = 'America/New_York'
export const now = Date.parse('2026-10-10T16:00:00Z')
export const number = value => new Intl.NumberFormat('en-US').format(value)
export const signed = value => `${value > 0 ? '+' : value < 0 ? '−' : ''}${number(Math.abs(value))}`
export const compact = value => new Intl.NumberFormat('en-US', { notation: 'compact', maximumFractionDigits: 1 }).format(value)
export const date = (value, options = {}) => new Intl.DateTimeFormat('en-US', { timeZone: zone, month: 'short', day: 'numeric', ...options }).format(value)
export const items = [
  { id: 12934, name: "Zulrah's scales", buy: 218, sell: 232, qty: 12000 },
  { id: 2440, name: 'Super strength(4)', buy: 4920, sell: 5310, qty: 400 },
  { id: 560, name: 'Death rune', buy: 181, sell: 194, qty: 18000 },
  { id: 11133, name: 'Regen bracelet', buy: 2450000, sell: 2540000, qty: 8 },
  { id: 4151, name: 'Abyssal whip', buy: 1380000, sell: 1435000, qty: 12 },
  { id: 1515, name: 'Yew logs', buy: 264, sell: 283, qty: 11000 },
]

// Frozen sample sells keep all three layouts comparable, even across reloads.
export const flips = Array.from({ length: 108 }, (_, i) => {
  const item = items[i % items.length]
  const qty = Math.round(item.qty * (0.5 + (i % 5) / 4))
  const sell = item.sell + (i % 3) * Math.max(1, Math.floor(item.sell * .001))
  const taxPerUnit = Math.floor(sell * .02)
  const buy = i % 13 === 0 || (i >= 8 && i <= 12) ? sell : i % 17 === 0 ? sell - taxPerUnit : item.buy
  const cost = buy * qty
  const gross = sell * qty
  const tax = taxPerUnit * qty
  const completed = now - (i < 30 ? i * 5 : 150 + (i - 30) * 11) * 3600000 - 1800000
  return { ...item, id: `mock-${i}`, itemId: item.id, qty, buy, sell, cost, gross, tax,
    net: gross - tax, profit: gross - tax - cost, completed,
    sold: i % 11 === 0 ? qty + Math.ceil(qty * .2) : qty,
    holding: i % 9 === 0 ? null : 35 + (i * 43) % 2300,
    lots: i % 4 === 0 ? 3 : 1,
  }
})

export function bounds(range, start, end) {
  const today = civilDate(now, zone)
  const midnight = offset => zoneDayStart(today.year, today.month, today.day + offset, zone)
  if (range === '24h') return [now - 86400000, now]
  if (range === 'all') return [flips.at(-1).completed - 3600000, now]
  if (range === 'custom') {
    if (!/^\d{4}-\d{2}-\d{2}$/.test(start) || !/^\d{4}-\d{2}-\d{2}$/.test(end)) return [NaN, NaN]
    const from = start.split('-').map(Number)
    const to = end.split('-').map(Number)
    return [zoneDayStart(...from, zone), Math.min(now, zoneDayStart(to[0], to[1], to[2] + 1, zone))]
  }
  return [midnight(range === '30d' ? -29 : -6), now]
}

export function series(rows, from, to, hourly = false) {
  const points = [{ at: from, profit: 0, delta: 0, count: 0 }]
  let cursor = from
  let profit = 0
  while (cursor < to) {
    const day = civilDate(cursor, zone)
    const end = Math.min(to, hourly ? cursor + 3600000 : zoneDayStart(day.year, day.month, day.day + 1, zone))
    const included = rows.filter(row => row.completed >= cursor && row.completed < end)
    const delta = included.reduce((sum, row) => sum + row.profit, 0)
    profit += delta
    points.push({ at: end, start: cursor, profit, delta, count: included.length })
    cursor = end
  }
  return points
}
