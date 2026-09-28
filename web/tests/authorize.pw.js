import { test, expect } from '@playwright/test'

const handle = 'opaque-browser-90'
const data = {
  account: { display_name: 'Account One', email: 'one@example.com' },
  device_name: '<img src=x onerror=alert(1)>',
  scopes: ['offers:read', 'profile:read'],
  expires_at_ms: 1800000000000,
  device_hint: 'reauthorization',
}
const path = `/authorize?request_id=${handle}`

function api(page, previewStatus = 200) {
  return page.route('**/api/**', route => {
    const url = new URL(route.request().url())
    if (url.pathname === '/api/auth/authorize/preview') {
      return route.fulfill({ status: previewStatus, contentType: 'application/json', body: JSON.stringify(previewStatus === 200 ? data : { code: previewStatus === 404 ? 'authorization_unavailable' : 'email_verification_required' }) })
    }
    if (url.pathname === '/api/auth/csrf') return route.fulfill({ json: { csrf_token: 'csrf' } })
    if (url.pathname === '/api/me') return route.fulfill({ json: { user: { email: 'pending@example.com' } } })
    if (url.pathname === '/api/auth/register') return route.fulfill({ status: 202, json: { message: 'sent' } })
    if (url.pathname === '/api/auth/email/verify') return route.fulfill({ json: { message: 'verified' } })
    if (url.pathname === '/api/auth/login') return route.fulfill({ json: { user: data.account } })
    return route.abort()
  })
}

test('signed-in preview displays the Account and explicit decisions', async ({ page }) => {
  await api(page)
  await page.goto(path)
  await expect(page.getByRole('heading', { name: 'Review this connection' })).toBeVisible()
  await expect(page.getByText('Account One')).toBeVisible()
  await expect(page.getByText(data.device_name)).toBeVisible()
  await expect(page.locator('img')).toHaveCount(0)
  await expect(page.getByText('offers:read')).toBeVisible()
  await expect(page.getByText(/No access has been granted yet/)).toBeVisible()
  await expect(page.getByRole('button', { name: 'Approve connection' })).toBeEnabled()
  await expect(page.getByRole('button', { name: 'Deny connection' })).toBeEnabled()
  const hasOverflow = await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)
  expect(hasOverflow).toBe(false)
})

test('cold login and registration keep the request through email verification', async ({ page }) => {
  await api(page)
  await page.goto(`/login?return_to=${encodeURIComponent(path)}`)
  await page.getByRole('link', { name: 'Create an Account' }).click()
  await expect(page).toHaveURL(new RegExp(`/register\\?request_id=${handle}$`))
  await page.getByLabel('Display name').fill('New Operator')
  await page.getByLabel('Email address').fill('new@example.com')
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Create Account' }).click()
  await expect(page.getByText(/verification link has been sent/)).toBeVisible()
  await page.goto('/verify-email#mail-token')
  await expect(page.getByLabel('Verification token')).toHaveValue('mail-token')
  await expect(page).toHaveURL('http://127.0.0.1:5174/verify-email')
  await page.getByRole('button', { name: 'Verify email' }).click()
  await page.getByRole('link', { name: 'Continue to sign in' }).click()
  await expect(page).toHaveURL(new RegExp('/login\\?return_to='))
  await page.getByLabel('Email address').fill('new@example.com')
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).toHaveURL(new RegExp(`/authorize\\?request_id=${handle}$`))
  await expect(page.getByText('Account One')).toBeVisible()
})

test('ordinary sign-in returns to the protected account page', async ({ page }) => {
  await api(page)
  await page.goto('/login?return_to=%2Faccount%2Fsessions%3Ftab%3Dcurrent')
  await page.getByLabel('Email address').fill('one@example.com')
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).toHaveURL('http://127.0.0.1:5174/account/sessions?tab=current')
  await expect(page.getByRole('heading', { name: 'Session security' })).toBeVisible()
})

test('sign-in ignores an unsafe return destination', async ({ page }) => {
  await api(page)
  await page.goto('/login?return_to=https%3A%2F%2Fattacker.example%2Fsteal')
  await page.getByLabel('Email address').fill('one@example.com')
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).toHaveURL('http://127.0.0.1:5174/')
})

test('unavailable and pending requests show safe guidance', async ({ page }) => {
  await api(page, 404)
  await page.goto(path)
  await expect(page.getByRole('heading', { name: 'Request unavailable' })).toBeVisible()
  await expect(page.getByText('Account One')).toHaveCount(0)
})

test('pending verification keeps a way back to the request', async ({ page }) => {
  await api(page, 403)
  await page.goto(path)
  await expect(page.getByRole('heading', { name: 'Verify your email' })).toBeVisible()
  await expect(page.getByText('pending@example.com')).toBeVisible()
  expect(await page.evaluate(() => JSON.parse(localStorage.getItem('flip.authorizationRequests'))[0].handle)).toBe(handle)
})
