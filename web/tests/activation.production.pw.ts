import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'
import { activateAndSignIn, mailedLink, registerPending } from './qa'

const email = 'activation-production@example.com'
const initial = 'first pending registration password'
const repeated = 'second pending registration password'
const chosen = 'password chosen by the mailbox owner'

async function signIn(page: Page, password: string) {
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
}

test('only the mailbox owner gets verified access after repeated registration', async ({
  page,
  browser,
}) => {
  test.setTimeout(90_000)
  await registerPending(page, email, initial, 'Inline Operator')
  const firstLink = await mailedLink(email, 'Verify your email address')
  const owner = await browser.newPage()
  try {
    await registerPending(owner, email, repeated, 'Mailbox Owner')
    const freshLink = await mailedLink(
      email,
      'Verify your email address',
      firstLink,
    )
    await owner.getByRole('link', { name: 'Go to sign in' }).click()
    await signIn(owner, repeated)
    await expect(owner.getByRole('alert')).toHaveText(
      'Incorrect email or password.',
    )

    await test.step('the original password still permits pending Account management', async () => {
      await page.getByRole('link', { name: 'Go to sign in' }).click()
      await signIn(page, initial)
      await expect(
        page.getByRole('heading', { name: 'Verify your email' }),
      ).toBeVisible()
      await page
        .getByRole('navigation', { name: 'Main navigation' })
        .getByRole('link', { name: 'Account' })
        .click()
      await expect(
        page.getByRole('heading', { level: 1, name: 'Account' }),
      ).toBeVisible()
      await expect(page.getByRole('main')).toContainText(
        'You can still update your name, email address and password here.',
      )
      await page.locator('#profile summary').click()
      await page.locator('#profile').getByLabel('Display name').fill('   ')
      await page.getByRole('button', { name: 'Save display name' }).click()
      await expect(page.getByRole('alert')).toBeFocused()
      await page
        .locator('#profile')
        .getByLabel('Display name')
        .fill('Pending Operator')
      await page.getByRole('button', { name: 'Save display name' }).click()
      await expect(page.locator('#profile').getByRole('status')).toContainText(
        'Display name saved.',
      )
    })

    await activateAndSignIn(owner, email, chosen, freshLink)
    await expect(
      owner.getByRole('heading', { level: 1, name: 'Analytics' }),
    ).toBeVisible()
    expect((await page.request.get('/api/me')).status()).toBe(401)
    await page.goto('/account')
    await expect(page.getByRole('heading', { name: 'Sign in' })).toBeVisible()
    for (const password of [initial, repeated]) {
      const response = page.waitForResponse('**/api/auth/login')
      await signIn(page, password)
      expect((await response).status()).toBe(401)
      await expect(page.getByRole('alert')).toHaveText(
        'Incorrect email or password.',
      )
    }
    expect((await owner.request.get('/api/me')).status()).toBe(200)
  } finally {
    await owner.close()
  }
})
