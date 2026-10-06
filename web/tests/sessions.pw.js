import { expect, fulfill, loadFixtures, test } from './support.js'

// The session and Linked-device pages (issue #192). Every /api/** response is
// a live server response recorded by e2e/cli_web_account_sessions_test.go
// (account-sessions-responses.json), by the shell journey
// (session-responses.json), or -- for the one generic 500 the server can be
// made to return -- by the workspace journey (workspace-responses.json); see
// support.js. Regenerate them there with -update; never edit them by hand.
const shell = loadFixtures('session-responses')
const fixtures = loadFixtures('account-sessions-responses')
const serverError = loadFixtures('workspace-responses').recommendations_failed
const origin = 'http://127.0.0.1:5174'
const sessionPath = id => `/api/sessions/${id}`
const devicePath = id => `/api/devices/${id}`

test.use({ locale: 'en-US', timezoneId: 'UTC' })

// api answers GET /api/sessions and /api/devices from mutable answers, and
// each DELETE from `deletes` (by path); every request is recorded.
function api(page, { sessions = fixtures.sessions, devices = fixtures.devices, deletes = {} } = {}) {
  const answers = { sessions, devices, deletes: { ...deletes } }
  const sent = []
  page.route('**/api/**', route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    sent.push(`${request.method()} ${path}`)
    const fixed = { '/api/me': shell.me, '/api/auth/csrf': shell.csrf, '/api/auth/logout': shell.logout }
    if (request.method() === 'DELETE') {
      const answer = answers.deletes[path]
      return answer ? fulfill(route, answer) : route.abort()
    }
    if (path === '/api/sessions') return fulfill(route, answers.sessions)
    if (path === '/api/devices') return fulfill(route, answers.devices)
    return fixed[path] ? fulfill(route, fixed[path]) : route.abort()
  })
  return { answers, sent, deletes: () => sent.filter(request => request.startsWith('DELETE ')), count: request => sent.filter(sent => sent === request).length }
}

const rows = page => page.getByRole('list', { name: 'Active sessions' }).getByRole('listitem')
const deviceRows = page => page.getByRole('list', { name: 'Linked devices' }).getByRole('listitem')
const formatted = (page, ms) => page.evaluate(value => new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' }).format(value), ms)

async function revokeRow(row) {
  await row.getByRole('button', { name: /^Revoke/ }).click()
}

test('two Browser sessions and a Plugin session render kinds, labels, the current marker and timestamps', async ({ page }) => {
  api(page)
  await page.goto('/account/sessions')
  await expect(page.getByRole('heading', { name: 'Session security' })).toBeVisible()
  await expect(rows(page)).toHaveCount(3)
  const [current, other, plugin] = fixtures.sessions.body.sessions

  await expect(rows(page).nth(0)).toContainText('Browser session')
  await expect(rows(page).nth(0)).toContainText('This browser')
  await expect(rows(page).nth(1)).toContainText('Browser session')
  await expect(rows(page).nth(1)).not.toContainText('This browser')
  await expect(rows(page).nth(2)).toContainText('Plugin session')
  await expect(rows(page).nth(2).getByRole('heading')).toHaveText(plugin.label)
  await expect(page.getByText('This browser')).toHaveCount(1)

  await expect(rows(page).nth(0)).toContainText(await formatted(page, current.created_at_ms))
  await expect(rows(page).nth(0)).toContainText(await formatted(page, current.last_seen_at_ms))
  await expect(rows(page).nth(1)).toContainText(await formatted(page, other.expires_at_ms))
  // A Plugin session never seen yet has a null last-seen.
  expect(plugin.last_seen_at_ms).toBeNull()
  await expect(rows(page).nth(2)).toContainText('Not seen yet')
  await expect(rows(page).nth(2)).not.toContainText('Invalid Date')
  expect(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)).toBe(false)
})

test('revoking another session needs confirmation, then removes it and refreshes only the list', async ({ page, apiRequests }) => {
  const { answers, deletes, sent } = api(page, { deletes: { [sessionPath('session-browser-other')]: fixtures.session_revoked } })
  await page.goto('/account/sessions')
  await expect(rows(page)).toHaveCount(3)
  const meBefore = sent.filter(request => request === 'GET /api/me').length

  await revokeRow(rows(page).nth(1))
  await expect(page.getByRole('group', { name: /^Confirm revoking Browser session/ })).toBeVisible()
  expect(deletes()).toEqual([])

  answers.sessions = fixtures.sessions_after_session_revoke
  await page.getByRole('button', { name: 'Confirm revoke' }).click()
  await expect(rows(page)).toHaveCount(2)
  await expect(page.getByRole('status').filter({ hasText: 'Session revoked.' })).toBeVisible()
  expect(deletes()).toEqual([`DELETE ${sessionPath('session-browser-other')}`])
  await expect(page).toHaveURL(`${origin}/account/sessions`)
  expect(sent.filter(request => request === 'GET /api/me').length).toBe(meBefore)
  expect(apiRequests.length).toBeGreaterThan(0)
})

test('cancelling the confirmation sends no request and returns focus to the revoke button', async ({ page }) => {
  const { deletes } = api(page)
  await page.goto('/account/sessions')
  await expect(rows(page)).toHaveCount(3)
  await revokeRow(rows(page).nth(1))
  await expect(page.getByRole('button', { name: 'Cancel' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('group', { name: /^Confirm revoking/ })).toHaveCount(0)
  await expect(rows(page).nth(1).getByRole('button', { name: /^Revoke/ })).toBeFocused()
  await expect(rows(page)).toHaveCount(3)
  expect(deletes()).toEqual([])
})

test('revoking the current session clears the UI and lands on sign-in with no return path', async ({ page }) => {
  const { deletes } = api(page, { deletes: { [sessionPath('session-browser-current')]: fixtures.current_session_revoked } })
  await page.goto('/account/sessions')
  await expect(rows(page)).toHaveCount(3)
  await revokeRow(rows(page).nth(0))
  await expect(page.getByRole('group', { name: /^Confirm revoking/ })).toContainText('signs you out')
  await page.getByRole('button', { name: 'Confirm revoke' }).click()
  await expect(page).toHaveURL(`${origin}/login`)
  await expect(page.getByRole('heading', { name: 'Sign in to continue' })).toBeVisible()
  await expect(page.locator('header.masthead')).not.toContainText(shell.me.body.user.email)
  await expect(page.getByText('Session security')).toHaveCount(0)
  await expect.poll(deletes).toEqual([`DELETE ${sessionPath('session-browser-current')}`])
})

test('a 404 for an already-revoked session says it is already gone and refreshes the list', async ({ page }) => {
  const { answers } = api(page, { deletes: { [sessionPath('session-browser-other')]: fixtures.session_gone } })
  await page.goto('/account/sessions')
  await revokeRow(rows(page).nth(1))
  answers.sessions = fixtures.sessions_after_session_revoke
  await page.getByRole('button', { name: 'Confirm revoke' }).click()
  await expect(page.getByRole('status').filter({ hasText: 'That session is already gone.' })).toBeVisible()
  await expect(page.getByText(fixtures.session_gone.body.detail)).toHaveCount(0)
  await expect(rows(page)).toHaveCount(2)
})

test('the device page renders a markup name as text with creation, last use and status', async ({ page }) => {
  api(page)
  await page.goto('/account/devices')
  await expect(page.getByRole('heading', { name: 'Linked devices' })).toBeVisible()
  await expect(deviceRows(page)).toHaveCount(1)
  const device = fixtures.devices.body.devices[0]
  expect(device.name).toContain('<img')
  await expect(deviceRows(page).getByRole('heading')).toHaveText(device.name)
  await expect(page.locator('.shell-body img')).toHaveCount(0)
  await expect(deviceRows(page)).toContainText('Active')
  await expect(deviceRows(page)).toContainText(await formatted(page, device.created_at_ms))
  await expect(deviceRows(page)).toContainText('Never used')
  await expect(deviceRows(page)).toContainText('1 active')
})

test('revoking a device refreshes both lists, drops its Plugin sessions and keeps it listed as revoked', async ({ page }) => {
  const { answers, deletes, count } = api(page, { deletes: { [devicePath('device-laptop')]: fixtures.device_revoked } })
  await page.goto('/account/devices')
  await expect(deviceRows(page)).toHaveCount(1)
  const before = { sessions: count('GET /api/sessions'), devices: count('GET /api/devices') }

  await revokeRow(deviceRows(page).first())
  expect(deletes()).toEqual([])
  answers.devices = fixtures.devices_after_device_revoke
  answers.sessions = fixtures.sessions_after_device_revoke
  await page.getByRole('button', { name: 'Confirm revoke' }).click()
  await expect(deviceRows(page)).toContainText('Revoked')
  await expect(deviceRows(page)).toHaveCount(1)
  await expect(deviceRows(page).getByRole('button', { name: /^Revoke/ })).toHaveCount(0)
  await expect(deviceRows(page)).toContainText(await formatted(page, fixtures.devices_after_device_revoke.body.devices[0].revoked_at_ms))
  expect(deletes()).toEqual([`DELETE ${devicePath('device-laptop')}`])
  expect(count('GET /api/sessions')).toBeGreaterThan(before.sessions)
  expect(count('GET /api/devices')).toBeGreaterThan(before.devices)

  await page.getByRole('link', { name: 'Active sessions' }).click()
  await expect(rows(page)).toHaveCount(1)
  await expect(page.getByText('Plugin session')).toHaveCount(0)
})

test('cancelling a device revocation sends nothing, and a 404 is shown as already gone', async ({ page }) => {
  const { deletes } = api(page, { deletes: { [devicePath('device-laptop')]: fixtures.device_gone } })
  await page.goto('/account/devices')
  await revokeRow(deviceRows(page).first())
  await page.getByRole('button', { name: 'Cancel' }).click()
  expect(deletes()).toEqual([])
  await revokeRow(deviceRows(page).first())
  await page.getByRole('button', { name: 'Confirm revoke' }).click()
  await expect(page.getByRole('status').filter({ hasText: 'That device is already gone.' })).toBeVisible()
})

test('a failed list or revocation is reported without losing the page', async ({ page }) => {
  const { answers, deletes, count } = api(page, { devices: serverError, deletes: { [devicePath('device-laptop')]: serverError } })
  await page.goto('/account/devices')
  await expect(page.getByText('Something went wrong. Try again.')).toBeVisible()
  await expect(page.getByText(serverError.body.detail)).toHaveCount(0)
  answers.devices = fixtures.devices
  await page.getByRole('button', { name: 'Try again' }).click()
  await expect(deviceRows(page)).toHaveCount(1)

  const before = { sessions: count('GET /api/sessions'), devices: count('GET /api/devices') }
  await revokeRow(deviceRows(page).first())
  await page.getByRole('button', { name: 'Confirm revoke' }).click()
  await expect.poll(deletes).toEqual([`DELETE ${devicePath('device-laptop')}`])
  await expect(page.getByText('Something went wrong. Try again.')).toBeVisible()
  await expect(page.getByText(serverError.body.detail)).toHaveCount(0)
  await expect(page.getByText('That device is already gone.')).toHaveCount(0)
  await expect(deviceRows(page)).toHaveCount(1)
  await expect(deviceRows(page)).toContainText('Active')
  await expect(deviceRows(page).getByRole('button', { name: /^Revoke/ })).toBeVisible()
  expect(count('GET /api/sessions')).toBe(before.sessions)
  expect(count('GET /api/devices')).toBe(before.devices)
})

test('no token-like value reaches the DOM, browser storage or the console', async ({ page }) => {
  const logs = []
  page.on('console', message => logs.push(message.text()))
  page.on('pageerror', error => logs.push(error.message))
  api(page)
  for (const path of ['/account/sessions', '/account/devices']) {
    await page.goto(path)
    await expect(page.locator('.access-row').first()).toBeVisible()
    const stored = await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }]))
    expect(stored).toBe('[{},{}]')
    const html = (await page.locator('#root').innerHTML()).toLowerCase()
    for (const word of ['token', 'digest', 'hash', 'family', 'bearer', 'secret']) expect(html, word).not.toContain(word)
    expect(await page.locator('.shell-body').innerText()).not.toMatch(/[A-Za-z0-9_-]{32,}/)
  }
  expect(logs.filter(log => /token|bearer|secret/i.test(log))).toEqual([])
})

test('the pages are reachable from the header and work from the keyboard', async ({ page }) => {
  const { deletes } = api(page, { deletes: { [sessionPath('session-browser-other')]: fixtures.session_revoked } })
  await page.goto('/account')
  await page.locator('header.masthead').getByRole('link', { name: 'Devices' }).click()
  await expect(page).toHaveURL(`${origin}/account/devices`)
  await page.locator('header.masthead').getByRole('link', { name: 'Sessions' }).click()
  await expect(rows(page)).toHaveCount(3)
  const button = rows(page).nth(1).getByRole('button', { name: /^Revoke/ })
  await button.focus()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('button', { name: 'Cancel' })).toBeFocused()
  await page.keyboard.press('Shift+Tab')
  await expect(page.getByRole('button', { name: 'Confirm revoke' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect.poll(deletes).toHaveLength(1)
  expect(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)).toBe(false)
})
