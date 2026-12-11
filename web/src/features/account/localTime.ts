// Account dates follow the browser's current timezone and locale, never a
// saved preference, so pending Accounts read local times before anything loads.
export function localTime(ms: number) {
  return new Intl.DateTimeFormat(undefined, {
    dateStyle: 'medium',
    timeStyle: 'short',
  }).format(new Date(ms))
}
