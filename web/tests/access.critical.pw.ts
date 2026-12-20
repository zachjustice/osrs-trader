import AxeBuilder from '@axe-core/playwright'
import type { Page } from '@playwright/test'
import { test, expect, fulfill, mockAccount, signIn } from './browser'
import { authorizationFixtures, getFixture, recoveryFixtures } from './fixtures'
import type { Fixture } from './fixtures'

const token = 'ZW1haWxlZC1saW5rLXRva2VuLWZvci1pc3N1ZS0yNzQtdGVzdHM'
async function answer(page: Page, path: string, fixture: Fixture) {
  const bodies: unknown[] = []
  await page.route('**' + path, (route) => {
    bodies.push(route.request().postDataJSON())
    return fulfill(route, fixture)
  })
  return bodies
}
async function accessible(page: Page) {
  expect(
    (
      await new AxeBuilder({ page })
        .withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'])
        .analyze()
    ).violations,
  ).toEqual([])
  for (const scale of ['200%', '100%']) {
    await page.addStyleTag({ content: `html { font-size: ${scale} }` })
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true)
  }
}

test('a Plugin request started before an Account survives registration and verification', async ({
  page,
}) => {
  await mockAccount(page)
  await answer(
    page,
    '/api/auth/register',
    getFixture(authorizationFixtures, 'register'),
  )
  const verified = await answer(
    page,
    '/api/auth/email/verify',
    getFixture(authorizationFixtures, 'verify'),
  )
  await page.goto(
    '/login?return_to=%2Fauthorize%3Frequest_id%3Dopaque-request-281',
  )
  await expect(page.getByText('CONNECT RUNELITE')).toBeVisible()
  await page.getByRole('link', { name: 'Create an Account' }).click()
  await page.getByLabel('Display name').fill('New Operator')
  await page.getByLabel('Email address').fill('new@example.com')
  await page
    .getByLabel('Password', { exact: true })
    .fill('a password long enough')
  await page.getByLabel('Password', { exact: true }).press('Enter')
  await expect(
    page.getByRole('heading', { name: 'Check your email' }),
  ).toBeVisible()
  await expect(page.getByRole('status')).toBeFocused()
  await expect(page.getByLabel('Password', { exact: true })).toHaveCount(0)

  await page.goto('/verify-email#' + token)
  await expect(page).toHaveURL(/\/verify-email$/)
  expect(
    await page.evaluate(() => JSON.stringify(history.state)),
  ).not.toContain(token)
  await accessible(page)
  const activation = page.getByLabel('New password', { exact: true })
  await expect(activation).toHaveValue('')
  await activation.press('Enter')
  await expect(page.getByRole('alert')).toBeFocused()
  expect(verified).toEqual([])
  await activation.fill('a new mailbox owner password')
  await page.getByRole('button', { name: 'Verify email' }).click()
  await expect(
    page.getByRole('heading', { name: 'Email verified' }),
  ).toBeVisible()
  expect(verified).toEqual([
    { token, new_password: 'a new mailbox owner password' },
  ])
  await page.getByRole('link', { name: 'Continue to sign in' }).click()
  await Promise.all([
    page.waitForRequest(
      (request) =>
        request.isNavigationRequest() &&
        new URL(request.url()).pathname === '/authorize',
    ),
    signIn(page),
  ])
  await expect(
    page.getByRole('heading', { name: 'Connect RuneLite' }),
  ).toBeVisible()
})

test('password recovery announces errors where the keyboard is and ends the Browser session', async ({
  page,
}) => {
  const server = await mockAccount(page, 'verified')
  const requested = await answer(
    page,
    '/api/auth/password/reset-request',
    getFixture(recoveryFixtures, 'reset_request'),
  )
  await page.route('**/api/auth/password/reset', (route) => {
    server.identity = 'anonymous'
    return fulfill(route, getFixture(recoveryFixtures, 'reset'))
  })
  await page.goto('/forgot-password')
  await page.getByLabel('Email address').press('Enter')
  await expect(page.getByRole('alert')).toBeFocused()
  await expect(page.getByRole('alert')).toHaveText(
    'Enter a valid email address.',
  )
  await page.getByLabel('Email address').fill('ledger@example.com')
  await page.getByRole('button', { name: 'Send reset link' }).click()
  await expect(page.getByRole('status')).toContainText(
    'If that email is registered and eligible',
  )
  expect(requested).toEqual([{ email: 'ledger@example.com' }])
  await accessible(page)

  await page.goto('/reset-password#' + token)
  await expect(page).toHaveURL(/\/reset-password$/)
  await page.getByLabel('New password', { exact: true }).fill('too short')
  await page.getByLabel('New password', { exact: true }).press('Enter')
  await expect(page.getByRole('alert')).toBeFocused()
  await accessible(page)
  await page
    .getByLabel('New password', { exact: true })
    .fill('a password long enough')
  await page.getByRole('button', { name: 'Change password' }).click()
  await expect(
    page.getByRole('heading', { name: 'Password changed' }),
  ).toBeVisible()
  const nav = page.getByRole('navigation', { name: 'Main navigation' })
  await expect(nav.getByRole('link', { name: 'Sign in' })).toBeVisible()
  await expect(nav.getByRole('link', { name: 'Analytics' })).toHaveCount(0)
})

test('retired reactivation links and unknown addresses explain where to go', async ({
  page,
}) => {
  await mockAccount(page)
  await page.goto('/reactivate#' + token)
  await expect(page).toHaveURL(/\/reactivate$/)
  await expect(
    page.getByRole('heading', {
      name: 'Reactivation links are no longer used',
    }),
  ).toBeVisible()
  await accessible(page)
  await page.goto('/history/missing')
  await expect(
    page.getByRole('heading', { name: 'Page not found' }),
  ).toBeVisible()
  await expect(
    page
      .getByRole('navigation', { name: 'Suggested pages' })
      .getByRole('link', { name: 'Sign in' }),
  ).toBeVisible()
  await accessible(page)
})
