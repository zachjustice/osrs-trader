import type { Page, Request, Route } from '@playwright/test'
import { test, expect, mockAccount, signIn } from './browser'

// Synthetic values placed everywhere a hosted SDK would look by default:
// form fields, the URL, cookies, storage, history state, the console and
// the exception message itself.
const canary = {
  password: 'canary-password-282',
  email: 'canary-282@example.com',
  handle: 'canary-handle-282',
  cookie: 'canary-cookie-282',
  storage: 'canary-storage-282',
  console: 'canary-console-282',
  message: 'canary-message-282',
  history: 'canary-history-282',
}
const signInModule = /\/src\/features\/sign-in\/SignIn\.tsx(?:\?.*)?$/

type Captured = { body: string; headers: Record<string, string> }
async function captureReports(page: Page) {
  const reports: Captured[] = []
  await page.route('**/api/client-errors', async (route) => {
    reports.push({
      body: route.request().postData() ?? '',
      headers: await route.request().allHeaders(),
    })
    await route.fulfill({ status: 202 })
  })
  return reports
}
async function plantCanaries(page: Page) {
  await page.context().addCookies([
    {
      name: 'flip_session',
      value: canary.cookie,
      url: 'http://127.0.0.1:5174',
    },
  ])
  await page.addInitScript((values) => {
    localStorage.setItem('flip.canary', values.storage)
    sessionStorage.setItem('flip.canary', values.storage)
    history.replaceState({ investigation: values.history }, '')
  }, canary)
  // A hosted SDK's console integration would forward page output.
  await page.addInitScript({
    content: `console.info(${JSON.stringify(canary.console)})`,
  })
}
function expectNoCanary(reports: Captured[]) {
  const everything = JSON.stringify(reports)
  for (const value of Object.values(canary))
    expect(everything).not.toContain(value)
  expect(everything).not.toContain('request_id')
  expect(everything).not.toContain('return_to')
}
function rejectInPage(page: Page, message: string) {
  return page.evaluate((text) => {
    const unhandled = Promise.reject(new Error(text))
    return typeof unhandled
  }, message)
}

test('rendering failures are reported without Account, credential or History data', async ({
  page,
}) => {
  await mockAccount(page)
  await plantCanaries(page)
  const reports = await captureReports(page)
  await page.route(signInModule, (route) =>
    route.fulfill({
      contentType: 'application/javascript',
      body: `export function SignIn() { throw new Error(${JSON.stringify(canary.message)}) }`,
    }),
  )
  await page.goto(
    '/login?return_to=' + encodeURIComponent('/history?item=' + canary.history),
  )
  await expect(
    page.getByRole('heading', { name: 'Let’s try that again' }),
  ).toBeVisible()
  await expect.poll(() => reports.length).toBe(1)
  expect(JSON.parse(reports[0]?.body ?? '')).toEqual({
    kind: 'render',
    route: '/login',
    type: 'Error',
    frames: [],
  })
  expectNoCanary(reports)

  await page.unroute(signInModule)
  await page.getByRole('button', { name: 'Reload page' }).click()
  await expect(
    page.getByRole('heading', { name: 'Sign in', exact: true }),
  ).toBeVisible()
})

test('asynchronous failures are reported with the route definition only', async ({
  page,
}) => {
  await mockAccount(page, 'verified')
  await plantCanaries(page)
  const reports = await captureReports(page)
  await page.goto('/authorize?request_id=' + canary.handle)
  await expect(page.getByRole('heading').first()).toBeVisible()

  await rejectInPage(page, canary.message)
  await page.evaluate((text) => {
    setTimeout(() => {
      throw new TypeError(text)
    })
  }, canary.message)
  await expect.poll(() => reports.length).toBe(2)
  expect(reports.map((report): unknown => JSON.parse(report.body))).toEqual([
    {
      kind: 'unhandled-rejection',
      route: '/authorize',
      type: 'Error',
      frames: [],
    },
    { kind: 'uncaught', route: '/authorize', type: 'TypeError', frames: [] },
  ])
  expectNoCanary(reports)
})

test('a page outside the route map reports as unmatched, and not-found is not a failure', async ({
  page,
}) => {
  await mockAccount(page)
  const reports = await captureReports(page)
  await page.goto('/' + canary.history + '?q=' + canary.handle)
  await expect(
    page.getByRole('heading', { name: 'Page not found' }),
  ).toBeVisible()
  await rejectInPage(page, canary.message)
  await expect.poll(() => reports.length).toBe(1)
  expect(JSON.parse(reports[0]?.body ?? '')).toMatchObject({
    kind: 'unhandled-rejection',
    route: 'unmatched',
  })
  expectNoCanary(reports)
})

for (const outage of ['refused', 'failing', 'hung'] as const) {
  test(`a ${outage} reporting relay leaves submissions, navigation and recovery usable`, async ({
    page,
  }) => {
    await mockAccount(page)
    const held: Route[] = []
    const attempts: Request[] = []
    await page.route('**/api/client-errors', (route) => {
      attempts.push(route.request())
      if (outage === 'refused') return route.abort('connectionrefused')
      if (outage === 'failing')
        return route.fulfill({ status: 503, body: 'provider unavailable' })
      held.push(route)
      return Promise.resolve()
    })

    await page.goto('/login')
    await rejectInPage(page, canary.message)
    await expect.poll(() => attempts.length).toBe(1)
    await signIn(page)
    await expect(
      page.getByRole('heading', { name: 'Analytics', exact: true }),
    ).toBeVisible()
    await page.getByRole('link', { name: 'Account', exact: true }).click()
    await expect(
      page.getByRole('heading', { name: 'Account', exact: true }),
    ).toBeVisible()

    await page.route(signInModule, (route) =>
      route.fulfill({
        contentType: 'application/javascript',
        body: 'export function SignIn() { throw new Error("render failure") }',
      }),
    )
    await page.goto('/login')
    await expect(
      page.getByRole('heading', { name: 'Let’s try that again' }),
    ).toBeVisible()
    await page.getByRole('button', { name: 'Try again' }).click()
    await expect(
      page.getByRole('heading', { name: 'Let’s try that again' }),
    ).toBeVisible()
    await page.unroute(signInModule)
    await page.getByRole('button', { name: 'Reload page' }).click()
    await expect(page.getByRole('heading').first()).toBeVisible()
    await expect(
      page.getByRole('heading', { name: 'Let’s try that again' }),
    ).toHaveCount(0)
    await Promise.all(held.map((route) => route.abort().catch(() => {})))
  })
}
