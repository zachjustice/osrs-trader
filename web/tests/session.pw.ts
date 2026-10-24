import { test, expect, mockAccount, signIn, fulfill } from './browser'
import { authorizationFixtures, getFixture, sessionFixtures } from './fixtures'

test('holds submissions without allowing duplicate credentials or storing them', async ({
  page,
}) => {
  const server = await mockAccount(page)
  let release: () => void = () => {}
  const held = new Promise<void>((resolve) => {
    release = resolve
  })
  let posts = 0
  await page.route('**/api/auth/login', async (route) => {
    posts++
    await held
    server.identity = 'verified'
    await fulfill(route, getFixture(sessionFixtures, 'login'))
  })
  await page.goto('/login?return_to=%2Faccount')
  await signIn(page)
  await expect(page.getByRole('button', { name: 'Signing in…' })).toBeDisabled()
  await page.getByLabel('Password', { exact: true }).press('Enter')
  await expect.poll(() => posts).toBe(1)
  const storage = await page.evaluate(() => {
    const state: unknown = history.state
    return JSON.stringify({
      local: { ...localStorage },
      session: { ...sessionStorage },
      url: location.href,
      state,
    })
  })
  expect(storage).not.toContain('a long enough password')
  expect(storage).not.toContain('ledger@example.com')
  release()
  await expect(
    page.getByRole('heading', { name: 'Account', exact: true }),
  ).toBeVisible()
})

test('retires a revoked identity on navigation and permits a different Account', async ({
  page,
}) => {
  const server = await mockAccount(page, 'verified')
  await page.goto('/account')
  await expect(
    page.getByRole('heading', { name: 'Account', exact: true }),
  ).toBeVisible()
  server.identity = 'anonymous'
  await page.getByRole('link', { name: 'Analytics', exact: true }).click()
  await expect(
    page.getByRole('heading', { name: 'Sign in', exact: true }),
  ).toBeVisible()
  server.login = 'login_pending'
  await signIn(page)
  await expect(
    page.getByRole('heading', { name: 'Verify your email' }),
  ).toBeVisible()
  expect(await page.locator('body').textContent()).not.toContain('Ledger')
})

test('preview eligibility change re-resolves a signed-in pending Account', async ({
  page,
}) => {
  const server = await mockAccount(page, 'verified')
  await page.route('**/api/auth/authorize/preview?*', (route) => {
    server.identity = 'pending'
    return fulfill(route, getFixture(authorizationFixtures, 'preview_pending'))
  })
  await page.goto('/authorize?request_id=opaque-request-281')
  await expect(
    page.getByRole('heading', { name: 'Verify your email' }),
  ).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Sign in' })).toHaveCount(0)
  await page.getByRole('link', { name: 'Go to Account' }).click()
  await expect(page.getByRole('heading', { name: 'Account' })).toBeVisible()
})

test('rendering failures show a safe recovery view and reload succeeds', async ({
  page,
}) => {
  await mockAccount(page)
  const signInModule = /\/src\/features\/sign-in\/SignIn\.tsx(?:\?.*)?$/
  await page.route(signInModule, (route) =>
    route.fulfill({
      contentType: 'application/javascript',
      body: 'export function SignIn() { throw new Error("private-render-record-281") }',
    }),
  )
  await page.goto('/login')
  await expect(
    page.getByRole('heading', { name: 'Let’s try that again' }),
  ).toBeVisible()
  await expect(page.locator('body')).not.toContainText(
    'private-render-record-281',
  )
  await page.unroute(signInModule)
  await page.getByRole('button', { name: 'Reload page' }).click()
  await expect(
    page.getByRole('heading', { name: 'Sign in', exact: true }),
  ).toBeVisible()
})
