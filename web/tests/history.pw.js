import { expect, fulfill, held, loadFixtures, paths, test } from './support.js'

// The history page's Flip Log, daily profit and cashflow graph, and Top
// Earners (issue #189). Every /api/** response is a live server response
// recorded by e2e/cli_web_history_views_test.go (history-responses.json); see
// support.js. Regenerate it there with -update; never edit it by hand.
//
// The recorded series are America/New_York's days, and so is this browser's
// zone, which the page falls back to (and sends as tz) until, or unless, the
// Account's own zone is known. Days follow the Account's display timezone,
// not the browser's (issue #219): the tests that give the Account another zone
// answer /api/preferences with the recorded Tokyo and London preferences.
test.use({ timezoneId: 'America/New_York' })

const fixtures = loadFixtures('history-responses')
const flips = fixtures.flips.body
const series = fixtures.timeseries.body
const top = fixtures.top_items.body
const origin = 'http://127.0.0.1:5174'
const historyReads = ['/api/flips', '/api/timeseries', '/api/top-items']
const browserZone = 'America/New_York'
const order = (a, b) => historyReads.indexOf(a.path) - historyReads.indexOf(b.path)

// The custom range "2026-03-07 to 2026-03-09" the Go journey recorded, as the
// half-open interval of New York instants: local midnight of the first day
// (EST) to local midnight after the last (EDT, after 2026-03-08's change).
const rangeStart = Date.parse('2026-03-07T00:00:00-05:00')
const rangeEnd = Date.parse('2026-03-10T00:00:00-04:00')
const now = Date.parse('2026-03-12T12:00:00-04:00')

const counts = new Intl.NumberFormat('en-US')
const gp = value => `${counts.format(value)} gp`
const signed = value => `${value > 0 ? '+' : ''}${gp(value)}`
const sum = (list, key) => list.reduce((total, entry) => total + entry[key], 0)

const panel = (page, name) => page.locator(`[data-panel="${name}"]`)
const flipLog = page => panel(page, 'flips')
const graph = page => panel(page, 'timeseries')
const earners = page => panel(page, 'topItems')
const ledger = page => panel(page, 'offers')
const refresh = page => page.getByRole('button', { name: 'Refresh' })
const status = page => page.locator('.refresh-status')
const header = page => page.locator('header.masthead')
const flipTotal = page => flipLog(page).locator('.flip-total .gain, .flip-total .loss')
const graphTotal = page => graph(page).locator('.graph-flip-total')
const topTotal = page => earners(page).locator('.top-total .gain, .top-total .loss')
const unrecognized = (page, label) => graph(page).locator('.unrecognized div').filter({ hasText: label }).locator('dd')

// api answers each API path from the named fixtures; answers may be changed
// mid-test, and a function answers with its own route handling.
function api(page, answers = {}) {
  const current = {
    '/api/me': fixtures.me, '/api/auth/csrf': fixtures.csrf, '/api/offers': fixtures.offers,
    '/api/flips': fixtures.flips, '/api/timeseries': fixtures.timeseries, '/api/top-items': fixtures.top_items,
    ...answers,
  }
  page.route('**/api/**', route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    const answer = current[request.method() === 'GET' ? path : `${request.method()} ${path}`]
    if (!answer) return route.abort()
    return typeof answer === 'function' ? answer(route) : fulfill(route, answer)
  })
  return current
}

// afterOverride answers every read as the server did once the Fire rune
// sell was marked not a flip.
function afterOverride(answers) {
  Object.assign(answers, {
    '/api/offers': fixtures.offers_after_override, '/api/flips': fixtures.flips_after_override,
    '/api/timeseries': fixtures.timeseries_after_override, '/api/top-items': fixtures.top_items_after_override,
  })
}

async function open(page) {
  await page.goto('/history')
  await expect(status(page)).toHaveText('All views refreshed.')
}

// expected is the read the page sends for path under query: the graph's carries
// the zone its days are read in, the other two never do.
const expected = (path, query = {}, zone = browserZone) => ({ path, query: path === '/api/timeseries' ? { ...query, tz: zone } : query })

// reads lists the history reads sent since index, as { path, query }.
const reads = (requests, index = 0) => requests.slice(index)
  .map(request => new URL(request.url()))
  .filter(url => historyReads.includes(url.pathname))
  .map(url => ({ path: url.pathname, query: Object.fromEntries(url.searchParams) }))

// standing is the Flip Log's standing time, written the way the page writes it.
function standing(ms) {
  const minutes = Math.round(ms / 60_000)
  const days = Math.floor(minutes / 1440)
  const hours = Math.floor((minutes % 1440) / 60)
  const parts = []
  if (days) parts.push(`${days}d`)
  if (hours) parts.push(`${hours}h`)
  if (minutes % 60 || parts.length === 0) parts.push(`${minutes % 60}m`)
  return parts.join(' ')
}

async function expectAgreement(page, total) {
  await expect(flipTotal(page)).toHaveText(signed(total))
  await expect(graphTotal(page)).toHaveText(signed(total))
  await expect(topTotal(page)).toHaveText(signed(total))
}

test('the Flip Log renders every item and lot as received, nulls explicit', async ({ page }) => {
  api(page)
  await open(page)
  await expect(flipLog(page).locator('.flip-total')).toContainText(`Total profit ${signed(flips.totals.profit)}`)
  await expect(flipLog(page).locator('.flip-total')).toContainText(`tax paid ${gp(flips.totals.tax)}`)
  const groups = flipLog(page).locator('tbody')
  await expect(groups).toHaveCount(flips.items.length)
  let nullStanding = 0
  for (const [index, item] of flips.items.entries()) {
    const group = groups.nth(index)
    const toggle = group.getByRole('button', { name: item.item_name })
    await expect(toggle).toHaveAttribute('aria-expanded', 'false')
    await expect(group.locator('.flip-item td')).toHaveText(signed(item.profit))
    await expect(group.locator('.flip-lot')).toHaveCount(0)
    await toggle.click()
    await expect(toggle).toHaveAttribute('aria-expanded', 'true')
    const lots = group.locator('.flip-lot')
    await expect(lots).toHaveCount(item.lots.length)
    for (const [lotIndex, lot] of item.lots.entries()) {
      const cells = lots.nth(lotIndex).locator('td')
      await expect(cells.nth(0)).toHaveText(gp(lot.buy_price))
      await expect(cells.nth(1)).toHaveText(gp(lot.sell_price))
      await expect(cells.nth(2)).toHaveText(counts.format(lot.qty))
      if (lot.buy_posted_at_ms === null) await expect(cells.nth(3)).toHaveText('Not recorded')
      else await expect(cells.nth(3).locator('time')).toHaveAttribute('datetime', new Date(lot.buy_posted_at_ms).toISOString())
      await expect(cells.nth(4).locator('time')).toHaveAttribute('datetime', new Date(lot.sell_completed_at_ms).toISOString())
      if (lot.standing_ms === null) nullStanding++
      await expect(cells.nth(5)).toHaveText(lot.standing_ms === null ? 'Not recorded' : standing(lot.standing_ms))
      await expect(cells.nth(6)).toHaveText(signed(lot.profit))
    }
  }
  expect(nullStanding).toBeGreaterThan(0)
})

test('Top Earners renders every item, with a null ratio read as such and sorted last', async ({ page }) => {
  api(page)
  await open(page)
  const rows = earners(page).locator('tbody tr')
  await expect(rows).toHaveCount(top.items.length)
  const nulls = top.items.filter(item => item.roi === null)
  expect(nulls.length).toBeGreaterThan(0)
  for (const [index, item] of top.items.entries()) {
    const row = rows.nth(index)
    await expect(row.locator('.ledger-item')).toHaveText(item.item_name)
    await expect(row.locator('td').nth(0)).toHaveText(signed(item.profit))
    if (item.roi === null) await expect(row.locator('td').nth(1)).toHaveText('No buy cost')
    else await expect(row.locator('td').nth(1)).toHaveText(`${item.roi > 0 ? '+' : ''}${(item.roi * 100).toFixed(1)}%`)
    await expect(row.locator('td').nth(3)).toHaveText(counts.format(item.qty))
    await expect(row.locator('td').nth(4)).toHaveText(counts.format(item.lot_count))
    if (item.lot_count < 5) await expect(row.locator('.history-badge')).toHaveText('Low volume')
    else await expect(row.locator('.history-badge')).toHaveCount(0)
  }

  for (const direction of ['descending', 'ascending']) {
    await earners(page).getByRole('button', { name: 'ROI' }).click()
    await expect(earners(page).locator('th', { hasText: 'ROI' })).toHaveAttribute('aria-sort', direction)
    await expect(rows.last().locator('.ledger-item')).toHaveText(nulls.at(-1).item_name)
  }
})

test('the graph plots every day and keeps the unknown-time totals apart', async ({ page }) => {
  api(page)
  await open(page)
  const chart = graph(page).getByRole('img')
  await expect(chart).toBeVisible()
  await expect(chart.locator('circle')).toHaveCount(series.days.length * 3)
  await expect(graphTotal(page)).toHaveText(signed(sum(series.days, 'flip_profit')))
  await expect(graph(page).locator('.graph-totals div').filter({ hasText: 'Non-flip income' }).locator('dd')).toHaveText(gp(sum(series.days, 'non_flip_income')))
  await expect(graph(page).locator('.graph-totals div').filter({ hasText: 'Non-flip spend' }).locator('dd')).toHaveText(gp(sum(series.days, 'non_flip_spend')))
  expect(series.unrecognized_income).toBeGreaterThan(0)
  expect(series.unrecognized_spend).toBeGreaterThan(0)
  await expect(unrecognized(page, 'Unrecognized income')).toHaveText(gp(series.unrecognized_income))
  await expect(unrecognized(page, 'Unrecognized spend')).toHaveText(gp(series.unrecognized_spend))

  // Series toggle and cumulative view redraw the chart in place.
  await graph(page).getByRole('checkbox', { name: 'Non-flip spend' }).uncheck()
  await expect(chart.locator('circle')).toHaveCount(series.days.length * 2)
  await graph(page).getByRole('button', { name: 'Cumulative' }).click()
  await expect(graph(page).getByRole('button', { name: 'Cumulative' })).toHaveAttribute('aria-pressed', 'true')
  await expect(chart).toHaveAttribute('aria-label', /^Cumulative flip profit, non-flip income/)
})

test('the views agree on realized profit', async ({ page }) => {
  api(page)
  await open(page)
  expect(sum(series.days, 'flip_profit')).toBe(flips.totals.profit)
  expect(sum(top.items, 'profit')).toBe(flips.totals.profit)
  await expectAgreement(page, flips.totals.profit)
})

test('history reads send only start_ms and end_ms, and item for flips alone', async ({ page, apiRequests }) => {
  await page.clock.setFixedTime(now)
  const answers = api(page)
  await open(page)
  for (const read of reads(apiRequests)) expect(read).toEqual(expected(read.path))

  // A preset is the last N days, today included.
  let before = apiRequests.length
  await page.getByRole('button', { name: '7 days' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  const weekStart = String(Date.parse('2026-03-06T00:00:00-05:00'))
  expect(reads(apiRequests, before).sort(order)).toEqual(historyReads.map(path => expected(path, { start_ms: weekStart })))

  // A custom range of calendar days is the half-open interval of instants.
  answers['/api/flips'] = fixtures.flips_range
  answers['/api/timeseries'] = fixtures.timeseries_range
  answers['/api/top-items'] = fixtures.top_items_range
  before = apiRequests.length
  await page.getByLabel('From', { exact: true }).fill('2026-03-07')
  await page.getByLabel('To', { exact: true }).fill('2026-03-09')
  await page.getByRole('button', { name: 'Apply range' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  const bounds = { start_ms: String(rangeStart), end_ms: String(rangeEnd) }
  expect(reads(apiRequests, before).sort(order)).toEqual(historyReads.map(path => expected(path, bounds)))
  await expect(graph(page).getByRole('img').locator('circle')).toHaveCount(fixtures.timeseries_range.body.days.length * 3)
  await expect(flipLog(page).locator('tbody')).toHaveCount(fixtures.flips_range.body.items.length)
  await expectAgreement(page, fixtures.flips_range.body.totals.profit)

  // The item is exact, and narrows the Flip Log alone.
  answers['/api/flips'] = fixtures.flips_item
  before = apiRequests.length
  await page.getByLabel(/^Item/).fill('Fire rune')
  await page.getByRole('button', { name: 'Apply item' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  expect(reads(apiRequests, before).sort(order)).toEqual([
    expected('/api/flips', { item: 'Fire rune', ...bounds }),
    expected('/api/timeseries', bounds),
    expected('/api/top-items', bounds),
  ])
  await expect(flipLog(page).locator('tbody')).toHaveCount(1)
  await expect(earners(page).locator('tbody tr')).toHaveCount(fixtures.top_items_range.body.items.length)

  for (const request of apiRequests) {
    const url = new URL(request.url())
    expect(url.searchParams.has('start'), url.href).toBe(false)
    expect(url.searchParams.has('end'), url.href).toBe(false)
    if (url.pathname === '/api/offers') expect(url.search).toBe('')
  }
})

test('an invalid custom range is refused before anything is read', async ({ page, apiRequests }) => {
  api(page)
  await open(page)
  const before = apiRequests.length
  await page.getByLabel('From', { exact: true }).fill('2026-03-09')
  await page.getByLabel('To', { exact: true }).fill('2026-03-07')
  await page.getByRole('button', { name: 'Apply range' }).click()
  await expect(page.locator('.filter-problem')).toHaveText('The start date must be on or before the end date.')
  await expect(page.getByLabel('From', { exact: true })).toHaveAttribute('aria-invalid', 'true')
  expect(apiRequests.length).toBe(before)
  await expect(page.getByRole('button', { name: 'All', exact: true })).toHaveAttribute('aria-pressed', 'true')
})

test('one Refresh updates all four views together, and they still agree', async ({ page, apiRequests }) => {
  await page.clock.setFixedTime(now)
  const answers = api(page)
  await open(page)
  await expectAgreement(page, flips.totals.profit)

  afterOverride(answers)
  await page.clock.setFixedTime(now + 60_000)
  const before = apiRequests.length
  await refresh(page).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  expect(paths(apiRequests.slice(before)).sort()).toEqual(['/api/flips', '/api/offers', '/api/timeseries', '/api/top-items'])

  const after = fixtures.flips_after_override.body
  await expectAgreement(page, after.totals.profit)
  await expect(flipLog(page).getByRole('button', { name: 'Fire rune' })).toHaveCount(0)
  await expect(earners(page).getByText('Fire rune', { exact: true })).toHaveCount(0)
  await expect(ledger(page).locator('tbody tr').filter({ hasText: 'views-fire-sell' }).locator('.override-current')).toHaveText('Not a flip')
  for (const name of ['offers', 'timeseries', 'topItems', 'flips']) {
    await expect(panel(page, name).locator('.received time')).toHaveAttribute('datetime', new Date(now + 60_000).toISOString())
  }
})

test('a failed read labels only its own panel stale', async ({ page }) => {
  await page.clock.setFixedTime(now)
  const answers = api(page)
  await open(page)
  afterOverride(answers)
  answers['/api/timeseries'] = fixtures.timeseries_too_large
  await page.clock.setFixedTime(now + 60_000)
  await refresh(page).click()
  await expect(status(page)).toHaveText('Refresh partly failed. Stale: Daily profit and cashflow.')
  await expect(page.locator('.stale-badge')).toHaveCount(1)
  await expect(graph(page).locator('.stale-badge')).toHaveText('Stale')
  await expect(graph(page).locator('.stale-note')).toContainText('It still shows the cashflow received at')
  // The graph keeps what it last received; every other view moved on.
  await expect(graph(page).locator('.received time')).toHaveAttribute('datetime', new Date(now).toISOString())
  await expect(graphTotal(page)).toHaveText(signed(flips.totals.profit))
  await expect(flipTotal(page)).toHaveText(signed(fixtures.flips_after_override.body.totals.profit))
  for (const name of ['offers', 'topItems', 'flips']) {
    await expect(panel(page, name).locator('.received time')).toHaveAttribute('datetime', new Date(now + 60_000).toISOString())
  }

  answers['/api/timeseries'] = fixtures.timeseries_after_override
  await refresh(page).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  await expect(page.locator('.stale-badge')).toHaveCount(0)
  await expectAgreement(page, fixtures.flips_after_override.body.totals.profit)
})

test('a failed read after a filter change shows its own failure, not data from another range', async ({ page }) => {
  await page.clock.setFixedTime(now)
  const answers = api(page)
  await open(page)
  answers['/api/timeseries'] = fixtures.timeseries_too_large
  await page.getByRole('button', { name: '7 days' }).click()
  await expect(status(page)).toHaveText('Refresh partly failed. Stale: Daily profit and cashflow.')
  await expect(page.getByRole('button', { name: '7 days' })).toHaveAttribute('aria-pressed', 'true')
  await expect(graph(page).getByRole('heading', { name: 'Daily profit and cashflow could not be loaded' })).toBeVisible()
  await expect(graph(page).getByRole('button', { name: 'Retry' })).toBeVisible()
  await expect(graphTotal(page)).toHaveCount(0)
  await expect(page.locator('.stale-badge')).toHaveCount(0)
  for (const name of ['flips', 'topItems', 'offers']) await expect(panel(page, name)).toBeVisible()
})

test('a view that never loaded offers its own retry while the others render', async ({ page }) => {
  const answers = api(page, { '/api/top-items': route => route.abort('internetdisconnected') })
  await page.goto('/history')
  const failure = earners(page)
  await expect(failure.getByRole('heading', { name: 'Connection lost' })).toBeVisible()
  await expect(failure).toContainText('so your top items could not be loaded')
  await expect(status(page)).toHaveText('Refresh partly failed. Stale: Top Earners.')
  await expect(flipTotal(page)).toHaveText(signed(flips.totals.profit))
  answers['/api/top-items'] = fixtures.top_items
  await failure.getByRole('button', { name: 'Retry' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  await expectAgreement(page, flips.totals.profit)
})

test('an override set in the ledger reaches the Flip Log, graph and Top Earners', async ({ page, apiRequests }) => {
  const set = fixtures.override_set.body
  const answers = api(page, { [`PUT /api/overrides/${set.uuid}`]: fixtures.override_set })
  await open(page)
  await expect(flipLog(page).getByRole('button', { name: 'Fire rune' })).toHaveCount(1)
  const before = apiRequests.length
  afterOverride(answers)
  await ledger(page).locator('tbody tr').filter({ hasText: set.uuid }).getByRole('button', { name: 'Not a flip' }).click()
  await expect(ledger(page).locator('tbody tr').filter({ hasText: set.uuid }).getByRole('status')).toHaveText('Override saved.')
  await expect(status(page)).toHaveText('All views refreshed.')
  expect(reads(apiRequests, before).map(read => read.path).sort()).toEqual([...historyReads].sort())

  const after = fixtures.flips_after_override.body
  await expect(flipLog(page).getByRole('button', { name: 'Fire rune' })).toHaveCount(0)
  await expect(earners(page).getByText('Fire rune', { exact: true })).toHaveCount(0)
  await expectAgreement(page, after.totals.profit)
  const days = fixtures.timeseries_after_override.body.days
  await expect(graph(page).locator('.graph-totals div').filter({ hasText: 'Non-flip income' }).locator('dd')).toHaveText(gp(sum(days, 'non_flip_income')))
})

test('filters persist across Refresh and in-app navigation, but never reach browser storage', async ({ page, apiRequests }) => {
  await page.clock.setFixedTime(now)
  api(page, { '/api/preferences': route => route.abort() })
  await open(page)
  await page.getByRole('button', { name: '30 days' }).click()
  await page.getByLabel(/^Item/).fill('Fire rune')
  await page.getByRole('button', { name: 'Apply item' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  const monthStart = String(Date.parse('2026-02-11T00:00:00-05:00'))
  const filtered = [
    expected('/api/flips', { item: 'Fire rune', start_ms: monthStart }),
    expected('/api/timeseries', { start_ms: monthStart }),
    expected('/api/top-items', { start_ms: monthStart }),
  ]
  const expectFiltered = async before => {
    await expect(status(page)).toHaveText('All views refreshed.')
    await expect(page.getByRole('button', { name: '30 days' })).toHaveAttribute('aria-pressed', 'true')
    await expect(page.getByLabel(/^Item/)).toHaveValue('Fire rune')
    // A remount in development (React's StrictMode) may start, and abort, a
    // first round, so compare the distinct reads.
    const distinct = [...new Set(reads(apiRequests, before).map(read => JSON.stringify(read)))].map(read => JSON.parse(read))
    expect(distinct.sort(order)).toEqual(filtered)
  }

  let before = apiRequests.length
  await refresh(page).click()
  await expectFiltered(before)

  before = apiRequests.length
  await header(page).getByRole('link', { name: 'Account' }).click()
  await expect(page).toHaveURL(`${origin}/account`)
  await header(page).getByRole('link', { name: 'History' }).click()
  await expect(page).toHaveURL(`${origin}/history`)
  await expectFiltered(before)

  before = apiRequests.length
  await page.goBack()
  await page.goForward()
  await expectFiltered(before)

  // Filters are kept in memory only (issue #194), so a reload starts over.
  expect(await page.evaluate(() => [localStorage.length, sessionStorage.length])).toEqual([0, 0])
  before = apiRequests.length
  await page.reload()
  await expect(status(page)).toHaveText('All views refreshed.')
  await expect(page.getByRole('button', { name: 'All', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await expect(page.getByLabel(/^Item/)).toHaveValue('')
  for (const read of reads(apiRequests, before)) expect(read).toEqual(expected(read.path))
})

test('another Account starts with no filters', async ({ page, apiRequests }) => {
  const answers = api(page)
  await open(page)
  await page.getByLabel(/^Item/).fill('Fire rune')
  await page.getByRole('button', { name: 'Apply item' }).click()
  await page.getByRole('button', { name: '7 days' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')

  Object.assign(answers, {
    '/api/me': fixtures.me_other, '/api/offers': fixtures.offers_empty, '/api/flips': fixtures.flips_empty,
    '/api/timeseries': fixtures.timeseries_empty, '/api/top-items': fixtures.top_items_empty,
  })
  await header(page).getByRole('link', { name: 'Account' }).click()
  await expect(header(page)).toContainText(fixtures.me_other.body.user.email)
  const before = apiRequests.length
  await header(page).getByRole('link', { name: 'History' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  await expect(page.getByRole('button', { name: 'All', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await expect(page.getByLabel(/^Item/)).toHaveValue('')
  for (const read of reads(apiRequests, before)) expect(read).toEqual(expected(read.path))
})

test('an empty Portfolio has valid, empty history views', async ({ page }) => {
  api(page, {
    '/api/me': fixtures.me_other, '/api/offers': fixtures.offers_empty, '/api/flips': fixtures.flips_empty,
    '/api/timeseries': fixtures.timeseries_empty, '/api/top-items': fixtures.top_items_empty,
  })
  await open(page)
  await expect(flipLog(page)).toContainText('No realized flips in this range.')
  await expect(earners(page)).toContainText('No realized flips in this range.')
  await expect(graph(page)).toContainText('No activity in this range.')
  await expect(unrecognized(page, 'Unrecognized income')).toHaveText(gp(0))
  await expect(page.getByRole('alert')).toHaveCount(0)
})

test('an item name with markup stays text in every view', async ({ page }) => {
  api(page)
  await open(page)
  const markup = top.items.find(item => item.item_name.includes('<'))
  expect(markup).toBeTruthy()
  await expect(earners(page).getByText(markup.item_name, { exact: true })).toHaveCount(1)
  await expect(flipLog(page).getByRole('button', { name: markup.item_name })).toHaveCount(1)
  await expect(page.locator('.shell-body img')).toHaveCount(0)
})

test('the views work from the keyboard', async ({ page }) => {
  api(page)
  await open(page)
  const toggle = flipLog(page).getByRole('button', { name: flips.items[0].item_name })
  await toggle.focus()
  await page.keyboard.press('Enter')
  await expect(toggle).toHaveAttribute('aria-expanded', 'true')
  await expect(flipLog(page).locator('.flip-lot')).toHaveCount(flips.items[0].lots.length)

  await earners(page).getByRole('button', { name: 'Item' }).focus()
  await page.keyboard.press('Enter')
  await expect(earners(page).locator('th', { hasText: 'Item' })).toHaveAttribute('aria-sort', 'ascending')

  await page.getByRole('button', { name: '7 days' }).focus()
  await page.keyboard.press('Space')
  await expect(page.getByRole('button', { name: '7 days' })).toHaveAttribute('aria-pressed', 'true')
  await expect(status(page)).toHaveText('All views refreshed.')

  await page.getByLabel(/^Item/).focus()
  await page.keyboard.type('Fire rune')
  await page.keyboard.press('Enter')
  await expect(page.getByRole('button', { name: 'Clear item' })).toBeVisible()
})

test('the page does not overflow the viewport; wide views scroll in their own regions', async ({ page }) => {
  api(page)
  await open(page)
  await flipLog(page).getByRole('button', { name: flips.items[0].item_name }).click()
  const { width } = page.viewportSize()
  const layout = await page.evaluate(() => ({ inner: innerWidth, scroll: document.documentElement.scrollWidth }))
  expect(layout).toEqual({ inner: width, scroll: width })
  for (const name of ['Flip Log table', 'Top Earners table']) {
    await expect(page.getByRole('region', { name })).toHaveAttribute('tabindex', '0')
  }
  const chart = await graph(page).getByRole('img').boundingBox()
  expect(chart.width).toBeLessThanOrEqual(width)
})

// -- days follow the Account's zone (issue #219) ------------------------------
//
// The Account's display timezone comes from the recorded preferences: Tokyo
// (preferences_other) and London (preferences_resaved). Neither is this
// browser's zone, and London changes to summer time on 2026-03-29. The server
// builds the days from the request's tz (e2e/cli_web_history_test.go), so what
// the page owes is the instants it asks for and the zone it names.

const preferences = loadFixtures('preferences-responses')
const tokyo = preferences.preferences_other
const london = preferences.preferences_resaved
const unknownZone = { ...preferences.preferences, body: { ...preferences.preferences.body, display: { ...preferences.preferences.body.display, timezone: 'Mars/Olympus' } } }

// graphIn matches the graph's read in zone: the first sign the page has the Account's zone.
const graphIn = zone => request => {
  const url = new URL(request.url())
  return url.pathname === '/api/timeseries' && url.searchParams.get('tz') === zone
}

// latest is the newest read of each history view since index. A zone that
// arrives after the first round starts another, so a test looks at the round
// its own action started, not at one still settling before it.
function latest(requests, index) {
  const newest = new Map()
  for (const read of reads(requests, index)) newest.set(read.path, read)
  return [...newest.values()].sort(order)
}

const inZone = (zone, query = {}) => historyReads.map(path => expected(path, query, zone))
const midnight = (day, offset) => String(Date.parse(`${day}T00:00:00${offset}`))

test("7 days and a custom range are the Account's days, not the browser's", async ({ page, apiRequests }) => {
  await page.clock.setFixedTime(now) // 2026-03-12 16:00Z: still the 12th in New York, 01:00 on the 13th in Tokyo
  api(page, { '/api/preferences': tokyo })
  await page.goto('/history')
  await page.waitForRequest(graphIn('Asia/Tokyo'))

  let before = apiRequests.length
  await page.getByRole('button', { name: '7 days' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  // Tokyo's week is the 7th through the 13th, from Tokyo midnight; New York's would start on the 6th.
  expect(latest(apiRequests, before)).toEqual(inZone('Asia/Tokyo', { start_ms: midnight('2026-03-07', '+09:00') }))

  before = apiRequests.length
  await page.getByLabel('From', { exact: true }).fill('2026-03-07')
  await page.getByLabel('To', { exact: true }).fill('2026-03-09')
  await page.getByRole('button', { name: 'Apply range' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  expect(latest(apiRequests, before)).toEqual(inZone('Asia/Tokyo', { start_ms: midnight('2026-03-07', '+09:00'), end_ms: midnight('2026-03-10', '+09:00') }))
})

test('a preset crossing a daylight saving change starts at its zone midnight', async ({ page, apiRequests }) => {
  // 2026-03-31 12:00 in London, two days after it moved to summer time. Both
  // presets begin before the change, at a GMT midnight: a fixed +01:00 would
  // start them an hour early.
  await page.clock.setFixedTime(Date.parse('2026-03-31T11:00:00Z'))
  api(page, { '/api/preferences': london })
  await page.goto('/history')
  await page.waitForRequest(graphIn('Europe/London'))

  let before = apiRequests.length
  await page.getByRole('button', { name: '7 days' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  expect(latest(apiRequests, before)).toEqual(inZone('Europe/London', { start_ms: midnight('2026-03-25', 'Z') }))

  before = apiRequests.length
  await page.getByRole('button', { name: '30 days' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  expect(latest(apiRequests, before)).toEqual(inZone('Europe/London', { start_ms: midnight('2026-03-02', 'Z') }))

  // A custom range across the change: the 29th is 23 hours long, so the
  // exclusive end after it is 23 hours, not 24, past that midnight.
  before = apiRequests.length
  await page.getByLabel('From', { exact: true }).fill('2026-03-28')
  await page.getByLabel('To', { exact: true }).fill('2026-03-30')
  await page.getByRole('button', { name: 'Apply range' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  expect(latest(apiRequests, before)).toEqual(inZone('Europe/London', { start_ms: midnight('2026-03-28', 'Z'), end_ms: midnight('2026-03-31', '+01:00') }))
})

test("a preset rolls over at the Account zone's midnight while the tab stays open", async ({ page, apiRequests }) => {
  // 23:59:30 on 2026-03-12 in Tokyo, which is only 10:59 in New York: only the
  // Account's midnight, 30 seconds away, moves the week.
  const beforeMidnight = Date.parse('2026-03-12T14:59:30Z')
  await page.clock.setFixedTime(beforeMidnight)
  api(page, { '/api/preferences': tokyo })
  await page.goto('/history')
  await page.waitForRequest(graphIn('Asia/Tokyo'))
  let before = apiRequests.length
  await page.getByRole('button', { name: '7 days' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  expect(latest(apiRequests, before)).toEqual(inZone('Asia/Tokyo', { start_ms: midnight('2026-03-06', '+09:00') }))

  await page.clock.setFixedTime(beforeMidnight + 60_000)
  before = apiRequests.length
  await refresh(page).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  expect(latest(apiRequests, before)).toEqual(inZone('Asia/Tokyo', { start_ms: midnight('2026-03-07', '+09:00') }))
})

test("the browser's zone is used and sent until the Account's preferences load", async ({ page, apiRequests }) => {
  await page.clock.setFixedTime(now)
  const pending = held(tokyo)
  api(page, { '/api/preferences': pending.handle })
  await page.goto('/history')
  await pending.reached
  await expect(status(page)).toHaveText('All views refreshed.')
  expect(latest(apiRequests, 0)).toEqual(inZone(browserZone))

  const before = apiRequests.length
  pending.release()
  await page.waitForRequest(graphIn('Asia/Tokyo'))
  await expect(status(page)).toHaveText('All views refreshed.')
  expect(latest(apiRequests, before)).toEqual(inZone('Asia/Tokyo'))
})

test("a zone this browser does not know falls back to the browser's", async ({ page, apiRequests }) => {
  await page.clock.setFixedTime(now)
  api(page, { '/api/preferences': unknownZone })
  await open(page)
  await page.getByRole('button', { name: '7 days' }).click()
  await expect(status(page)).toHaveText('All views refreshed.')
  expect(latest(apiRequests, 0)).toEqual(inZone(browserZone, { start_ms: midnight('2026-03-06', '-05:00') }))
})
