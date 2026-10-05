import { readFileSync } from 'node:fs'
import { test, expect } from '@playwright/test'

// Every /api/** response below is a live server response, recorded by the Go
// e2e journey (e2e/cli_web_authorize_cold_start_test.go) and held to the
// server by that same test. Regenerate it there with -update; never edit it
// by hand.
const fixtures = JSON.parse(readFileSync(new URL('./fixtures/authorize-responses.json', import.meta.url), 'utf8'))
const data = fixtures.preview.body
const account = fixtures.login.body.user
const pending = fixtures.me_pending.body.user

const handle = 'opaque-browser-90'
const path = `/authorize?request_id=${handle}`

function respond(route, name) {
  const { status, body } = fixtures[name]
  return route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })
}

function api(page, preview = 'preview') {
  return page.route('**/api/**', route => {
    const url = new URL(route.request().url())
    if (url.pathname === '/api/auth/authorize/preview') return respond(route, preview)
    if (url.pathname === '/api/auth/csrf') return respond(route, 'csrf')
    if (url.pathname === '/api/me') return respond(route, 'me_pending')
    if (url.pathname === '/api/auth/register') return respond(route, 'register')
    if (url.pathname === '/api/auth/email/verify') return respond(route, 'verify')
    if (url.pathname === '/api/auth/login') return respond(route, 'login')
    return route.abort()
  })
}

test('signed-in preview displays the Account and explicit decisions', async ({ page }) => {
  await api(page)
  await page.goto(path)
  await expect(page.getByRole('heading', { name: 'Review this connection' })).toBeVisible()
  await expect(page.getByText(data.account.display_name)).toBeVisible()
  await expect(page.getByText(data.device_name)).toBeVisible()
  await expect(page.locator('img')).toHaveCount(0)
  for (const scope of data.scopes) await expect(page.getByText(scope, { exact: true })).toBeVisible()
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
  await page.getByLabel('Display name').fill(account.display_name)
  await page.getByLabel('Email address').fill(account.email)
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Create Account' }).click()
  await expect(page.getByText(/verification link has been sent/)).toBeVisible()
  await page.goto('/verify-email#mail-token')
  await expect(page.getByLabel('Verification token')).toHaveValue('mail-token')
  await expect(page).toHaveURL('http://127.0.0.1:5174/verify-email')
  await page.getByRole('button', { name: 'Verify email' }).click()
  await page.getByRole('link', { name: 'Continue to sign in' }).click()
  await expect(page).toHaveURL(new RegExp('/login\\?return_to='))
  await page.getByLabel('Email address').fill(account.email)
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).toHaveURL(new RegExp(`/authorize\\?request_id=${handle}$`))
  await expect(page.getByText(data.account.display_name)).toBeVisible()
})

test('ordinary sign-in returns to the protected account page', async ({ page }) => {
  await api(page)
  await page.goto('/login?return_to=%2Faccount%2Fsessions%3Ftab%3Dcurrent')
  await page.getByLabel('Email address').fill(account.email)
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).toHaveURL('http://127.0.0.1:5174/account/sessions?tab=current')
  await expect(page.getByRole('heading', { name: 'Session security' })).toBeVisible()
})

test('sign-in ignores an unsafe return destination', async ({ page }) => {
  await api(page)
  await page.goto('/login?return_to=https%3A%2F%2Fattacker.example%2Fsteal')
  await page.getByLabel('Email address').fill(account.email)
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).toHaveURL('http://127.0.0.1:5174/')
})

test('unavailable and pending requests show safe guidance', async ({ page }) => {
  await api(page, 'preview_unavailable')
  await page.goto(path)
  await expect(page.getByRole('heading', { name: 'Request unavailable' })).toBeVisible()
  await expect(page.getByText(data.account.display_name)).toHaveCount(0)
})

test('pending verification keeps a way back to the request', async ({ page }) => {
  await api(page, 'preview_pending')
  await page.goto(path)
  await expect(page.getByRole('heading', { name: 'Verify your email' })).toBeVisible()
  await expect(page.getByText(pending.email)).toBeVisible()
  expect(await page.evaluate(() => JSON.parse(localStorage.getItem('flip.authorizationRequests'))[0].handle)).toBe(handle)
})
