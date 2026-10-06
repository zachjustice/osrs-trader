import { expect, fulfill, loadFixtures, paths, test } from './support.js'

// The public recovery pages (issue #193). Every /api/** response is a live
// server response recorded by e2e/cli_web_recovery_pages_test.go
// (recovery-responses.json, resend-responses.json) or
// e2e/cli_web_session_shell_test.go (session-responses.json); see support.js.
const recovery = loadFixtures('recovery-responses')
const resend = loadFixtures('resend-responses')
const session = loadFixtures('session-responses')
const origin = 'http://127.0.0.1:5174'
const body = page => page.locator('.shell-body')

function api(page, answers) {
  const current = { '/api/auth/csrf': recovery.csrf, ...answers }
  page.route('**/api/**', route => {
    const answer = current[new URL(route.request().url()).pathname]
    if (!answer) return route.abort()
    return fulfill(route, typeof answer === 'function' ? answer(route.request()) : answer)
  })
  return current
}

test('the sign-in page links to password recovery, and no page links to /reactivate', async ({ page }) => {
  api(page, { '/api/me': session.me_anonymous })
  for (const path of ['/login', '/register', '/verify-email', '/forgot-password', '/reset-password', '/no-such-page']) {
    await page.goto(path)
    await expect(page.locator('h1')).toBeVisible()
    await expect(page.locator('a[href="/reactivate"]')).toHaveCount(0)
  }
  await page.goto('/login')
  await page.getByRole('link', { name: 'Forgot password?' }).click()
  await expect(page).toHaveURL(`${origin}/forgot-password`)
  await expect(page.getByRole('heading', { name: 'Reset your password' })).toBeVisible()
})

test('reactivation is a static page that makes no request and takes no credential', async ({ page, apiRequests }) => {
  await page.goto('/reactivate')
  await expect(page.getByRole('heading', { name: 'Reactivation is not available yet' })).toBeVisible()
  await expect(page.locator('input, textarea, form')).toHaveCount(0)
  expect(apiRequests).toHaveLength(0)
})

test('forgot-password shows one answer for known and unknown addresses, by keyboard', async ({ page, apiRequests }) => {
  api(page, { '/api/auth/password/reset-request': recovery.reset_request })
  const rendered = []
  for (const email of ['known@example.com', 'unknown@example.com']) {
    await page.goto('/forgot-password')
    await page.getByLabel('Email address').focus()
    await page.keyboard.type(email)
    await page.keyboard.press('Enter')
    await expect(body(page).getByText(recovery.reset_request.body.message)).toBeVisible()
    rendered.push(await body(page).innerHTML())
  }
  expect(rendered[0]).toBe(rendered[1])
  expect(paths(apiRequests)).toEqual(['/api/auth/csrf', '/api/auth/password/reset-request', '/api/auth/csrf', '/api/auth/password/reset-request'])
})

test('forgot-password focuses the error for an invalid address', async ({ page }) => {
  api(page, { '/api/auth/password/reset-request': recovery.reset_request_invalid })
  await page.goto('/forgot-password')
  await page.getByLabel('Email address').fill('a@b')
  await page.getByRole('button', { name: 'Send reset link' }).click()
  const alert = page.getByRole('alert')
  await expect(alert).toHaveText(recovery.reset_request_invalid.body.detail)
  await expect(alert).toBeFocused()
})

test('reset-password strips the fragment before its first API call, sends the password untouched, and goes to sign-in', async ({ page, apiRequests }) => {
  const token = 'tok_ABC-123_def'
  const password = '  a recovered password with spaces  '
  let urlAtFirstCall = null
  let sent = null
  api(page, {
    '/api/me': session.me_anonymous,
    '/api/auth/csrf': () => { urlAtFirstCall ??= page.url(); return recovery.csrf },
    '/api/auth/password/reset': request => { sent = request.postDataJSON(); return recovery.reset },
  })
  await page.goto(`/reset-password#${token}`)
  await expect(page.getByRole('heading', { name: 'Choose a new password' })).toBeVisible()
  await expect(page).toHaveURL(`${origin}/reset-password`)
  expect(await page.evaluate(() => location.hash)).toBe('')
  expect(paths(apiRequests)).toEqual([])
  await expect(page.getByLabel('New password', { exact: true })).toHaveAttribute('minlength', '15')
  await expect(body(page).getByText(/15 to 128 characters/)).toBeVisible()

  await page.getByLabel('New password', { exact: true }).focus()
  await page.keyboard.type(password)
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL(`${origin}/login`)
  expect(sent).toEqual({ token, new_password: password })
  expect(urlAtFirstCall).toBe(`${origin}/reset-password`)
})

test('a used, expired or superseded reset link gets one message with a way to request a new one', async ({ page }) => {
  api(page, { '/api/auth/password/reset': recovery.reset_invalid_action })
  await page.goto('/reset-password#a-used-token')
  await page.getByLabel('New password', { exact: true }).fill('a perfectly fine new password')
  await page.getByRole('button', { name: 'Reset password' }).click()
  await expect(page.getByRole('alert')).toBeFocused()
  const message = body(page).getByText('This reset link is no longer usable.')
  await expect(message).toBeVisible()
  const used = await body(page).innerHTML()
  await body(page).getByRole('link', { name: 'Request a new reset link' }).click()
  await expect(page).toHaveURL(`${origin}/forgot-password`)

  // A link opened with no token at all is the same view.
  await page.goto('/reset-password')
  await expect(message).toBeVisible()
  expect(await body(page).innerHTML()).toBe(used)
})

test('reset-password focuses a password error and keeps the form', async ({ page }) => {
  api(page, { '/api/auth/password/reset': recovery.reset_password_short })
  await page.goto('/reset-password#tok')
  await page.getByLabel('New password', { exact: true }).fill('x'.repeat(15))
  await page.getByRole('button', { name: 'Reset password' }).click()
  const alert = page.getByRole('alert')
  await expect(alert).toHaveText(recovery.reset_password_short.body.detail)
  await expect(alert).toBeFocused()
  await expect(page.getByLabel('New password', { exact: true })).toBeVisible()
})

test('verify-email offers a resend with one generic answer', async ({ page }) => {
  api(page, { '/api/auth/email/verification': resend.verification_resend })
  await page.goto('/verify-email')
  await page.getByLabel('Email address').fill('someone@example.com')
  await page.getByRole('button', { name: 'Resend verification email' }).click()
  await expect(body(page).getByText(resend.verification_resend.body.message)).toBeVisible()
})

test('resend errors are focused', async ({ page }) => {
  api(page, { '/api/auth/email/verification': resend.verification_resend_limited })
  await page.goto('/verify-email')
  await page.getByLabel('Email address').fill('someone@example.com')
  await page.getByRole('button', { name: 'Resend verification email' }).click()
  await expect(page.getByRole('alert')).toBeFocused()
  await expect(page.getByRole('alert')).toContainText('Too many attempts')
})

test('a pending Account can resend its verification email from the workspace', async ({ page }) => {
  let sent = null
  api(page, {
    '/api/me': session.me_pending,
    '/api/auth/email/verification': request => { sent = request.postDataJSON(); return resend.verification_resend },
  })
  await page.goto('/')
  await expect(page.getByRole('heading', { name: 'Verify your email' })).toBeVisible()
  await page.getByRole('button', { name: 'Resend verification email' }).click()
  await expect(body(page).getByText(resend.verification_resend.body.message)).toBeVisible()
  expect(sent).toEqual({ email: session.me_pending.body.user.email })
})

test('recovery pages load only same-origin resources and fit the viewport', async ({ page }) => {
  const origins = new Set()
  page.on('request', request => origins.add(new URL(request.url()).origin))
  api(page, {})
  for (const path of ['/forgot-password', '/reset-password#tok', '/reactivate']) {
    await page.goto(path)
    await expect(page.locator('h1')).toBeVisible()
    expect(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)).toBe(false)
  }
  expect([...origins]).toEqual([origin])
})
