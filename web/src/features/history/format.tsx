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
