import { expect, fulfill, held, loadFixtures, paths, test } from './support.js'

// The Account overview and its profile, password and email forms, and the
// public /change-email/confirm page (issue #191). Every /api/** response is a
// live server response recorded by e2e/cli_web_account_management_test.go
// (account-responses.json) or e2e/cli_web_session_shell_test.go
// (session-responses.json); see support.js.
const account = loadFixtures('account-responses')
const session = loadFixtures('session-responses')
const me = account.me.body.user
const origin = 'http://127.0.0.1:5174'

const header = page => page.locator('header.masthead')
const body = page => page.locator('.shell-body')

// api answers each API path from the named fixtures; answers may be changed
// mid-test, and a function answers with its own route handling.
function api(page, answers = {}) {
  const current = {
    '/api/me': account.me, '/api/auth/csrf': account.csrf, '/api/auth/login': session.login, '/api/auth/logout': session.logout, ...answers,
  }
  page.route('**/api/**', route => {
    const answer = current[new URL(route.request().url()).pathname]
    if (!answer) return route.abort()
    return typeof answer === 'function' ? answer(route) : fulfill(route, answer)
  })
  return current
}

const noOverflow = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)).toBe(false)

// -- overview ------------------------------------------------------------------

test('the overview shows the Account as text and links each thing that can be changed', async ({ page }) => {
  api(page)
  await page.goto('/account')
  await expect(body(page).getByRole('heading', { name: 'Account settings' })).toBeVisible()
  await expect(body(page).getByText(me.display_name, { exact: true })).toBeVisible()
  await expect(body(page).getByText(me.email, { exact: true })).toBeVisible()
  await expect(body(page).getByText('Verified', { exact: true })).toBeVisible()
  await expect(body(page).locator('b[onmouseover]')).toHaveCount(0)
  const links = body(page).getByRole('navigation', { name: 'Manage your Account' })
  for (const [name, path] of [['Display name', '/account/profile'], ['Password', '/account/password'], ['Email address', '/account/email'], ['Sessions', '/account/sessions'], ['Personal preferences', '/settings']]) {
    await expect(links.getByRole('link', { name })).toHaveAttribute('href', path)
  }
  await noOverflow(page)

  await links.getByRole('link', { name: 'Password' }).click()
  await expect(page).toHaveURL(`${origin}/account/password`)
  await expect(body(page).getByRole('heading', { name: 'Change password' })).toBeVisible()
})

test('a pending Account sees its status and can reach every form', async ({ page }) => {
  api(page, { '/api/me': account.me_pending })
  await page.goto('/account')
  await expect(body(page).getByText('Pending verification')).toBeVisible()
  for (const [path, heading] of [['/account/profile', 'Change display name'], ['/account/password', 'Change password'], ['/account/email', 'Change email address']]) {
    await page.goto(path)
    await expect(body(page).getByRole('heading', { name: heading })).toBeVisible()
  }
})

// -- display name --------------------------------------------------------------

test('an invalid display name shows an accessible field error with focus on the input', async ({ page }) => {
  api(page, { '/api/me/profile': account.profile_invalid_empty })
  await page.goto('/account/profile')
  const input = page.getByLabel('Display name', { exact: true })
  await input.fill('   ')
  await page.getByRole('button', { name: 'Save display name' }).click()
  await expect(input).toBeFocused()
  await expect(input).toHaveAttribute('aria-invalid', 'true')
  const error = page.getByRole('alert')
  await expect(error).toHaveText(account.profile_invalid_empty.body.detail)
  await expect(input).toHaveAccessibleDescription(new RegExp(account.profile_invalid_empty.body.detail.replace(/[.]/g, '\\.')))
  await expect(header(page).getByText(me.display_name, { exact: true })).toBeVisible()
  await noOverflow(page)
})

test('a saved display name replaces the header identity, as text', async ({ page, apiRequests }) => {
  api(page, { '/api/me/profile': account.profile_updated })
  await page.goto('/account/profile')
  await expect(page.getByLabel('Display name', { exact: true })).toHaveValue(me.display_name)
  await expect(header(page).getByText(me.display_name, { exact: true })).toBeVisible()
  const input = page.getByLabel('Display name', { exact: true })
  await input.fill('Renamed <i>Operator</i>')
  await input.press('Enter')
  const updated = account.profile_updated.body.user.display_name
  await expect(header(page).getByText(updated, { exact: true })).toBeVisible()
  await expect(header(page).getByText(me.display_name, { exact: true })).toHaveCount(0)
  await expect(header(page).locator('i')).toHaveCount(0)
  await expect(body(page).getByText('Your display name was updated.')).toBeVisible()
  const sent = apiRequests.find(request => request.method() === 'PUT')
  expect(sent.postDataJSON()).toEqual({ display_name: 'Renamed <i>Operator</i>' })
})

test('a profile response that arrives after the Account has left is dropped', async ({ page }) => {
  const profile = held(account.profile_updated)
  api(page, { '/api/me/profile': profile.handle })
  await page.goto('/account/profile')
  await page.getByRole('button', { name: 'Save display name' }).click()
  await profile.reached
  await header(page).getByRole('button', { name: 'Log out' }).click()
  await expect(page).toHaveURL(`${origin}/login`)
  profile.release()
  await expect(page.getByRole('heading', { name: 'Sign in to continue' })).toBeVisible()
  const text = await page.evaluate(() => document.body.innerText)
  expect(text).not.toContain(account.profile_updated.body.user.display_name)
  expect(text).not.toContain(me.email)
})

// -- password ------------------------------------------------------------------

test('a wrong current password fails at its field and keeps the session', async ({ page }) => {
  api(page, { '/api/me/password': account.password_wrong_current })
  await page.goto('/account/password')
  await page.getByLabel('Current password').fill('not the password')
  await page.getByLabel('New password').fill('a perfectly long new password')
  await page.getByRole('button', { name: 'Change password' }).click()
  const current = page.getByLabel('Current password')
  await expect(current).toBeFocused()
  await expect(current).toHaveAttribute('aria-invalid', 'true')
  await expect(page.getByRole('alert')).toHaveText('The current password is incorrect.')
  await expect(current).toHaveValue('')
  await expect(page).toHaveURL(`${origin}/account/password`)
  await expect(header(page).getByText(me.email, { exact: true })).toBeVisible()
})

test('a short new password fails at its field, and the policy is stated up front', async ({ page }) => {
  api(page, { '/api/me/password': account.password_too_short })
  await page.goto('/account/password')
  await expect(page.getByText('15 to 128 characters.')).toBeVisible()
  await page.getByLabel('Current password').fill('whatever it is')
  await page.getByLabel('New password').fill('too short')
  await page.getByRole('button', { name: 'Change password' }).click()
  const next = page.getByLabel('New password')
  await expect(next).toBeFocused()
  await expect(page.getByRole('alert')).toHaveText(account.password_too_short.body.detail)
  await expect(next).toHaveAccessibleDescription(/15 to 128 characters/)
})

test('a changed password clears the UI at once and lands on an empty sign-in', async ({ page, apiRequests }) => {
  const changed = held(account.password_changed)
  const answers = api(page, { '/api/me/password': changed.handle })
  await page.goto('/account/password')
  const spaced = '  a spaced  password, kept exactly  '
  await page.getByLabel('Current password').fill(' the old one ')
  await page.getByLabel('New password').fill(spaced)
  await page.getByRole('button', { name: 'Change password' }).click()
  await changed.reached
  await expect(page).toHaveURL(`${origin}/account/password`)
  changed.release()

  await expect(page).toHaveURL(`${origin}/login`)
  await expect(page.getByRole('heading', { name: 'Sign in to continue' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Log out' })).toHaveCount(0)
  expect(await page.evaluate(() => document.body.innerText)).not.toContain(me.email)
  await expect(page.getByLabel('Password')).toHaveValue('')
  await expect(page.getByLabel('Email address')).toHaveValue('')

  const sent = apiRequests.find(request => request.method() === 'PUT')
  expect(sent.postDataJSON()).toEqual({ current_password: ' the old one ', new_password: spaced })
  expect(paths(apiRequests)).not.toContain('/api/auth/logout')

  // The old session is rejected: a protected page now resolves to sign-in.
  answers['/api/me'] = account.me_revoked
  await page.goto('/account')
  await expect(page).toHaveURL(`${origin}/login?return_to=${encodeURIComponent('/account')}`)
})

test('going back after a password change does not reopen the Account', async ({ page }) => {
  const answers = api(page, { '/api/me/password': account.password_changed })
  await page.goto('/account/password')
  await page.getByLabel('Current password').fill('the old one')
  await page.getByLabel('New password').fill('a perfectly long new password')
  await page.getByRole('button', { name: 'Change password' }).click()
  await expect(page).toHaveURL(`${origin}/login`)
  answers['/api/me'] = account.me_revoked
  await page.goBack()
  await expect(page).toHaveURL(`${origin}/login?return_to=${encodeURIComponent('/account/password')}`)
  await expect(page.getByLabel('Current password')).toHaveCount(0)
})

// -- email ---------------------------------------------------------------------

test('a wrong password for an email change fails at the password field', async ({ page }) => {
  api(page, { '/api/me/email': account.email_wrong_password })
  await page.goto('/account/email')
  await page.getByLabel('New email address').fill('renamed-191@example.com')
  await page.getByLabel('Current password').fill('nope')
  await page.getByRole('button', { name: 'Send confirmation link' }).click()
  await expect(page.getByLabel('Current password')).toBeFocused()
  await expect(page.getByRole('alert')).toHaveText('The password is incorrect.')
  await expect(page.getByLabel('Current password')).toHaveValue('')
  await expect(page).toHaveURL(`${origin}/account/email`)
})

test('an invalid address and a missing password each fail at their own field', async ({ page }) => {
  const answers = api(page, { '/api/me/email': account.email_invalid_address })
  await page.goto('/account/email')
  await page.getByLabel('New email address').fill('not an address')
  await page.getByLabel('Current password').fill('whatever')
  await page.getByRole('button', { name: 'Send confirmation link' }).click()
  await expect(page.getByLabel('New email address')).toBeFocused()
  await expect(page.getByLabel('New email address')).toHaveAttribute('aria-invalid', 'true')
  await expect(page.getByRole('alert')).toHaveText(account.email_invalid_address.body.detail)

  answers['/api/me/email'] = account.email_missing_password
  await page.getByRole('button', { name: 'Send confirmation link' }).click()
  await expect(page.getByLabel('Current password')).toBeFocused()
  await expect(page.getByRole('alert')).toHaveText(account.email_missing_password.body.detail)
})

test('an email-change request shows the generic acknowledgement and keeps the old address', async ({ page, apiRequests }) => {
  api(page, { '/api/me/email': account.email_requested })
  await page.goto('/account/email')
  await expect(body(page).getByText(me.email, { exact: true })).toBeVisible()
  await page.getByLabel('New email address').fill('renamed-191@example.com')
  await page.getByLabel('Current password').fill('correct horse battery staple e2e')
  await page.getByRole('button', { name: 'Send confirmation link' }).click()
  await expect(body(page).getByText(account.email_requested.body.message)).toBeVisible()
  await expect(body(page).getByText(/confirmation pending/)).toBeVisible()
  await expect(body(page).getByText(me.email, { exact: true }).first()).toBeVisible()
  await expect(header(page).getByText(me.email, { exact: true })).toBeVisible()
  await expect(page.getByLabel('Current password')).toHaveValue('')
  await expect(body(page).getByText('renamed-191@example.com')).toHaveCount(0)
  const sent = apiRequests.find(request => request.method() === 'POST' && new URL(request.url()).pathname === '/api/me/email')
  expect(sent.postDataJSON()).toEqual({ new_email: 'renamed-191@example.com', current_password: 'correct horse battery staple e2e' })
})

test('an email change without mail configured says so', async ({ page }) => {
  api(page, { '/api/me/email': account.email_unavailable })
  await page.goto('/account/email')
  await page.getByLabel('New email address').fill('unsent-191@example.com')
  await page.getByLabel('Current password').fill('whatever')
  await page.getByRole('button', { name: 'Send confirmation link' }).click()
  await expect(body(page).getByText(account.email_unavailable.body.detail)).toBeVisible()
  await expect(body(page).getByText(/confirmation pending/)).toHaveCount(0)
})

// -- /change-email/confirm -------------------------------------------------------

const token = 'abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG'

test('the confirmation link loses its fragment before the first API request, then confirms', async ({ page, apiRequests }) => {
  const urlsAtRequest = []
  const confirm = held(account.email_change_confirmed)
  api(page, {
    '/api/auth/csrf': route => { urlsAtRequest.push(page.url()); return fulfill(route, account.csrf) },
    '/api/auth/email/change-confirm': confirm.handle,
  })
  await page.goto(`/change-email/confirm#${token}`)
  await confirm.reached
  expect(urlsAtRequest).toEqual([`${origin}/change-email/confirm`])
  expect(await page.evaluate(() => location.hash)).toBe('')
  await expect(body(page).getByText('Confirming your new address…')).toBeVisible()
  confirm.release()

  await expect(body(page).getByText(/Sign in with your new address/)).toBeVisible()
  const sent = apiRequests.find(request => new URL(request.url()).pathname === '/api/auth/email/change-confirm')
  expect(sent.postDataJSON()).toEqual({ token })
  for (const request of apiRequests) expect(request.url()).not.toContain(token)
  expect(apiRequests.filter(request => request === sent)).toHaveLength(1)
  expect(paths(apiRequests)).not.toContain('/api/me')
  await body(page).getByRole('link', { name: 'Go to sign in' }).click()
  await expect(page).toHaveURL(`${origin}/login`)
})

test('the token is not left in the history entry the page replaced', async ({ page }) => {
  api(page, { '/api/auth/email/change-confirm': account.email_change_confirmed })
  await page.goto('/login')
  await page.goto(`/change-email/confirm#${token}`)
  await expect(body(page).getByText(/Sign in with your new address/)).toBeVisible()
  await page.goBack()
  await page.goForward()
  expect(page.url()).toBe(`${origin}/change-email/confirm`)
})

test('a confirmed change ends the identity this tab held', async ({ page }) => {
  api(page, { '/api/auth/email/change-confirm': account.email_change_confirmed })
  await page.goto('/account')
  await expect(header(page).getByText(me.email, { exact: true })).toBeVisible()
  await page.evaluate(hash => {
    history.pushState(null, '', `/change-email/confirm#${hash}`)
    dispatchEvent(new PopStateEvent('popstate'))
  }, token)
  await expect(body(page).getByText(/Sign in with your new address/)).toBeVisible()
  await expect(page.getByRole('button', { name: 'Log out' })).toHaveCount(0)
  expect(await page.evaluate(() => document.body.innerText)).not.toContain(me.email)
  expect(page.url()).toBe(`${origin}/change-email/confirm`)
})

test('a used, expired or superseded token shows one message', async ({ page, apiRequests }) => {
  api(page, { '/api/auth/email/change-confirm': account.email_change_invalid_action })
  const messages = new Set()
  for (const kind of ['used', 'expired', 'superseded']) {
    await page.goto(`/change-email/confirm#${kind}-${token}`)
    await expect(body(page).getByText(/can no longer be used/)).toBeVisible()
    messages.add(await body(page).getByRole('status').innerText())
    expect(page.url()).toBe(`${origin}/change-email/confirm`)
  }
  expect(messages.size).toBe(1)
  expect([...messages][0]).not.toMatch(/expired|superseded|already/i)
  await expect(body(page).getByText(/Sign in with your new address/)).toHaveCount(0)
  expect(paths(apiRequests).filter(path => path === '/api/auth/email/change-confirm')).toHaveLength(3)
})

test('a link with no token says the same thing without asking the server', async ({ page, apiRequests }) => {
  api(page)
  await page.goto('/change-email/confirm')
  await expect(body(page).getByText(/can no longer be used/)).toBeVisible()
  expect(paths(apiRequests)).toEqual([])
})

test('a lost connection can be retried from the page without the fragment', async ({ page }) => {
  let attempts = 0
  api(page, { '/api/auth/email/change-confirm': route => (++attempts === 1 ? route.abort() : fulfill(route, account.email_change_confirmed)) })
  await page.goto(`/change-email/confirm#${token}`)
  await body(page).getByRole('button', { name: 'Try again' }).click()
  await expect(body(page).getByText(/Sign in with your new address/)).toBeVisible()
  expect(attempts).toBe(2)
})

test('the confirmation page fits a narrow screen', async ({ page }) => {
  api(page, { '/api/auth/email/change-confirm': account.email_change_invalid_action })
  await page.goto(`/change-email/confirm#${token}`)
  await expect(body(page).getByText(/can no longer be used/)).toBeVisible()
  await noOverflow(page)
})
