import { expect, fulfill, held, loadFixtures, paths, test } from './support.js'

// The Offer ledger at /history (issue #188). Every /api/** response is a live
// server response recorded by e2e/cli_web_ledger_test.go
// (ledger-responses.json) or, for the signed-out case,
// e2e/cli_web_session_shell_test.go (session-responses.json); see support.js.
// Regenerate them there with -update; never edit them by hand.
const fixtures = loadFixtures('ledger-responses')
const session = loadFixtures('session-responses')
// The page's derived views (issue #189) read their own recorded responses;
// here they answer with an empty history, and history.pw.js covers them.
const history = loadFixtures('history-responses')
const offers = fixtures.offers.body
const foreign = fixtures.offers_other.body
const origin = 'http://127.0.0.1:5174'

const header = page => page.locator('header.masthead')
const body = page => page.locator('.shell-body')
const table = page => page.getByRole('region', { name: 'Offer ledger table' })
const rows = page => table(page).locator('tbody tr')
const row = (page, uuid) => rows(page).filter({ hasText: uuid })
const refresh = page => page.getByRole('button', { name: 'Refresh' })
const status = page => page.locator('.refresh-status')
const offersPanel = page => page.locator('[data-panel="offers"]')
const received = page => offersPanel(page).locator('.received time')

const counts = new Intl.NumberFormat('en-US')
const gp = value => `${counts.format(value)} gp`

// The owned reads a refresh round may send; nothing else.
const ownedReads = new Set(['/api/offers', '/api/flips', '/api/timeseries', '/api/top-items'])

// api answers each API path from the named fixtures; answers may be changed
// mid-test, and a function answers with its own route handling. Every PUT is
// recorded with its path, CSRF header and exact body.
function api(page, answers = {}) {
  const current = {
    '/api/me': fixtures.me, '/api/auth/csrf': fixtures.csrf, '/api/offers': fixtures.offers,
    '/api/flips': history.flips_empty, '/api/timeseries': history.timeseries_empty, '/api/top-items': history.top_items_empty,
    ...answers,
  }
  const puts = []
  page.route('**/api/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (request.method() === 'PUT') {
      puts.push({ path, csrf: await request.headerValue('x-csrf-token'), body: request.postData() })
      const answer = current[`PUT ${path}`]
      if (!answer) return route.abort()
      return typeof answer === 'function' ? answer(route) : fulfill(route, answer)
    }
    const answer = current[path]
    if (!answer) return route.abort()
    return typeof answer === 'function' ? answer(route) : fulfill(route, answer)
  })
  return { answers: current, puts }
}

async function open(page) {
  await page.goto('/history')
  await expect(table(page)).toBeVisible()
}

test('anonymous direct navigation ends on sign-in with /history as the return path', async ({ page, apiRequests }) => {
  api(page, { '/api/me': session.me_anonymous })
  await page.goto('/history')
  await expect(page).toHaveURL(`${origin}/login?return_to=${encodeURIComponent('/history')}`)
  await expect(page.getByRole('heading', { name: 'Sign in to continue' })).toBeVisible()
  expect(paths(apiRequests).every(path => path === '/api/me')).toBe(true)
})

test('a pending Account sees verification guidance and never reads the ledger', async ({ page, apiRequests }) => {
  api(page, { '/api/me': fixtures.me_pending })
  await page.goto('/history')
  await expect(body(page).getByRole('heading', { name: 'Verify your email' })).toBeVisible()
  await expect(body(page).getByText(fixtures.me_pending.body.user.email)).toBeVisible()
  await expect(table(page)).toHaveCount(0)
  expect(paths(apiRequests)).not.toContain('/api/offers')
})

test('every owned Offer renders as received, with nulls and milliseconds explicit and no foreign row', async ({ page }) => {
  api(page)
  await open(page)
  await expect(rows(page)).toHaveCount(offers.length)
  for (const [index, offer] of offers.entries()) {
    const cells = rows(page).nth(index).locator('th, td')
    await expect(cells.nth(0).locator('.ledger-item')).toHaveText(offer.item_name)
    await expect(cells.nth(0)).toContainText(`Item ${offer.item_id}`)
    await expect(cells.nth(0).locator('.ledger-uuid')).toHaveText(offer.uuid)
    await expect(cells.nth(1)).toHaveText(offer.is_buy ? 'Buy' : 'Sell')
    await expect(cells.nth(2)).toHaveText(offer.state)
    await expect(cells.nth(3)).toHaveText(gp(offer.price))
    await expect(cells.nth(4)).toHaveText(`${counts.format(offer.qty_filled)} / ${counts.format(offer.qty_total)}`)
    await expect(cells.nth(5)).toHaveText(offer.spent === null ? 'Not recorded' : gp(offer.spent))
    await expect(cells.nth(6)).toHaveText(offer.slot === null ? 'Not recorded' : String(offer.slot))
    for (const [cell, ms] of [[7, offer.posted_at_ms], [8, offer.completed_at_ms], [9, offer.imported_at_ms]]) {
      if (ms === null) {
        await expect(cells.nth(cell)).toHaveText('Not recorded')
        await expect(cells.nth(cell).locator('time')).toHaveCount(0)
      } else {
        // The ISO value keeps the milliseconds, and so does the visible text.
        await expect(cells.nth(cell).locator('time')).toHaveAttribute('datetime', new Date(ms).toISOString())
        await expect(cells.nth(cell).locator('time')).toContainText(String(ms % 1000).padStart(3, '0'))
      }
    }
    await expect(cells.nth(10).locator('.override-current')).toHaveText(offer.override === null ? 'Automatic' : { not_flip: 'Not a flip', force_flip: 'Force flip' }[offer.override])
  }

  // The other Account's rows -- including its own row under a shared uuid --
  // never appear.
  const mine = new Set(offers.map(offer => `${offer.uuid}:${offer.item_name}`))
  const theirs = foreign.filter(offer => !mine.has(`${offer.uuid}:${offer.item_name}`))
  expect(theirs.length).toBeGreaterThan(0)
  for (const offer of theirs) await expect(body(page).getByText(offer.item_name, { exact: true })).toHaveCount(0)
})

test('an item name with markup stays text', async ({ page }) => {
  api(page)
  await open(page)
  const markup = offers.find(offer => offer.item_name.includes('<'))
  expect(markup).toBeTruthy()
  await expect(row(page, markup.uuid).locator('.ledger-item')).toHaveText(markup.item_name)
  await expect(body(page).locator('img')).toHaveCount(0)
})

test('setting and clearing an override sends a CSRF-protected PUT and reloads the ledger', async ({ page, apiRequests }) => {
  const set = fixtures.override_set.body
  const { answers, puts } = api(page, { [`PUT /api/overrides/${set.uuid}`]: fixtures.override_set })
  await open(page)
  const target = row(page, set.uuid)
  await expect(target.locator('.override-current')).toHaveText('Automatic')

  const before = paths(apiRequests).length
  answers['/api/offers'] = fixtures.offers_after_set
  await target.getByRole('button', { name: 'Force flip' }).click()
  await expect(target.locator('.override-current')).toHaveText('Force flip')
  await expect(target.getByRole('button', { name: 'Force flip' })).toHaveAttribute('aria-pressed', 'true')
  await expect(target.getByRole('status')).toHaveText('Override saved.')
  expect(puts).toEqual([{ path: `/api/overrides/${set.uuid}`, csrf: fixtures.csrf.body.csrf_token, body: '{"override":"force_flip"}' }])
  expect(paths(apiRequests).slice(before)).toContain('/api/offers')

  // Pressing the active choice clears it.
  answers[`PUT /api/overrides/${set.uuid}`] = fixtures.override_cleared
  answers['/api/offers'] = fixtures.offers
  await target.getByRole('button', { name: 'Force flip' }).click()
  await expect(target.locator('.override-current')).toHaveText('Automatic')
  await expect(target.getByRole('button', { name: 'Force flip' })).toHaveAttribute('aria-pressed', 'false')
  await expect(target.getByRole('status')).toHaveText('Override cleared.')
  expect(puts[1]).toEqual({ path: `/api/overrides/${set.uuid}`, csrf: fixtures.csrf.body.csrf_token, body: '{"override":null}' })
})

test('an override on an Offer Flip no longer holds says so and changes nothing', async ({ page }) => {
  const set = fixtures.override_set.body
  api(page, { [`PUT /api/overrides/${set.uuid}`]: fixtures.override_not_found })
  await open(page)
  const target = row(page, set.uuid)
  await target.getByRole('button', { name: 'Not a flip' }).click()
  await expect(target.getByRole('alert')).toContainText('no longer has this Offer')
  await expect(target.locator('.override-current')).toHaveText('Automatic')
})

test('overrides work from the keyboard', async ({ page }) => {
  const set = fixtures.override_set.body
  const { answers, puts } = api(page, { [`PUT /api/overrides/${set.uuid}`]: fixtures.override_set })
  await open(page)
  answers['/api/offers'] = fixtures.offers_after_set
  await row(page, set.uuid).getByRole('button', { name: 'Force flip' }).focus()
  await page.keyboard.press('Enter')
  await expect(row(page, set.uuid).locator('.override-current')).toHaveText('Force flip')
  expect(puts).toHaveLength(1)
})

test('Refresh re-reads only the owned history APIs', async ({ page, apiRequests }) => {
  api(page)
  await open(page)
  await expect(refresh(page)).toBeEnabled()
  const before = apiRequests.length
  await refresh(page).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  const during = apiRequests.slice(before)
  expect(during.length).toBeGreaterThan(0)
  // The graph alone names the zone its days are read in; with no preferences
  // answered here that is the browser's.
  const zone = await page.evaluate(() => Intl.DateTimeFormat().resolvedOptions().timeZone)
  for (const request of during) {
    const url = new URL(request.url())
    expect(request.method()).toBe('GET')
    expect(ownedReads.has(url.pathname), url.pathname).toBe(true)
    expect(url.search).toBe(url.pathname === '/api/timeseries' ? `?tz=${encodeURIComponent(zone)}` : '')
    expect(request.postData()).toBeNull()
    expect(url.pathname).not.toContain('import')
  }
  // support.js holds every request to: no Authorization header.
})

test('success updates last received; a failed refresh keeps the data labelled stale until one succeeds', async ({ page }) => {
  const first = Date.UTC(2026, 9, 5, 12, 0, 0, 250)
  const second = first + 90_000
  await page.clock.setFixedTime(first)
  const { answers } = api(page)
  await open(page)
  await expect(received(page)).toHaveAttribute('datetime', new Date(first).toISOString())

  await page.clock.setFixedTime(second)
  await refresh(page).click()
  await expect(received(page)).toHaveAttribute('datetime', new Date(second).toISOString())
  await expect(status(page)).toHaveText('All views refreshed.')

  answers['/api/offers'] = route => route.abort('internetdisconnected')
  await page.clock.setFixedTime(second + 60_000)
  await refresh(page).click()
  await expect(page.locator('.stale-badge')).toHaveCount(1)
  await expect(offersPanel(page).locator('.stale-badge')).toHaveText('Stale')
  await expect(offersPanel(page).locator('.stale-note')).toContainText('could not be reached')
  await expect(status(page)).toHaveText('Refresh partly failed. Stale: Offers.')
  await expect(received(page)).toHaveAttribute('datetime', new Date(second).toISOString())
  await expect(rows(page)).toHaveCount(offers.length)

  answers['/api/offers'] = fixtures.offers
  await refresh(page).click()
  await expect(page.locator('.stale-badge')).toHaveCount(0)
  await expect(received(page)).toHaveAttribute('datetime', new Date(second + 60_000).toISOString())
})

test('Refresh is disabled while a round is in flight', async ({ page }) => {
  const { answers } = api(page)
  await open(page)
  const pending = held(fixtures.offers)
  answers['/api/offers'] = pending.handle
  await refresh(page).click()
  await pending.reached
  await expect(page.getByRole('button', { name: 'Refreshing…' })).toBeDisabled()
  await expect(rows(page).first().getByRole('button', { name: 'Force flip' })).toBeDisabled()
  pending.release()
  await expect(refresh(page)).toBeEnabled()
})

test('a lost connection before anything loaded offers a working retry', async ({ page }) => {
  const { answers } = api(page, { '/api/offers': route => route.abort('internetdisconnected') })
  await page.goto('/history')
  const alert = page.getByRole('alert')
  await expect(alert.getByRole('heading', { name: 'Connection lost' })).toBeVisible()
  await expect(table(page)).toHaveCount(0)
  answers['/api/offers'] = fixtures.offers
  await alert.getByRole('button', { name: 'Retry' }).click()
  await expect(rows(page)).toHaveCount(offers.length)
  await expect(status(page)).toHaveText('All views refreshed.')
})

test('an unreadable ledger is an error, never an empty Portfolio', async ({ page }) => {
  const broken = { status: 200, body: offers.map(offer => ({ ...offer, uuid: undefined })) }
  api(page, { '/api/offers': broken })
  await page.goto('/history')
  await expect(page.getByRole('alert').getByRole('heading', { name: 'Offers could not be loaded' })).toBeVisible()
  await expect(page.getByText(/no Offers yet/)).toHaveCount(0)
})

test('an empty Portfolio is a valid state', async ({ page }) => {
  api(page, { '/api/offers': fixtures.offers_empty })
  await page.goto('/history')
  await expect(page.getByText('Your Portfolio has no Offers yet.', { exact: false })).toBeVisible()
  await expect(table(page)).toHaveCount(0)
  await expect(page.getByRole('alert')).toHaveCount(0)
  await expect(received(page)).toHaveCount(1)
  await expect(status(page)).toHaveText('All views refreshed.')
})

test('the History link opens the ledger from the workspace and back', async ({ page }) => {
  api(page, { '/api/preferences': route => route.abort() })
  await page.goto('/account')
  await header(page).getByRole('link', { name: 'History' }).click()
  await expect(page).toHaveURL(`${origin}/history`)
  await expect(table(page)).toBeVisible()
  await page.goBack()
  await expect(page).toHaveURL(`${origin}/account`)
  await page.goForward()
  await expect(table(page)).toBeVisible()
})

test('the page does not overflow the viewport; the ledger scrolls inside its own region', async ({ page }) => {
  api(page)
  await open(page)
  // A phone browser zooms out to fit a page that overflows, which widens
  // innerWidth itself, so hold the layout to the device's own width.
  const { width } = page.viewportSize()
  const layout = await page.evaluate(() => ({ inner: innerWidth, scroll: document.documentElement.scrollWidth }))
  expect(layout).toEqual({ inner: width, scroll: width })
  await expect(table(page)).toHaveAttribute('tabindex', '0')
  const region = await table(page).evaluate(element => ({ client: element.clientWidth, scroll: element.scrollWidth }))
  expect(region.client).toBeLessThan(width)
})
