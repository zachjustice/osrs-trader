import AxeBuilder from '@axe-core/playwright'
import { test, expect, fulfill, mockAccount, signIn } from './browser'
import { redirectServer } from './redirect-server'
import { authorizationFixtures, getFixture } from './fixtures'

test('sign-in resolves identity and supports navigation, Back and sign-out', async ({
  page,
}) => {
  await mockAccount(page)
  await page.goto('/login')
  await signIn(page)
  await expect(page.getByRole('heading', { name: 'Analytics' })).toBeVisible()
  await page
    .getByRole('navigation')
    .getByRole('link', { name: 'Account' })
    .click()
  await expect(
    page.getByRole('heading', { name: 'Account', exact: true }),
  ).toBeVisible()
  await page.goBack()
  await expect(page.getByRole('heading', { name: 'Analytics' })).toBeVisible()
  await page.getByRole('button', { name: 'Sign out' }).click()
  await expect(
    page.getByRole('heading', { name: 'Sign in', exact: true }),
  ).toBeVisible()
})

test('validates with keyboard, clears passwords after failure and passes accessibility checks', async ({
  page,
}) => {
  const server = await mockAccount(page)
  server.login = 'login_invalid'
  await page.goto('/login')
  await page.getByLabel('Email address').focus()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('alert')).toBeFocused()
  await page.getByLabel('Email address').fill('ledger@example.com')
  await page.getByLabel('Password', { exact: true }).fill('incorrect password')
  await page.getByLabel('Password', { exact: true }).press('Enter')
  await expect(page.getByRole('alert')).toHaveText(
    'Incorrect email or password.',
  )
  await expect(page.getByRole('alert')).toBeFocused()
  await expect(page.getByLabel('Email address')).toHaveValue(
    'ledger@example.com',
  )
  await expect(page.getByLabel('Password', { exact: true })).toHaveValue('')
  expect(
    (
      await new AxeBuilder({ page })
        .withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'])
        .analyze()
    ).violations,
  ).toEqual([])
  await page.addStyleTag({ content: 'html { font-size: 200% }' })
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true)
})

test('pending Accounts can open Account while History remains restricted', async ({
  page,
}) => {
  const server = await mockAccount(page)
  server.login = 'login_pending'
  await page.goto('/login?return_to=%2Fhistory')
  await signIn(page)
  await expect(
    page.getByRole('heading', { name: 'Verify your email' }),
  ).toBeVisible()
  await page
    .getByRole('navigation')
    .getByRole('link', { name: 'Account' })
    .click()
  await expect(
    page.getByRole('heading', { name: 'Account', exact: true }),
  ).toBeVisible()
})

test('unsafe returns fall back safely and are not carried into supporting journeys', async ({
  page,
}) => {
  await mockAccount(page)
  await page.goto('/register?return_to=%2F%2Fattacker.example')
  await expect(
    page.getByRole('main').getByRole('link', { name: 'Sign in' }),
  ).toHaveAttribute('href', '/login')
  await page.goto('/login?return_to=%2F%2Fattacker.example')
  await expect(
    page.getByRole('link', { name: 'Forgot your password?' }),
  ).toHaveAttribute('href', '/forgot-password')
  await signIn(page)
  await expect(page).toHaveURL(/\/history$/)
  await page.goto('/no-such-page')
  await expect(
    page.getByRole('heading', { name: 'Page not found' }),
  ).toBeVisible()
})

test('server return to an old identity page survives sign-in at its Account section', async ({
  page,
}) => {
  await mockAccount(page)
  await page.goto('/login?return_to=%2Faccount%2Fidentity')
  await signIn(page)
  await expect(page).toHaveURL(/\/account#profile$/)
  await expect(page.getByRole('heading', { name: 'Account' })).toBeVisible()
})

for (const { decision, accepted } of [
  { decision: 'approve', accepted: false },
  { decision: 'deny', accepted: true },
] as const) {
  test(`a ${accepted ? 'successful' : 'failed'} native ${decision} decision chooses the next sign-in destination`, async ({
    page,
  }) => {
    await mockAccount(page, 'verified')
    let decided = false
    await page.route('**/api/auth/authorize/preview?*', (route) =>
      fulfill(
        route,
        getFixture(
          authorizationFixtures,
          decided ? 'preview_unavailable' : 'preview',
        ),
      ),
    )
    await page.route('**/api/auth/authorize/' + decision, async (route) => {
      if (accepted) {
        decided = true
        await route.fulfill({
          status: 200,
          contentType: 'text/plain',
          body: 'Decision accepted',
        })
      } else {
        await route.fulfill({
          status: 503,
          contentType: 'text/plain',
          body: 'Decision failed',
        })
      }
    })
    await page.goto('/authorize?request_id=opaque-281')
    await expect(
      page.getByRole('button', {
        name: accepted ? 'Deny connection' : 'Approve connection',
      }),
    ).toBeEnabled()
    await page
      .getByRole('button', {
        name: accepted ? 'Deny connection' : 'Approve connection',
      })
      .click()
    await expect(
      page.getByText(accepted ? 'Decision accepted' : 'Decision failed'),
    ).toBeVisible()
    await page.goto('/login')
    expect(
      await page.evaluate(() =>
        localStorage.getItem('flip.authorizationRequests'),
      ),
    ).toContain('opaque-281')
    await signIn(page)
    if (accepted) {
      await expect(page).toHaveURL(/\/history$/)
      expect(
        await page.evaluate(() =>
          localStorage.getItem('flip.authorizationRequests'),
        ),
      ).toContain('"status":"settled"')
    } else {
      await expect(page).toHaveURL(/\/authorize\?request_id=opaque-281$/)
      await expect(
        page.getByRole('heading', { name: 'Connect RuneLite' }),
      ).toBeVisible()
    }
  })
}

for (const { decision, pending, newTab } of [
  { decision: 'approve', pending: false, newTab: false },
  { decision: 'deny', pending: false, newTab: false },
  { decision: 'approve', pending: true, newTab: false },
  { decision: 'approve', pending: false, newTab: true },
] as const) {
  test(
    'Plugin ' +
      decision +
      ' crosses the document boundary and retains native CSRF' +
      (pending ? ' after email verification' : '') +
      (newTab ? ' after opening another tab' : ''),
    async ({ page }) => {
      const server = await mockAccount(page)
      if (pending) server.login = 'login_pending'
      await page.addInitScript(() => {
        localStorage.setItem(
          'flip.authorizationRequests',
          JSON.stringify([
            { handle: 'opaque-request-281', started: Date.now() },
          ]),
        )
      })
      await page.goto('/login?return_to=%2Faccount')
      const document = page.waitForRequest(
        (request) =>
          request.isNavigationRequest() &&
          new URL(request.url()).pathname === '/authorize',
      )
      await signIn(page)
      await document
      if (pending) {
        await expect(
          page.getByRole('heading', { name: 'Verify your email' }),
        ).toBeVisible()
        await page.clock.install()
        await page.clock.fastForward(31_000)
        server.identity = 'verified'
        await page.evaluate(() => window.dispatchEvent(new Event('focus')))
      }
      await expect(
        page.getByRole('heading', { name: 'Connect RuneLite' }),
      ).toBeVisible()
      if (newTab) {
        const account = page.getByRole('link', { name: 'Account', exact: true })
        await account.evaluate((link) => link.setAttribute('target', '_blank'))
        const opened = page.waitForEvent('popup')
        await account.click()
        await (await opened).close()
      }
      expect(
        await page.locator('meta[name=referrer]').getAttribute('content'),
      ).toBe('same-origin')
      let form: URLSearchParams | undefined
      let origin: string | undefined
      const responder = await redirectServer(
        getFixture(authorizationFixtures, decision),
      )
      try {
        await page.route('**/api/auth/authorize/' + decision, (route) => {
          form = new URLSearchParams(route.request().postData() ?? '')
          origin = route.request().headers().origin
          return route.continue({ url: responder.url })
        })
        const callback = page.waitForRequest(
          (request) =>
            request.isNavigationRequest() &&
            request.url().startsWith('http://127.0.0.1:49152/callback?'),
        )
        await page
          .getByRole('button', {
            name:
              decision === 'approve' ? 'Approve connection' : 'Deny connection',
          })
          .click()
        const redirected = await callback
        expect(redirected.url()).toContain(
          decision === 'approve' ? 'code=fixture-code' : 'error=access_denied',
        )
        expect(form?.get('request_id')).toBe('opaque-request-281')
        expect(form?.get('review')).toBe('fixture-review')
        expect(form?.get('gorilla.csrf.Token')).toBe('fixture-csrf-token')
        expect(origin).toBe('http://127.0.0.1:5174')
      } finally {
        await responder.close()
      }
    },
  )
}

test('recovers safely when identity cannot be decoded', async ({ page }) => {
  const server = await mockAccount(page)
  server.failIdentity = true
  await page.goto('/login')
  await expect(
    page.getByRole('heading', { name: 'Let’s try that again' }),
  ).toBeVisible()
  await expect(page.locator('body')).not.toContainText('ZodError')
  await expect(page.getByRole('alert')).toBeFocused()
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([])
  server.failIdentity = false
  await page.getByRole('button', { name: 'Try again' }).click()
  await expect(
    page.getByRole('heading', { name: 'Sign in', exact: true }),
  ).toBeVisible()
})
