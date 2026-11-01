import { afterEach, vi } from 'vitest'
import { cleanup } from '@testing-library/react'
afterEach(cleanup)

window.scrollTo = vi.fn()
HTMLElement.prototype.scrollIntoView = vi.fn()

// jsdom has no media queries. Tests that need reduced motion replace this.
window.matchMedia = (query: string) => ({
  matches: false,
  media: query,
  onchange: null,
  addEventListener: () => {},
  removeEventListener: () => {},
  addListener: () => {},
  removeListener: () => {},
  dispatchEvent: () => false,
})

// jsdom does not implement the native dialog lifecycle; browser journeys
// exercise focus trapping and Escape on the actual platform control.
HTMLDialogElement.prototype.showModal = function () {
  this.open = true
}
HTMLDialogElement.prototype.close = function () {
  this.open = false
}
