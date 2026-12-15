import { test as base, expect } from '@playwright/test'
import type { Page, Route } from '@playwright/test'
import { getFixture, sessionFixtures, authorizationFixtures } from './fixtures'
import type { Fixture } from './fixtures'

export function fulfill(route: Route, fixture: Fixture) {
  return route.fulfill({
    status: fixture.status,
    headers: fixture.headers ?? {},
    ...(fixture.body === null
      ? {}
      : {
          contentType: 'application/json',
          body: JSON.stringify(fixture.body),
        }),
  })
}
export async function mockAccount(
  page: Page,
  initial: 'anonymous' | 'verified' | 'pending' = 'anonymous',
) {
  const state = {
    identity: initial,
    login: 'login',
    failIdentity: false,
    loginCount: 0,
  }
  // Include new documents and popups. A test's page routes can still
  // override individual endpoints for that page.
  await page.context().route('**/api/**', (route) => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/auth/csrf')
      return fulfill(route, getFixture(sessionFixtures, 'csrf'))
    if (path === '/api/auth/login') {
      state.loginCount++
      if (state.login === 'login') state.identity = 'verified'
      if (state.login === 'login_pending') state.identity = 'pending'
      return fulfill(route, getFixture(sessionFixtures, state.login))
    }
    if (path === '/api/auth/logout') {
      state.identity = 'anonymous'
      return fulfill(route, getFixture(sessionFixtures, 'logout'))
    }
    if (path === '/api/me') {
      if (state.failIdentity)
        return route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: '{}',
        })
      return fulfill(
        route,
        getFixture(
          sessionFixtures,
          state.identity === 'anonymous'
            ? 'me_anonymous'
            : state.identity === 'pending'
              ? 'me_pending'
              : 'me',
        ),
      )
    }
    if (path === '/api/auth/authorize/preview')
      return fulfill(route, getFixture(authorizationFixtures, 'preview'))
    return route.abort()
  })
  return state
}
export async function signIn(page: Page) {
  await page.getByLabel('Email address').fill('ledger@example.com')
  await page
    .getByLabel('Password', { exact: true })
    .fill('a long enough password')
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
}
export const test = base.extend<{ requestContract: undefined }>({
  requestContract: [
    async ({ page }, use) => {
      const requests: Promise<{
        path: string
        method: string
        headers: Record<string, string>
        document: boolean
      }>[] = []
      page.on('request', (request) => {
        const path = new URL(request.url()).pathname
        if (path.startsWith('/api/'))
          requests.push(
            request.allHeaders().then((headers) => ({
              path,
              method: request.method(),
              headers,
              document: request.isNavigationRequest(),
            })),
          )
      })
      await use(undefined)
      for (const request of await Promise.all(requests)) {
        expect(request.headers.authorization).toBeUndefined()
        // Failure reports carry no credential of any kind (ADR 0014).
        if (request.path === '/api/client-errors') {
          expect(request.headers.cookie).toBeUndefined()
          expect(request.headers.referer).toBeUndefined()
          expect(request.headers['x-csrf-token']).toBeUndefined()
        } else if (request.method !== 'GET' && !request.document)
          expect(request.headers['x-csrf-token']).toBeTruthy()
      }
    },
    { auto: true },
  ],
})
export { expect }
