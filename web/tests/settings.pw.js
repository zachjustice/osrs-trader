import { expect, fulfill, held, loadFixtures, paths, test } from './support.js'

// The Personal preferences page at /settings, and the theme and timezone it
// applies app-wide (issue #190). Every /api/** response is a live server
// response recorded by e2e/cli_web_settings_preferences_test.go
// (preferences-responses.json) or, for the trading workspace's run,
// e2e/cli_web_workspace_recommendations_test.go (workspace-responses.json);
// see support.js. Regenerate them there with -update; never edit by hand.
const fixtures = loadFixtures('preferences-responses')
const workspace = loadFixtures('workspace-responses')
const session = loadFixtures('session-responses')
const loaded = fixtures.preferences.body
const saved = fixtures.preferences_saved.body
const current = fixtures.preferences_current.body
const resaved = fixtures.preferences_resaved.body
const other = fixtures.preferences_other.body
const run = workspace.recommendations.body

const form = page => page.getByRole('form', { name: 'Personal preferences' })
const save = page => form(page).getByRole('button', { name: /^Save/ })
const field = {
  horizon: page => page.getByLabel('Default Horizon'),
  members: page => page.getByLabel('Include members items'),
  blacklist: page => page.getByLabel('Blacklisted item ids'),
  minProfit: page => page.getByLabel('Minimum profit per Slot'),
  minMargin: page => page.getByLabel('Minimum net margin'),
  theme: page => page.getByLabel('Theme'),
  timezone: page => page.getByLabel('Timezone'),
}

// api answers each API path from the named fixtures; answers may be changed
// mid-test, and a function answers with its own route handling. Every PUT
// /api/preferences is recorded with its exact body.
async function api(page, answers = {}) {
  const current = { '/api/me': fixtures.me, '/api/auth/csrf': fixtures.csrf, '/api/preferences': fixtures.preferences, ...answers }
  const puts = []
  await page.route('**/api/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    let answer = current[path]
    if (path === '/api/preferences' && request.method() === 'PUT') {
      puts.push(JSON.parse(request.postData()))
      answer = current['PUT /api/preferences']
    }
    if (!answer) return route.abort()
    return typeof answer === 'function' ? answer(route) : fulfill(route, answer)
  })
  return { answers: current, puts }
}

async function open(page) {
  await page.goto('/settings')
  await expect(form(page)).toBeVisible()
}

// edit fills the form with values, by field.
async function edit(page, values) {
  if (values.horizon !== undefined) await field.horizon(page).selectOption(String(values.horizon))
  if (values.members !== undefined) await field.members(page).setChecked(values.members)
  for (const name of ['blacklist', 'minProfit', 'minMargin', 'timezone']) if (values[name] !== undefined) await field[name](page).fill(values[name])
  if (values.theme !== undefined) await field.theme(page).selectOption(values.theme)
}

// the form values that make the document a recorded save sent.
const valuesOf = document => ({
  horizon: document.default_horizon_minutes, members: document.members, blacklist: document.blacklist_ids.join(', '),
  minProfit: String(document.min_profit_per_slot), minMargin: String(document.min_net_margin),
  theme: document.display.theme, timezone: document.display.timezone,
})

// the PUT body for document's values against base.
const putBody = (document, base) => ({
  default_horizon_minutes: document.default_horizon_minutes, members: document.members, blacklist_ids: document.blacklist_ids,
  min_profit_per_slot: document.min_profit_per_slot, min_net_margin: document.min_net_margin, display: document.display,
  notifications: base.notifications, version: base.version,
})

async function expectFields(page, document) {
  await expect(field.horizon(page)).toHaveValue(String(document.default_horizon_minutes))
  if (document.members) await expect(field.members(page)).toBeChecked()
  else await expect(field.members(page)).not.toBeChecked()
  await expect(field.blacklist(page)).toHaveValue(document.blacklist_ids.join(', '))
  await expect(field.minProfit(page)).toHaveValue(String(document.min_profit_per_slot))
  await expect(field.minMargin(page)).toHaveValue(String(document.min_net_margin))
  await expect(field.theme(page)).toHaveValue(document.display.theme)
  await expect(field.timezone(page)).toHaveValue(document.display.timezone)
  await expect(form(page).getByText(`Preferences version ${document.version}`)).toBeVisible()
}

// formatted is how the page's browser writes ms in timeZone.
const formatted = (page, ms, timeZone, timeStyle = 'long') =>
  page.evaluate(([ms, timeZone, timeStyle]) => new Date(ms).toLocaleString(undefined, { dateStyle: 'medium', timeStyle, timeZone }), [ms, timeZone, timeStyle])

const theme = page => page.evaluate(() => document.documentElement.dataset.theme ?? null)
const canvas = page => page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue('--canvas').trim())
const darkCanvas = '#11120f'
const lightCanvas = '#f6f2e8'

test('every field loads, only advertised Horizons are offered and notifications have no controls', async ({ page, apiRequests }) => {
  await api(page)
  await open(page)
  await expectFields(page, loaded)
  const offered = await field.horizon(page).locator('option').evaluateAll(options => options.map(option => option.value))
  expect(offered).toEqual(loaded.available_horizons.map(String))
  const themes = await field.theme(page).locator('option').evaluateAll(options => options.map(option => option.value))
  expect(themes).toEqual(['system', 'light', 'dark'])
  await expect(form(page).getByText(/notif|alert|sound/i)).toHaveCount(0)
  await expect(form(page).locator('time')).toHaveAttribute('datetime', new Date(loaded.updated_at_ms).toISOString())
  expect(paths(apiRequests).filter(path => path !== '/api/me' && path !== '/api/preferences')).toEqual([])
})

test('a save sends the complete document at the loaded version and adopts the returned one', async ({ page, apiRequests }) => {
  const { puts } = await api(page, { 'PUT /api/preferences': fixtures.preferences_saved })
  await open(page)
  await edit(page, valuesOf(saved))
  await save(page).click()
  await expect(page.getByRole('status').filter({ hasText: `Saved. Your preferences are now version ${saved.version}.` })).toBeFocused()

  expect(puts).toEqual([putBody(saved, loaded)])
  expect(puts[0].notifications).toEqual(loaded.notifications)
  await expectFields(page, saved)
  await expect(form(page).locator('time')).toHaveAttribute('datetime', new Date(saved.updated_at_ms).toISOString())

  // The next save is made against the adopted version.
  await field.minProfit(page).fill('26000')
  await save(page).click()
  await expect.poll(() => puts.length).toBe(2)
  expect(puts[1].version).toBe(saved.version)

  // A save is only a save: no Recommendation, Quote or market request.
  const sent = paths(apiRequests)
  expect(sent.filter(path => !['/api/me', '/api/auth/csrf', '/api/preferences'].includes(path))).toEqual([])
  expect(sent).not.toContain('/api/recommendations')
  expect(sent.some(path => path.startsWith('/api/quote'))).toBe(false)
})

test('each invalid field is rejected at that field before submit', async ({ page }) => {
  const { puts } = await api(page, { 'PUT /api/preferences': fixtures.preferences_saved })
  await open(page)
  const cases = [
    ['blacklist', '4151, 561, 4151', 'Item id 4151 is listed twice; list each item once.'],
    ['blacklist', '4151, 0', '“0” is not an item id; item ids are positive whole numbers.'],
    ['blacklist', '4151, -2', '“-2” is not an item id; item ids are positive whole numbers.'],
    ['minProfit', '2147483648', 'Minimum profit must be at most 2,147,483,647 coins.'],
    ['minProfit', '-1', 'Minimum profit must be a whole number of coins, 0 or more.'],
    ['minMargin', '1.5', 'Minimum net margin must be a number from 0 to 1, such as 0.05 for 5%.'],
    ['minMargin', 'NaN', 'Minimum net margin must be a number from 0 to 1, such as 0.05 for 5%.'],
    ['minMargin', 'Infinity', 'Minimum net margin must be a number from 0 to 1, such as 0.05 for 5%.'],
    ['timezone', 'Mars/Olympus', '“Mars/Olympus” is not a timezone name. Use an IANA name such as Europe/London or UTC.'],
    ['timezone', 'europe/london', '“europe/london” is not a timezone name. Use an IANA name such as Europe/London or UTC.'],
    ['timezone', '+05:00', '“+05:00” is not a timezone name. Use an IANA name such as Europe/London or UTC.'],
    ['timezone', '', 'Enter a timezone, such as Europe/London or UTC.'],
  ]
  for (const [name, value, message] of cases) {
    await field[name](page).fill(value)
    await save(page).click()
    await expect(field[name](page)).toBeFocused()
    await expect(field[name](page)).toHaveAttribute('aria-invalid', 'true')
    await expect(page.locator(`#settings-${name}-error`)).toHaveText(message)
    await expect(field[name](page)).toHaveAttribute('aria-describedby', `settings-${name}-hint settings-${name}-error`)
    await field[name](page).fill(valuesOf(loaded)[name])
    await expect(page.locator(`#settings-${name}-error`)).toHaveCount(0)
  }
  expect(puts).toEqual([])
})

test('a saved default Horizon no longer advertised must be replaced before saving', async ({ page }) => {
  const unadvertised = { status: 200, body: { ...loaded, default_horizon_minutes: 60 } }
  const { puts } = await api(page, { '/api/preferences': unadvertised })
  await open(page)
  await expect(field.horizon(page)).toHaveValue('')
  const enabled = await field.horizon(page).locator('option:not([disabled])').evaluateAll(options => options.map(option => option.value))
  expect(enabled).toEqual(loaded.available_horizons.map(String))
  await save(page).click()
  await expect(field.horizon(page)).toBeFocused()
  await expect(page.locator('#settings-horizon-error')).toHaveText('Choose one of the Horizons Flip offers.')
  expect(puts).toEqual([])
})

test('the server’s 422 is shown at its field and as text, never markup', async ({ page }) => {
  const { puts } = await api(page, { 'PUT /api/preferences': fixtures.preferences_invalid })
  await open(page)
  await field.timezone(page).fill('<img src=x onerror=alert(190)>')
  await save(page).click()
  await expect(page.locator('#settings-timezone-error')).toContainText('<img src=x onerror=alert(190)>')
  expect(puts).toEqual([])
  await expect(page.locator('img')).toHaveCount(0)

  await field.timezone(page).fill('Europe/London')
  await save(page).click()
  const alert = page.getByRole('alert')
  await expect(alert.getByRole('heading', { name: 'Flip rejected these settings' })).toBeFocused()
  await expect(alert.getByText(`Flip said: ${fixtures.preferences_invalid.body.detail}`)).toBeVisible()
  await expect(page.locator('#settings-timezone-error')).toHaveText(`Flip rejected this value: ${fixtures.preferences_invalid.body.detail}`)
  await expect(form(page).getByText(`Preferences version ${loaded.version}`)).toBeVisible()
})

test('keyboard alone edits and saves', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name === 'mobile', 'touch devices have no Tab key')
  const { puts } = await api(page, { 'PUT /api/preferences': fixtures.preferences_saved })
  await open(page)
  await field.horizon(page).focus()
  await page.keyboard.press('Tab')
  await expect(field.members(page)).toBeFocused()
  await page.keyboard.press('Space')
  await expect(field.members(page)).not.toBeChecked()
  await field.timezone(page).focus()
  await page.keyboard.press('Enter')
  await expect.poll(() => puts.length).toBe(1)
  expect(puts[0].members).toBe(false)
})

test('a stale save in a second browser shows both sets of values and overwrites nothing', async ({ browser }) => {
  // One server, two browser contexts: both load version 3; the first saves.
  let server = fixtures.preferences
  const puts = []
  async function context() {
    const ctx = await browser.newContext()
    const page = await ctx.newPage()
    await page.route('**/api/**', async route => {
      const request = route.request()
      const path = new URL(request.url()).pathname
      if (path === '/api/me') return fulfill(route, fixtures.me)
      if (path === '/api/auth/csrf') return fulfill(route, fixtures.csrf)
      if (path !== '/api/preferences') return route.abort()
      if (request.method() === 'GET') return fulfill(route, server)
      const body = JSON.parse(request.postData())
      puts.push(body)
      if (body.version !== server.body.version) return fulfill(route, fixtures.preferences_conflict)
      server = body.version === loaded.version ? fixtures.preferences_saved : fixtures.preferences_resaved
      return fulfill(route, server)
    })
    return { ctx, page }
  }
  const first = await context()
  const second = await context()
  await open(first.page)
  await open(second.page)
  await expectFields(first.page, loaded)
  await expectFields(second.page, loaded)

  await edit(first.page, valuesOf(saved))
  await save(first.page).click()
  await expect(first.page.getByText(`Saved. Your preferences are now version ${saved.version}.`)).toBeVisible()

  const attempt = valuesOf(resaved)
  await edit(second.page, attempt)
  await save(second.page).click()
  const view = second.page.getByRole('alert').filter({ has: second.page.getByRole('heading', { name: 'Your settings changed elsewhere' }) })
  await expect(view.getByRole('heading')).toBeFocused()
  const table = view.getByRole('table')
  await expect(table.getByRole('columnheader', { name: `Saved now (version ${current.version})` })).toBeVisible()
  const row = name => table.getByRole('row').filter({ has: second.page.getByRole('rowheader', { name, exact: true }) })
  await expect(row('Timezone').getByRole('cell')).toHaveText([resaved.display.timezone, `${current.display.timezone} (differs)`])
  await expect(row('Theme').getByRole('cell')).toHaveText(['Light', 'Dark (differs)'])
  await expect(row('Blacklisted item ids').getByRole('cell')).toHaveText([resaved.blacklist_ids.join(', '), `${current.blacklist_ids.join(', ')} (differs)`])
  await expect(row('Default Horizon').getByRole('cell')).toHaveText(['4 h (240 minutes)', '8 h (480 minutes) (differs)'])

  // Nothing was overwritten: one refused PUT at version 3, no automatic
  // retry, and the form still holds the attempt.
  expect(puts.map(put => put.version)).toEqual([loaded.version, loaded.version])
  expect(server).toBe(fixtures.preferences_saved)
  await expect(second.page.getByLabel('Timezone')).toHaveValue(attempt.timezone)
  await expect(second.page.getByLabel('Blacklisted item ids')).toHaveValue(attempt.blacklist)
  await expect(form(second.page).getByText(`Preferences version ${current.version}`)).toBeVisible()

  // The reviewed attempt is resubmitted against the new version.
  await form(second.page).getByRole('button', { name: `Save my values over version ${current.version}` }).click()
  await expect(second.page.getByText(`Saved. Your preferences are now version ${resaved.version}.`)).toBeVisible()
  expect(puts[2]).toEqual(putBody(resaved, current))
  await expect(view).toHaveCount(0)
  await expectFields(second.page, resaved)

  await first.ctx.close()
  await second.ctx.close()
})

test('after a conflict the saved values can be taken instead, discarding the attempt only on request', async ({ page }) => {
  const { answers, puts } = await api(page, { 'PUT /api/preferences': fixtures.preferences_conflict })
  await open(page)
  answers['/api/preferences'] = fixtures.preferences_current
  await edit(page, valuesOf(resaved))
  await save(page).click()
  await expect(page.getByRole('heading', { name: 'Your settings changed elsewhere' })).toBeFocused()
  await expect(page.getByLabel('Timezone')).toHaveValue(resaved.display.timezone)
  await page.getByRole('button', { name: 'Use the saved values instead' }).click()
  await expect(page.getByRole('heading', { name: 'Your settings changed elsewhere' })).toHaveCount(0)
  await expectFields(page, current)
  expect(puts).toHaveLength(1)
})

test('a conflict whose current values cannot be loaded keeps the attempt and offers a retry', async ({ page }) => {
  const { answers, puts } = await api(page, { 'PUT /api/preferences': fixtures.preferences_conflict })
  await open(page)
  answers['/api/preferences'] = route => route.abort('internetdisconnected')
  await edit(page, valuesOf(resaved))
  await save(page).click()
  await expect(page.getByText(/The settings saved now could not be loaded/)).toBeVisible()
  await expect(save(page)).toBeDisabled()
  await expect(page.getByLabel('Timezone')).toHaveValue(resaved.display.timezone)
  answers['/api/preferences'] = fixtures.preferences_current
  await page.getByRole('button', { name: 'Try again' }).click()
  await expect(page.getByRole('columnheader', { name: `Saved now (version ${current.version})` })).toBeVisible()
  await expect(save(page)).toBeEnabled()
  expect(puts).toHaveLength(1)
})

test('the system theme applies until the Account’s preferences load, then the chosen one', async ({ page }) => {
  await page.emulateMedia({ colorScheme: 'light' })
  const preferences = held(fixtures.preferences_saved)
  await api(page, { '/api/preferences': preferences.handle })
  await page.goto('/settings')
  await preferences.reached
  expect(await theme(page)).toBeNull()
  expect(await canvas(page)).toBe(lightCanvas)
  preferences.release()
  await expect(form(page)).toBeVisible()
  await expect.poll(() => theme(page)).toBe('dark')
  expect(await canvas(page)).toBe(darkCanvas)
})

test('System follows prefers-color-scheme, and a saved theme applies at once', async ({ page }) => {
  await page.emulateMedia({ colorScheme: 'dark' })
  await api(page, { 'PUT /api/preferences': { status: 200, body: { ...saved, display: { theme: 'light', timezone: saved.display.timezone } } } })
  await open(page)
  expect(loaded.display.theme).toBe('system')
  expect(await theme(page)).toBeNull()
  expect(await canvas(page)).toBe(darkCanvas)
  await page.emulateMedia({ colorScheme: 'light' })
  await expect.poll(() => canvas(page)).toBe(lightCanvas)

  await field.theme(page).selectOption('light')
  await save(page).click()
  await expect.poll(() => theme(page)).toBe('light')
  await page.emulateMedia({ colorScheme: 'dark' })
  expect(await canvas(page)).toBe(lightCanvas)
})

test('the selected timezone formats timestamps on the settings and trading pages, keeping the instant', async ({ page }) => {
  const { answers } = await api(page, { '/api/recommendations': workspace.recommendations })
  await open(page)
  const zone = loaded.display.timezone
  await expect(form(page).locator('time')).toHaveText(await formatted(page, loaded.updated_at_ms, zone, 'short'))

  // The save adopts America/New_York; the page's own time follows at once.
  answers['PUT /api/preferences'] = fixtures.preferences_saved
  answers['/api/preferences'] = fixtures.preferences_saved
  await edit(page, valuesOf(saved))
  await save(page).click()
  await expect(form(page).locator('time')).toHaveText(await formatted(page, saved.updated_at_ms, saved.display.timezone, 'short'))

  // The trading workspace shows its run's times in the same zone.
  await page.getByRole('link', { name: 'Workspace', exact: true }).click()
  await page.getByLabel('Spendable gold').fill('10000000')
  await page.getByLabel('Active Offers').fill('[]')
  await page.getByLabel('Free Slots').fill('8')
  await page.getByRole('button', { name: 'Get Recommendations' }).click()
  const scored = page.locator('.run-facts .fact').filter({ hasText: 'Scored at' }).locator('time')
  await expect(scored).toHaveAttribute('datetime', new Date(run.score_generated_at_ms).toISOString())
  await expect(scored).toHaveText(await formatted(page, run.score_generated_at_ms, saved.display.timezone))
  const requested = page.locator('.run-facts .fact').filter({ hasText: 'Requested at' }).locator('time')
  await expect(requested).toHaveText(await formatted(page, run.requested_at_ms, saved.display.timezone))
  expect(await formatted(page, run.score_generated_at_ms, saved.display.timezone)).not.toBe(await formatted(page, run.score_generated_at_ms, 'UTC'))
})

test('an Account change drops the previous Account’s theme before the next one’s loads', async ({ page }) => {
  await page.emulateMedia({ colorScheme: 'light' })
  const { answers } = await api(page, { '/api/preferences': fixtures.preferences_saved, '/api/auth/logout': session.logout, '/api/auth/login': session.login })
  await open(page)
  await expect.poll(() => theme(page)).toBe('dark')

  await page.getByRole('button', { name: 'Log out' }).click()
  await expect(page.getByRole('heading', { name: 'Sign in to continue' })).toBeVisible()
  expect(await theme(page)).toBeNull()
  expect(await canvas(page)).toBe(lightCanvas)

  const next = held(fixtures.preferences_other)
  answers['/api/me'] = fixtures.me_other
  answers['/api/preferences'] = next.handle
  await page.getByLabel('Email address').fill(fixtures.me_other.body.user.email)
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await next.reached
  expect(await theme(page)).toBeNull()
  next.release()
  await expect.poll(() => theme(page)).toBe(other.display.theme)
})

test('a pending Account sees verification guidance and no preferences request', async ({ page, apiRequests }) => {
  await api(page, { '/api/me': session.me_pending })
  await page.goto('/settings')
  await expect(page.getByRole('heading', { name: 'Verify your email' })).toBeVisible()
  expect(paths(apiRequests)).not.toContain('/api/preferences')
})

test('the settings page fits the viewport without horizontal scrolling', async ({ page }) => {
  await api(page, { 'PUT /api/preferences': fixtures.preferences_conflict, '/api/preferences': fixtures.preferences })
  await open(page)
  const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)
  expect(await fits()).toBe(true)
  await edit(page, valuesOf(resaved))
  await save(page).click()
  await expect(page.getByRole('table')).toBeVisible()
  expect(await fits()).toBe(true)
})

test('Settings is reachable from the account navigation', async ({ page }) => {
  await api(page, { '/api/preferences': fixtures.preferences, '/api/recommendations': workspace.recommendations })
  await page.goto('/')
  await page.getByRole('link', { name: 'Settings', exact: true }).click()
  await expect(page).toHaveURL(/\/settings$/)
  await expect(form(page)).toBeVisible()
})

async function expectLocked(page, locked) {
  for (const name of Object.keys(field)) {
    if (locked) await expect(field[name](page)).toBeDisabled()
    else await expect(field[name](page)).toBeEnabled()
  }
}

test('every control is disabled while a save is pending, so the response cannot discard later edits', async ({ page }) => {
  const pending = held(fixtures.preferences_saved)
  await api(page, { 'PUT /api/preferences': pending.handle })
  await open(page)
  await edit(page, valuesOf(saved))
  await save(page).click()
  await pending.reached
  await expectLocked(page, true)
  await expect(form(page).getByRole('button', { name: 'Saving…' })).toBeDisabled()
  pending.release()
  await expect(page.getByRole('status').filter({ hasText: `Saved. Your preferences are now version ${saved.version}.` })).toBeVisible()
  await expectLocked(page, false)
  await expectFields(page, saved)
})

test('every control stays disabled through a conflict refetch, so the form matches the attempt shown', async ({ page }) => {
  const refetch = held(fixtures.preferences_current)
  const { answers } = await api(page, { 'PUT /api/preferences': fixtures.preferences_conflict })
  await open(page)
  answers['/api/preferences'] = refetch.handle
  await edit(page, valuesOf(resaved))
  await save(page).click()
  await refetch.reached
  await expectLocked(page, true)
  await expect(page.getByRole('button', { name: 'Use the saved values instead' })).toHaveCount(0)
  refetch.release()
  await expect(page.getByRole('columnheader', { name: `Saved now (version ${current.version})` })).toBeVisible()
  await expectLocked(page, false)
  await expect(field.timezone(page)).toHaveValue(resaved.display.timezone)
  await expect(field.minProfit(page)).toHaveValue(String(resaved.min_profit_per_slot))
})
