import { go } from './router.js'

// Link is an anchor that navigates within the app. A modified or non-primary
// click keeps the browser's own behavior (a new tab, a download, ...).
export default function Link({ to, onClick, ...props }) {
  return <a href={to} {...props} onClick={event => {
    onClick?.(event)
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    event.preventDefault()
    go(to)
  }} />
}
