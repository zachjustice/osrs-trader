import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'
import { mailedLink } from './qa'

const firstEmail = 'account-inline-production@example.com'
const secondEmail = 'account-inline-second@example.com'
const changedEmail = 'account-inline-changed@example.com'
const firstPassword = 'first inline account password'
const secondPassword = 'second inline account password'

const nav = (page: Page) =>
  page.getByRole('navigation', { name: 'Main navigation' })
const heading = (page: Page, name: string) =>
  page.getByRole('heading', { level: 1, name, exact: true })

async function signIn(page: Page, email: string, password: string) {
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
}

async function open(page: Page, id: string) {
  await page.locator('#' + id + ' summary').click()
}

async function fits(page: Page) {
  for (const width of [390, 768, 1440]) {
    await page.setViewportSize({ width, height: 900 })
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true)
  }
}

test('Account manages identity and timezone without inventing membership', async ({
  page,
  browser,
}, testInfo) => {
  test.skip(
    testInfo.project.name !== 'desktop-1440',
    'one Account lifecycle uses the deployment email budget',
  )
  test.setTimeout(120_000)

  await page.goto('/register')
  await page.getByLabel('Display name').fill('Inline Operator')
  await page.getByLabel('Email address').fill(firstEmail)
  await page.getByLabel('Password', { exact: true }).fill(firstPassword)
  await page.getByRole('button', { name: 'Create Account' }).click()
  await expect(heading(page, 'Check your email')).toBeVisible()
  await page.getByRole('link', { name: 'Go to sign in' }).click()
  await signIn(page, firstEmail, firstPassword)
  await expect(heading(page, 'Verify your email')).toBeVisible()
  await nav(page).getByRole('link', { name: 'Account' }).click()
  await expect(heading(page, 'Account')).toBeVisible()
  await expect(page.getByRole('main')).toContainText(
    'You can still update your name, email address and password here.',
  )
  await expect(page.locator('#timezone')).toContainText(
    'Verify your email before changing the timezone',
  )

  await open(page, 'profile')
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

  await page.goto(await mailedLink(firstEmail, 'Verify your email address'))
  await page.getByRole('button', { name: 'Verify email' }).click()
  await expect(heading(page, 'Email verified')).toBeVisible()
  await page.getByRole('link', { name: 'Continue to History' }).click()
  await expect(heading(page, 'History')).toBeVisible()
  await nav(page).getByRole('link', { name: 'Account' }).click()
  await expect(heading(page, 'Account')).toBeVisible()

  await open(page, 'timezone')
  const timezone = page.locator('#timezone').getByLabel('Display timezone')
  await timezone.fill('Mars/Olympus')
  await page.getByRole('button', { name: 'Save timezone' }).click()
  await expect(page.getByRole('alert')).toBeFocused()
  await timezone.fill('Europe/London')
  await page.getByRole('button', { name: 'Save timezone' }).click()
  await expect(page.getByRole('status')).toContainText(
    'Display timezone saved.',
  )
  const preferences = await page.request.get('/api/preferences')
  expect(preferences.status()).toBe(200)
  const savedPreferences: unknown = await preferences.json()
  expect(savedPreferences).not.toHaveProperty('members')
  expect(savedPreferences).toMatchObject({
    display: { timezone: 'Europe/London' },
  })

  for (const [path, hash] of [
    ['/account/identity', '#profile'],
    ['/account/profile', '#profile'],
    ['/account/password', '#password'],
    ['/account/email', '#email'],
    ['/settings', '#trading-controls'],
  ] as const) {
    await page.goto(path)
    await expect(page).toHaveURL(new RegExp('/account' + hash + '$'))
    await expect(heading(page, 'Account')).toBeVisible()
  }
  await expect(page.locator('#trading-controls')).toContainText(
    'Trading controls belong in the RuneLite Plugin.',
  )
  await expect(
    page
      .locator('#trading-controls')
      .getByRole('checkbox', { name: /member/i }),
  ).toHaveCount(0)

  await page.goto('/account')
  await expect(heading(page, 'Account')).toBeVisible()
  await expect(
    page.getByRole('button', { name: 'Manage billing' }),
  ).toBeDisabled()
  await expect(
    page.getByRole('button', { name: 'Cancel membership' }),
  ).toBeDisabled()
  await expect(page.getByText('Coming later', { exact: true })).toBeVisible()
  await expect(page.locator('#billing')).toContainText(
    'Free tier: 10 acted-on ideas per Usage window.',
  )
  await expect(page.locator('#billing')).not.toContainText(/\$|£|€/)

  await open(page, 'email')
  await page.locator('#email').getByLabel('Email address').fill(changedEmail)
  await page
    .locator('#email')
    .getByLabel('Current password for email')
    .fill('incorrect password')
  await page.getByRole('button', { name: 'Change email address' }).click()
  await expect(page.getByRole('alert')).toBeFocused()
  await page
    .locator('#email')
    .getByLabel('Current password for email')
    .fill(firstPassword)
  await page.getByRole('button', { name: 'Change email address' }).click()
  await expect(page.getByRole('status')).toContainText('confirmation link')
  await page.goto(
    await mailedLink(changedEmail, 'Confirm your new email address'),
  )
  await page.getByRole('button', { name: 'Confirm new email' }).click()
  await expect(heading(page, 'Email address changed')).toBeVisible()
  await page.getByRole('main').getByRole('link', { name: 'Sign in' }).click()
  await signIn(page, changedEmail, firstPassword)
  await expect(heading(page, 'History')).toBeVisible()

  await nav(page).getByRole('link', { name: 'Account' }).click()
  await open(page, 'password')
  await expect(
    page
      .locator('#password')
      .getByRole('link', { name: 'Forgot your password?' }),
  ).toHaveAttribute('href', '/forgot-password')
  await page
    .locator('#password')
    .getByLabel('Current password')
    .fill('incorrect password')
  await page
    .locator('#password')
    .getByLabel('New password')
    .fill(secondPassword)
  await page.getByRole('button', { name: 'Change password' }).click()
  await expect(page.getByRole('alert')).toBeFocused()
  await page
    .locator('#password')
    .getByLabel('Current password')
    .fill(firstPassword)
  await page
    .locator('#password')
    .getByLabel('New password')
    .fill(secondPassword)
  await page.getByRole('button', { name: 'Change password' }).click()
  await expect(heading(page, 'Sign in')).toBeVisible()
  await signIn(page, changedEmail, firstPassword)
  await expect(page.getByRole('alert')).toBeFocused()
  await signIn(page, changedEmail, secondPassword)
  await expect(heading(page, 'Account')).toBeVisible()

  await page.goto('/account')
  await expect(page.locator('#main')).toBeFocused()
  await page.keyboard.press('Tab')
  await expect(page.locator('#profile summary')).toBeFocused()
  await fits(page)

  const other = await browser.newPage({ viewport: { width: 768, height: 900 } })
  await other.goto('/register')
  await other.getByLabel('Display name').fill('Second Inline Operator')
  await other.getByLabel('Email address').fill(secondEmail)
  await other.getByLabel('Password', { exact: true }).fill(firstPassword)
  await other.getByRole('button', { name: 'Create Account' }).click()
  await other.getByRole('link', { name: 'Go to sign in' }).click()
  await signIn(other, secondEmail, firstPassword)
  await nav(other).getByRole('link', { name: 'Account' }).click()
  await open(other, 'profile')
  await expect(
    other.locator('#profile').getByLabel('Display name'),
  ).toHaveValue('Second Inline Operator')
  await expect(other.locator('body')).not.toContainText('Pending Operator')
  await other.close()
})
