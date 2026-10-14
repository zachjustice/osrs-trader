import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'

const email = 'account-sign-out-production@example.com'
const password = 'account sign out production password'

async function signIn(page: Page) {
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
}

test('a pending Account confirms sign-out everywhere and can retry an unconfirmed attempt', async ({
  page,
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== 'desktop-1440')
  const otherContext = await browser.newContext({ ignoreHTTPSErrors: true })
  try {
    await page.goto('/register')
    await page.getByLabel('Display name').fill('Sign Out Operator')
    await page.getByLabel('Email address').fill(email)
    await page.getByLabel('Password', { exact: true }).fill(password)
    await page.getByRole('button', { name: 'Create Account' }).click()
    await page.getByRole('link', { name: 'Go to sign in' }).click()
    await signIn(page)
    await expect(
      page.getByRole('heading', { name: 'Verify your email' }),
    ).toBeVisible()
    await page.goto('/account')
    await expect(
      page.getByRole('heading', { name: 'Account', exact: true }),
    ).toBeVisible()

    const other = await otherContext.newPage()
    await other.goto('/login')
    await signIn(other)
    await expect(
      other.getByRole('heading', { name: 'Verify your email' }),
    ).toBeVisible()
    await other.goto('/account')
    await expect(
      other.getByRole('heading', { name: 'Account', exact: true }),
    ).toBeVisible()

    for (const width of [390, 768, 1440]) {
      await page.setViewportSize({ width, height: 900 })
      await page.locator('#sessions summary').click()
      await expect(
        page.getByRole('button', { name: 'Sign out everywhere' }),
      ).toBeVisible()
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= window.innerWidth,
        ),
      ).toBe(true)
      if (width !== 1440) await page.locator('#sessions summary').click()
    }

    await page.getByRole('button', { name: 'Sign out everywhere' }).click()
    const confirmation = page.getByRole('form', {
      name: 'Confirm sign out everywhere',
    })
    await expect(confirmation).toBeFocused()
    await expect(confirmation).toContainText('this browser')
    await expect(confirmation).toContainText('password reset')
    await confirmation.getByRole('button', { name: 'Cancel' }).click()
    await expect(confirmation).toHaveCount(0)
    await page.getByRole('button', { name: 'Sign out everywhere' }).click()

    let refused = false
    await page.route('**/api/me/sign-out-everywhere', async (route) => {
      if (refused) return route.continue()
      refused = true
      await route.fulfill({
        status: 500,
        contentType: 'application/json',
        body: JSON.stringify({
          code: 'internal_error',
          detail: 'could not sign out everywhere',
        }),
      })
    })
    await confirmation
      .getByRole('button', { name: 'Confirm sign out everywhere' })
      .click()
    await expect(confirmation.getByRole('alert')).toContainText(
      'could not confirm sign-out',
    )
    await expect(
      page.getByRole('heading', { name: 'Account', exact: true }),
    ).toBeVisible()
    await other.reload()
    await expect(
      other.getByRole('heading', { name: 'Account', exact: true }),
    ).toBeVisible()

    await confirmation
      .getByRole('button', { name: 'Confirm sign out everywhere' })
      .click()
    await expect(page).toHaveURL(/\/login$/)
    await expect(
      page.getByRole('heading', { name: 'Sign in', exact: true }),
    ).toBeVisible()
    await expect(page.getByText('Sign Out Operator')).toHaveCount(0)
    await page.goBack()
    await expect(
      page.getByRole('heading', { name: 'Sign in', exact: true }),
    ).toBeVisible()
    await expect(page.getByText('Sign Out Operator')).toHaveCount(0)
    await other.reload()
    await expect(
      other.getByRole('heading', { name: 'Sign in', exact: true }),
    ).toBeVisible()
  } finally {
    await otherContext.close()
  }
})
