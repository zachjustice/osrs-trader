import { useDisplay } from './display.js'

// Time shows one personal timestamp in the Account's selected timezone
// (display.js). Its machine-readable datetime stays the exact instant; only
// the text follows the timezone, which it names. A saved zone this browser
// does not know falls back to the browser's own rather than failing the page.
export default function Time({ ms, timeStyle = 'long' }) {
  const { timezone } = useDisplay()
  const date = new Date(ms)
  const options = { dateStyle: 'medium', timeStyle }
  let text
  try {
    text = date.toLocaleString(undefined, { ...options, timeZone: timezone })
  } catch {
    text = date.toLocaleString(undefined, options)
  }
  return <time dateTime={date.toISOString()}>{text}</time>
}
