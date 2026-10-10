import AxeBuilder from '@axe-core/playwright'
import { alpha, bravo, mockServer, pending, signIn } from './accounts.js'
import { expect, fulfill, loadFixtures, test } from './support.js'

// Issue #194's accessibility proof: automated checks with a pinned axe-core
// (package.json pins both it and @axe-core/playwright exactly) on every
// listed state, and keyboard-only completion of each form and management
// action. Every /api/** answer is a live server response recorded by an e2e
// journey (support.js): isolation-responses.json for Accounts A, B and the
// pending Account (accounts.js), and each page's own fixtures for the
// actions that change something.

const origin = 'http://127.0.0.1:5174'
const body = page => page.locator('.shell-body')
const header = page => page.locator('header.masthead')
const shell = loadFixtures('session-responses')
const workspace = loadFixtures('workspace-responses')
const history = loadFixtures('history-responses')
const preferences = loadFixtures('preferences-responses')
const account = loadFixtures('account-responses')
const sessions = loadFixtures('account-sessions-responses')
const recovery = loadFixtures('recovery-responses')
const resend = loadFixtures('resend-responses')
const authorize = loadFixtures('authorize-responses')

// expectAccessible runs every axe rule on the page as it stands and fails on
// any serious or critical violation.
async function expectAccessible(page, state) {
  // A theme change fades in; judge the colors it settles on.
  await page.evaluate(() => Promise.all(document.getAnimations().map(animation => animation.finished)))
  const { violations } = await new AxeBuilder({ page }).analyze()
  const blocking = violations.filter(violation => violation.impact === 'serious' || violation.impact === 'critical')
  expect(blocking.map(violation => `${violation.id} (${violation.impact}): ${violation.help} at ${violation.nodes.map(node => node.target.join(' ')).join(', ')}`), state).toEqual([])
}

// answer routes /api/** from table, keyed 'METHOD /path'; a key ending in
// '*' matches any path it prefixes. Anything else fails as a network error.
function answer(page, table) {
  return page.route('**/api/**', route => {
    const request = route.request()
    const key = `${request.method()} ${new URL(request.url()).pathname}`
    const match = table[key] ?? Object.entries(table).find(([pattern]) => pattern.endsWith('*') && key.startsWith(pattern.slice(0, -1)))?.[1]
    return match ? fulfill(route, match) : route.abort()
  })
}

// tabTo moves focus with Tab alone until target has it.
async function tabTo(page, target, { back = false } = {}) {
  for (let presses = 0; presses < 120; presses++) {
    await page.keyboard.press(back ? 'Shift+Tab' : 'Tab')
    if (await target.evaluate(element => element === document.activeElement)) return
  }
  throw new Error(`Tab never reached ${target}`)
}

// typeInto reaches field with Tab and replaces its value by typing.
async function typeInto(page, field, text) {
  await tabTo(page, field)
  await page.keyboard.press('ControlOrMeta+a')
  await page.keyboard.type(text)
}

async function workspaceReady(page, who) {
  await expect(body(page).getByText(`Preferences version ${who.reads['/api/preferences'].body.version}`)).toBeVisible()
}

async function runAndQuote(page) {
  const run = page.getByRole('form', { name: 'Request Recommendations' })
  await run.getByLabel('Spendable gold').fill('10000000')
  await run.getByLabel('Active Offers').fill('[]')
  await run.getByLabel('Free Slots').fill('8')
  await run.getByRole('button', { name: 'Get Recommendations' }).click()
  await expect(body(page).locator('.run-result')).toBeVisible()
  const quote = page.getByRole('form', { name: 'Look up a Quote' })
  await quote.getByLabel('Quote item id').fill('557')
  await quote.getByLabel('Quote gold').fill('10000000')
  await quote.getByLabel('Quote live Offers').fill('[]')
  await quote.getByLabel('Quote Slots').fill('8')
  await quote.getByRole('button', { name: 'Look up Quote' }).click()
  await expect(body(page).locator('.quote-result')).toBeVisible()
}

test.describe('automated checks', () => {
  for (const path of ['/login', '/register', '/forgot-password', '/verify-email', '/reset-password', '/reactivate', '/change-email/confirm', '/no-such-page']) {
    test(`public ${path}`, async ({ page }) => {
      mockServer(page)
      await page.goto(path)
      await expect(body(page).getByRole('heading', { level: 1 })).toBeVisible()
      await expectAccessible(page, path)
    })
  }

  test('public sign-in failure', async ({ page }) => {
    answer(page, { 'GET /api/auth/csrf': shell.csrf, 'POST /api/auth/login': shell.login_invalid })
    await page.goto('/login')
    await signIn(page, alpha)
    await expect(body(page).getByRole('alert')).toHaveText(shell.login_invalid.body.detail)
    await expectAccessible(page, 'sign-in failure')
  })

  for (const path of ['/', '/history', '/settings', '/authorize?request_id=x', '/account', '/account/sessions', '/account/devices']) {
    test(`pending ${path}`, async ({ page }) => {
      mockServer(page, { signedIn: pending })
      await page.goto(path)
      await expect(header(page)).toContainText(pending.user.email)
      await expect(body(page).getByRole('heading', { level: 1 })).toBeVisible()
      await expect(body(page).getByText(/^Loading/)).toHaveCount(0)
      await expectAccessible(page, `pending ${path}`)
    })
  }

  for (const who of [alpha, bravo]) {
    const theme = who.reads['/api/preferences'].body.display.theme
    test(`dashboard with a run and a Quote, ${theme} theme`, async ({ page }) => {
      mockServer(page, { signedIn: who })
      await page.goto('/')
      await workspaceReady(page, who)
      await expect(page.locator('html')).toHaveAttribute('data-theme', theme)
      await runAndQuote(page)
      await expectAccessible(page, `dashboard (${theme})`)
    })

    for (const path of ['/history', '/settings', '/account', '/account/profile', '/account/password', '/account/email', '/account/sessions', '/account/devices']) {
      test(`${path}, ${theme} theme`, async ({ page }) => {
        mockServer(page, { signedIn: who })
        await page.goto(path)
        await expect(header(page)).toContainText(who.user.email)
        await expect(page.locator('html')).toHaveAttribute('data-theme', theme)
        await expect(body(page).getByText(/^Loading/)).toHaveCount(0)
        if (path === '/history') await expect(body(page).locator('.refresh-status')).toHaveText('All views refreshed.')
        await expectAccessible(page, `${path} (${theme})`)
      })
    }
  }

  test('empty history and an empty run', async ({ page }) => {
    answer(page, {
      'GET /api/me': history.me, 'GET /api/auth/csrf': history.csrf, 'GET /api/offers': history.offers_empty,
      'GET /api/flips': history.flips_empty, 'GET /api/timeseries': history.timeseries_empty, 'GET /api/top-items': history.top_items_empty,
      'GET /api/preferences': workspace.preferences, 'POST /api/recommendations': workspace.recommendations_empty,
    })
    await page.goto('/history')
    await expect(body(page).getByText(/no Offers yet/)).toBeVisible()
    await expectAccessible(page, 'empty history')
    await header(page).getByRole('link', { name: 'Workspace', exact: true }).click()
    const run = page.getByRole('form', { name: 'Request Recommendations' })
    await run.getByLabel('Spendable gold').fill('0')
    await run.getByLabel('Active Offers').fill('[]')
    await run.getByLabel('Free Slots').fill('0')
    await run.getByRole('button', { name: 'Get Recommendations' }).click()
    await expect(body(page).getByText(/No Suggestions fit these inputs/)).toBeVisible()
    await expectAccessible(page, 'empty run')
  })

  test('error states', async ({ page }) => {
    answer(page, {
      'GET /api/me': workspace.me, 'GET /api/auth/csrf': workspace.csrf, 'GET /api/preferences': workspace.preferences,
      'POST /api/recommendations': workspace.recommendations_failed, 'GET /api/quote/*': workspace.quote_not_found,
    })
    await page.goto('/')
    const run = page.getByRole('form', { name: 'Request Recommendations' })
    await run.getByRole('button', { name: 'Get Recommendations' }).click()
    await expect(run.getByLabel('Spendable gold')).toBeFocused()
    await expectAccessible(page, 'invalid run inputs')
    await run.getByLabel('Spendable gold').fill('1000')
    await run.getByLabel('Active Offers').fill('[]')
    await run.getByLabel('Free Slots').fill('1')
    await run.getByRole('button', { name: 'Get Recommendations' }).click()
    await expect(body(page).locator('.run-failure')).toBeVisible()
    const quote = page.getByRole('form', { name: 'Look up a Quote' })
    await quote.getByLabel('Quote item id').fill('999999')
    await quote.getByLabel('Quote gold').fill('1')
    await quote.getByLabel('Quote live Offers').fill('[]')
    await quote.getByLabel('Quote Slots').fill('1')
    await quote.getByRole('button', { name: 'Look up Quote' }).click()
    await expect(body(page).locator('.quote-failure')).toBeVisible()
    await expectAccessible(page, 'failed run and Quote')

    // Every personal read failing: each view offers its retry.
    await page.unroute('**/api/**')
    await answer(page, { 'GET /api/me': workspace.me, 'GET /api/auth/csrf': workspace.csrf })
    for (const path of ['/', '/history', '/account/sessions', '/account/devices', '/settings']) {
      await page.goto(path)
      await expect(body(page).getByRole('button', { name: /Try again|Retry/ }).first()).toBeVisible()
      await expectAccessible(page, `${path} failed to load`)
    }
  })

  test('the sign-in check failing', async ({ page }) => {
    answer(page, {})
    await page.goto('/account')
    await expect(body(page).getByRole('heading', { name: 'Unable to check your sign-in' })).toBeVisible()
    await expectAccessible(page, 'sign-in check failed')
  })
})

test.describe('keyboard only', () => {
  test('sign in, then log out', async ({ page }) => {
    mockServer(page)
    await page.goto('/login')
    await typeInto(page, body(page).getByLabel('Email address'), alpha.user.email)
    await typeInto(page, body(page).getByLabel('Password'), 'a long enough password 194')
    await page.keyboard.press('Enter')
    await workspaceReady(page, alpha)
    await tabTo(page, header(page).getByRole('button', { name: 'Log out' }))
    await page.keyboard.press('Enter')
    await expect(page).toHaveURL(`${origin}/login`)
  })

  test('register, verify, resend verification, request and complete a reset', async ({ page }) => {
    answer(page, {
      'GET /api/auth/csrf': authorize.csrf, 'POST /api/auth/register': authorize.register, 'POST /api/auth/email/verify': authorize.verify,
      'POST /api/auth/email/verification': resend.verification_resend, 'POST /api/auth/password/reset-request': recovery.reset_request,
      'POST /api/auth/password/reset': recovery.reset,
    })
    await page.goto('/register')
    await typeInto(page, body(page).getByLabel('Display name'), 'Keyboard Operator')
    await typeInto(page, body(page).getByLabel('Email address'), 'keyboard@example.com')
    await typeInto(page, body(page).getByLabel('Password'), 'a long enough password 194')
    await page.keyboard.press('Enter')
    await expect(body(page).getByText(/a verification link has been sent/)).toBeVisible()

    await page.goto('/verify-email#emailed-token')
    await tabTo(page, body(page).getByRole('button', { name: 'Verify email' }))
    await page.keyboard.press('Enter')
    await expect(body(page).getByText('Your email is verified. Sign in to continue.')).toBeVisible()

    await page.goto('/verify-email')
    await typeInto(page, body(page).getByRole('form', { name: 'Resend verification email' }).getByLabel('Email address'), 'keyboard@example.com')
    await page.keyboard.press('Enter')
    await expect(body(page).getByText(resend.verification_resend.body.message)).toBeVisible()

    await page.goto('/forgot-password')
    await typeInto(page, body(page).getByLabel('Email address'), 'keyboard@example.com')
    await page.keyboard.press('Enter')
    await expect(body(page).getByText(recovery.reset_request.body.message)).toBeVisible()

    await page.goto('/reset-password#emailed-token')
    await typeInto(page, body(page).getByLabel('New password'), 'a new long enough password 194')
    await page.keyboard.press('Enter')
    await expect(page).toHaveURL(`${origin}/login`)
  })

  test('request a run, record a Decision and look up a Quote', async ({ page, apiRequests }) => {
    answer(page, {
      'GET /api/me': workspace.me, 'GET /api/auth/csrf': workspace.csrf, 'GET /api/preferences': workspace.preferences,
      'POST /api/recommendations': workspace.recommendations, 'POST /api/decisions': workspace.decision_recorded,
      'GET /api/quote/*': workspace.quote_admitted,
    })
    await page.goto('/')
    const run = page.getByRole('form', { name: 'Request Recommendations' })
    await typeInto(page, run.getByLabel('Spendable gold'), '10000000')
    await typeInto(page, run.getByLabel('Active Offers'), '[]')
    await typeInto(page, run.getByLabel('Free Slots'), '8')
    await page.keyboard.press('Enter')
    await expect(body(page).locator('.run-result')).toBeVisible()
    await tabTo(page, body(page).getByRole('button', { name: 'Accept' }).first())
    await page.keyboard.press('Enter')
    await expect(body(page).getByText('Accepted — recorded.')).toBeVisible()

    const quote = page.getByRole('form', { name: 'Look up a Quote' })
    await typeInto(page, quote.getByLabel('Quote item id'), String(workspace.quote_admitted.body.item_id))
    await typeInto(page, quote.getByLabel('Quote gold'), '10000000')
    await typeInto(page, quote.getByLabel('Quote live Offers'), '[]')
    await typeInto(page, quote.getByLabel('Quote Slots'), '8')
    await page.keyboard.press('Enter')
    await expect(body(page).locator('.quote-result')).toBeVisible()
    expect(apiRequests.map(request => `${request.method()} ${new URL(request.url()).pathname}`)).toEqual(
      expect.arrayContaining(['POST /api/recommendations', 'POST /api/decisions', `GET /api/quote/${workspace.quote_admitted.body.item_id}`]))
  })

  test('filter history and set an override', async ({ page }) => {
    answer(page, {
      'GET /api/me': history.me, 'GET /api/auth/csrf': history.csrf, 'GET /api/offers': history.offers,
      'GET /api/flips': history.flips, 'GET /api/timeseries': history.timeseries, 'GET /api/top-items': history.top_items,
      'PUT /api/overrides/*': history.override_set,
    })
    await page.goto('/history')
    await expect(body(page).locator('.refresh-status')).toHaveText('All views refreshed.')
    const sevenDays = body(page).getByRole('button', { name: '7 days' })
    await tabTo(page, sevenDays)
    await page.keyboard.press('Space')
    await expect(sevenDays).toHaveAttribute('aria-pressed', 'true')
    await typeInto(page, body(page).getByLabel(/^Item/), 'Fire rune')
    await page.keyboard.press('Enter')
    await expect(body(page).getByRole('button', { name: 'Clear item' })).toBeVisible()
    await tabTo(page, body(page).getByRole('button', { name: 'Refresh', exact: true }), { back: true })
    await page.keyboard.press('Enter')
    await expect(body(page).locator('.refresh-status')).toHaveText('All views refreshed.')
    const row = body(page).locator('tbody tr').filter({ hasText: history.override_set.body.uuid })
    await tabTo(page, row.getByRole('button', { name: 'Not a flip' }))
    await page.keyboard.press('Enter')
    await expect(row.getByRole('status')).toHaveText('Override saved.')
  })

  test('save Personal preferences', async ({ page }) => {
    answer(page, {
      'GET /api/me': preferences.me, 'GET /api/auth/csrf': preferences.csrf, 'GET /api/preferences': preferences.preferences,
      'PUT /api/preferences': preferences.preferences_saved,
    })
    await page.goto('/settings')
    await typeInto(page, body(page).getByLabel('Timezone'), preferences.preferences_saved.body.display.timezone)
    await tabTo(page, body(page).getByRole('button', { name: 'Save preferences' }))
    await page.keyboard.press('Enter')
    await expect(body(page).getByText(`Preferences version ${preferences.preferences_saved.body.version}`)).toBeVisible()
  })

  test('change the display name, email address and password', async ({ page }) => {
    answer(page, {
      'GET /api/me': account.me, 'GET /api/auth/csrf': account.csrf, 'PUT /api/me/profile': account.profile_updated,
      'POST /api/me/email': account.email_requested, 'PUT /api/me/password': account.password_changed,
    })
    await page.goto('/account')
    await tabTo(page, body(page).getByRole('link', { name: 'Display name' }))
    await page.keyboard.press('Enter')
    await typeInto(page, body(page).getByLabel('Display name'), account.profile_updated.body.user.display_name)
    await page.keyboard.press('Enter')
    await expect(body(page).getByText('Your display name was updated.')).toBeVisible()

    await page.goto('/account/email')
    await typeInto(page, body(page).getByLabel('New email address'), 'keyboard-new@example.com')
    await typeInto(page, body(page).getByLabel('Current password'), 'a long enough password 194')
    await page.keyboard.press('Enter')
    await expect(body(page).getByText(account.email_requested.body.message)).toBeVisible()

    await page.goto('/account/password')
    await typeInto(page, body(page).getByLabel('Current password'), 'a long enough password 194')
    await typeInto(page, body(page).getByLabel('New password'), 'a different long password 194')
    await page.keyboard.press('Enter')
    await expect(page).toHaveURL(`${origin}/login`)
  })

  test('revoke a session and a Linked device', async ({ page }) => {
    const [, other] = sessions.sessions.body.sessions
    const device = sessions.devices.body.devices[0]
    let listed = sessions.sessions
    let devices = sessions.devices
    await page.route('**/api/**', route => {
      const request = route.request()
      const key = `${request.method()} ${new URL(request.url()).pathname}`
      if (key === `DELETE /api/sessions/${other.id}`) { listed = sessions.sessions_after_session_revoke; return fulfill(route, sessions.session_revoked) }
      if (key === `DELETE /api/devices/${device.id}`) { devices = sessions.devices_after_device_revoke; return fulfill(route, sessions.device_revoked) }
      const fixed = { 'GET /api/me': shell.me, 'GET /api/auth/csrf': shell.csrf, 'GET /api/sessions': listed, 'GET /api/devices': devices }
      return fixed[key] ? fulfill(route, fixed[key]) : route.abort()
    })
    await page.goto('/account/sessions')
    const rows = body(page).getByRole('list', { name: 'Active sessions' }).getByRole('listitem')
    await expect(rows).toHaveCount(3)
    await tabTo(page, rows.nth(1).getByRole('button', { name: /^Revoke/ }))
    await page.keyboard.press('Enter')
    await expect(body(page).getByRole('button', { name: 'Cancel' })).toBeFocused()
    await page.keyboard.press('Shift+Tab')
    await expect(body(page).getByRole('button', { name: 'Confirm revoke' })).toBeFocused()
    await page.keyboard.press('Enter')
    await expect(body(page).getByText('Session revoked.')).toBeVisible()
    await expect(rows).toHaveCount(sessions.sessions_after_session_revoke.body.sessions.length)

    await page.goto('/account/devices')
    await tabTo(page, body(page).getByRole('button', { name: /^Revoke/ }).first())
    await page.keyboard.press('Enter')
    await page.keyboard.press('Shift+Tab')
    await expect(body(page).getByRole('button', { name: 'Confirm revoke' })).toBeFocused()
    await page.keyboard.press('Enter')
    await expect(body(page).getByText('Device revoked.')).toBeVisible()
    await expect(body(page).locator('.revoked-tag')).toHaveText('Revoked')
  })
})
