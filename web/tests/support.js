import { readFileSync } from 'node:fs'
import { test as base, expect } from '@playwright/test'

// Every file under fixtures/ holds live server responses, recorded by a Go
// e2e journey and held to the server by that same test (see
// e2e/page_fixtures_test.go). Regenerate one there with -update; never edit
// it by hand. A test may derive a broken variant from a recorded response to
// show how the client rejects it, but never invents a server response.
export function loadFixtures(name) {
  return JSON.parse(readFileSync(new URL(`./fixtures/${name}.json`, import.meta.url), 'utf8'))
}

// fulfill answers route with one recorded response, with any headers it
// recorded.
export function fulfill(route, { status, headers, body }) {
  if (body === null) return route.fulfill({ status, headers })
  return route.fulfill({ status, headers, contentType: 'application/json', body: JSON.stringify(body) })
}

// held returns a route handler that waits for release() before answering, so
// a test can look at the page while a response is still outstanding.
export function held(fixture) {
  let release
  const released = new Promise(resolve => { release = resolve })
  let arrived
  const reached = new Promise(resolve => { arrived = resolve })
  return { reached, release: () => release(), handle: async route => { arrived(route.request()); await released; return fulfill(route, fixture) } }
}

// test records every request a page sends to the API and, after each test,
// holds all of them to the client's transport contract: no request carries
// an Authorization header, and every mutation carries X-CSRF-Token.
export const test = base.extend({
  apiRequests: [async ({ page }, use) => {
    const requests = []
    page.on('request', request => { if (new URL(request.url()).pathname.startsWith('/api/')) requests.push(request) })
    await use(requests)
    for (const request of requests) {
      const headers = await request.allHeaders()
      expect(headers.authorization, `${request.method()} ${request.url()} carries Authorization`).toBeUndefined()
      if (!['GET', 'HEAD'].includes(request.method()) && request.resourceType() !== 'document') {
        expect(headers['x-csrf-token'], `${request.method()} ${request.url()} has no CSRF token`).toBeTruthy()
      }
    }
  }, { auto: true }],
})

export { expect }

// paths lists the API paths the page requested, in order.
export const paths = requests => requests.map(request => new URL(request.url()).pathname)
