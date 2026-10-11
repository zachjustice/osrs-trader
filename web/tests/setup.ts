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
