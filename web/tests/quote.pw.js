import { expect, fulfill, loadFixtures, paths, test } from './support.js'

// The Quote lookup on the trading workspace (issue #187). Every /api/**
// response is a live server response recorded by
// e2e/cli_web_workspace_recommendations_test.go (workspace-responses.json);
// see support.js. Regenerate it there with -update; never edit it by hand.
const fixtures = loadFixtures('workspace-responses')
const run = fixtures.recommendations.body
const counts = new Intl.NumberFormat('en-US')
const gp = value => `${counts.format(value)} gp`

const lookup = page => page.getByRole('region', { name: 'Quote lookup' })
const form = page => page.getByRole('form', { name: 'Look up a Quote' })
const submit = page => form(page).getByRole('button', { name: /^(Look up Quote|Looking up…)$/ })
const result = page => page.locator('.quote-outcome')
const fact = (scope, term) => scope.locator('.fact').filter({ has: scope.page().locator('dt', { hasText: new RegExp(`^${term}$`) }) }).locator('dd')

// api answers each API path from the named fixtures and records every Quote,
// recommendation and Decision request.
function api(page, quote = fixtures.quote_admitted) {
  const current = { '/api/me': fixtures.me, '/api/auth/csrf': fixtures.csrf, '/api/preferences': fixtures.preferences, '/api/recommendations': fixtures.recommendations, '/api/quote': quote }
  const sent = []
  page.route('**/api/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    const key = path.startsWith('/api/quote/') ? '/api/quote' : path
    sent.push({ path, search: new URL(request.url()).search, method: request.method() })
    const answer = current[key]
    if (!answer) return route.abort()
    return typeof answer === 'function' ? answer(route) : fulfill(route, answer)
  })
  return { answers: current, sent, quotes: () => sent.filter(request => request.path.startsWith('/api/quote/')) }
}

async function open(page) {
  await page.goto('/')
  await expect(form(page)).toBeVisible()
}

async function fill(page, { item = '555', gold = '10000000', slots = '8' } = {}) {
  await page.getByLabel('Quote item id').fill(item)
  await page.getByLabel('Quote gold').fill(gold)
  await page.getByLabel('Quote live Offers').fill('[]')
  await page.getByLabel('Quote Slots').fill(slots)
}

test('an admitted item renders every plan field and the Account\'s last prices', async ({ page }) => {
  const { quotes } = api(page)
  await open(page)
  expect(quotes()).toHaveLength(0)
  await fill(page, { gold: '10,000,000' })
  await submit(page).click()
  const q = fixtures.quote_admitted.body
  await expect(result(page).getByRole('heading', { name: new RegExp(q.name) })).toBeFocused()
  expect(quotes()).toEqual([{ path: `/api/quote/${q.item_id}`, search: `?horizon=${fixtures.preferences.body.default_horizon_minutes}&gold=10000000&slots=8&active_offers=%5B%5D`, method: 'GET' }])

  const r = result(page)
  await expect(fact(r, 'Passive buy')).toHaveText(gp(q.buy))
  await expect(fact(r, 'Passive sell')).toHaveText(gp(q.sell))
  await expect(fact(r, 'Quantity')).toHaveText(counts.format(q.qty))
  await expect(fact(r, 'Net per unit')).toHaveText(`${q.net_unit} gp`)
  await expect(fact(r, 'Expected profit')).toHaveText(`${q.e_profit} gp`)
  await expect(fact(r, 'Score')).toHaveText(String(q.score))
  await expect(fact(r, 'Full quantity')).toHaveText(counts.format(q.full_qty))
  await expect(fact(r, 'Instant buy')).toHaveText(gp(q.insta_buy))
  await expect(fact(r, 'Your last buy')).toHaveText(gp(q.last_buy_price))
  await expect(fact(r, 'Your last sell')).toHaveText(gp(q.last_sell_price))
  await expect(fact(r, 'Remaining buy limit')).toHaveText(counts.format(q.remaining_buy_limit))
  await expect(r.locator('.quote-rejected, .quote-capped')).toHaveCount(0)
})

test('a rejected item shows the server\'s reason and is still priced', async ({ page }) => {
  api(page, fixtures.quote_rejected)
  await open(page)
  await fill(page, { item: '314' })
  await submit(page).click()
  const q = fixtures.quote_rejected.body
  const r = result(page)
  await expect(r.getByRole('note')).toContainText(`Rejected: ${q.rejected}`)
  await expect(fact(r, 'Passive buy')).toHaveText(gp(q.buy))
  await expect(fact(r, 'Quantity')).toHaveText(counts.format(q.qty))
  await expect(fact(r, 'Your last buy')).toHaveText('No buys yet')
  await expect(fact(r, 'Your last sell')).toHaveText('No sells yet')
})

test('a live_capped item shows zero capacity beside its full quantity', async ({ page }) => {
  api(page, fixtures.quote_live_capped)
  await open(page)
  await fill(page, { gold: '0' })
  await submit(page).click()
  const q = fixtures.quote_live_capped.body
  const r = result(page)
  await expect(r.getByRole('note')).toContainText('No live capacity')
  await expect(r.getByRole('note')).toContainText(counts.format(q.full_qty))
  await expect(fact(r, 'Quantity')).toHaveText('0')
  await expect(fact(r, 'Expected profit')).toHaveText('0 gp')
  await expect(fact(r, 'Score')).toHaveText('0')
  await expect(fact(r, 'Full quantity')).toHaveText(counts.format(q.full_qty))
})

test('a partially capped item shows its available quantity', async ({ page }) => {
  api(page, fixtures.quote_partially_capped)
  await open(page)
  await fill(page, { gold: '100' })
  await submit(page).click()
  const q = fixtures.quote_partially_capped.body
  const r = result(page)
  await expect(r.getByRole('note')).toContainText('Limited live capacity')
  await expect(r.getByRole('note')).toContainText(counts.format(q.full_qty))
  await expect(r.getByRole('note')).toContainText(`${counts.format(q.qty)} units available to buy right now`)
  await expect(fact(r, 'Quantity')).toHaveText(counts.format(q.qty))
  expect(q.qty).toBeGreaterThan(0)
  expect(q.qty).toBeLessThan(q.full_qty)
})

test('null plan fields mean no market proposal, not zero', async ({ page }) => {
  api(page, fixtures.quote_no_plan)
  await open(page)
  await fill(page, { item: '11212' })
  await submit(page).click()
  const r = result(page)
  for (const term of ['Passive buy', 'Passive sell', 'Quantity', 'Net per unit', 'Expected profit', 'Score', 'Full quantity']) {
    await expect(fact(r, term)).toHaveText('No market proposal')
  }
  await expect(fact(r, 'Instant buy')).toHaveText(gp(fixtures.quote_no_plan.body.insta_buy))
  await expect(r.locator('.quote-capped')).toHaveCount(0)
})

for (const [name, kind, heading, text] of [
  ['404', 'quote_not_found', 'Unknown item', /does not list an item/],
  ['422', 'quote_invalid', 'Flip rejected these inputs', /Correct the inputs/],
  ['429', 'quote_rate_limited', 'Too many Quote lookups', /Look up again in 2 seconds/],
  ['503', 'quote_unavailable', 'Market scoring is unavailable', /cannot price this item right now/],
]) {
  test(`${name} renders its own recovery message`, async ({ page }) => {
    api(page, fixtures[kind])
    await open(page)
    await fill(page)
    await submit(page).click()
    const r = page.getByRole('alert').filter({ has: page.getByRole('heading', { name: heading }) })
    await expect(r).toBeVisible()
    await expect(r.getByRole('heading')).toBeFocused()
    await expect(r).toContainText(text)
    if (name === '422' || name === '503') await expect(r).toContainText(`Flip said: ${fixtures[kind].body.detail}`)
    await expect(submit(page)).toBeEnabled()
  })
}

test('the four failures are told apart', async ({ page }) => {
  const { answers } = api(page)
  await open(page)
  await fill(page)
  const headings = []
  for (const kind of ['quote_not_found', 'quote_invalid', 'quote_rate_limited', 'quote_unavailable']) {
    answers['/api/quote'] = fixtures[kind]
    await submit(page).click()
    await expect(result(page)).toHaveClass(/quote-failure/)
    headings.push(await result(page).getByRole('heading').textContent())
    await expect(result(page).getByRole('heading')).not.toHaveText(headings.length > 1 ? headings[headings.length - 2] : '')
  }
  expect(new Set(headings).size).toBe(4)
})

test('a Quote leaves the displayed run and sends no recommendation or Decision request', async ({ page }) => {
  const { sent } = api(page)
  await page.goto('/')
  await page.getByLabel('Spendable gold').fill('10000000')
  await page.getByLabel('Active Offers').fill('[]')
  await page.getByLabel('Free Slots').fill('8')
  await page.getByRole('button', { name: 'Get Recommendations' }).click()
  const cards = page.locator('article.suggestion')
  await expect(cards).toHaveCount(run.items.length)
  const before = await page.locator('.run-result').innerHTML()
  const recommendations = sent.filter(request => request.path === '/api/recommendations').length

  await fill(page)
  await submit(page).click()
  await expect(result(page).getByRole('heading', { name: /Water rune/ })).toBeVisible()
  expect(await page.locator('.run-result').innerHTML()).toBe(before)
  await expect(cards).toHaveCount(run.items.length)
  await expect(page.locator('.run-result').getByRole('button', { name: 'Accept' })).toHaveCount(run.items.length)
  // The Quote itself has no Decision controls and is not a Suggestion.
  await expect(result(page).getByRole('button')).toHaveCount(0)
  await expect(result(page).locator('article.suggestion')).toHaveCount(0)
  expect(sent.filter(request => request.path === '/api/recommendations')).toHaveLength(recommendations)
  expect(sent.some(request => request.path === '/api/decisions')).toBe(false)

  // A lookup that fails does not disturb the run either.
  await page.unrouteAll({ behavior: 'ignoreErrors' })
  api(page, fixtures.quote_unavailable)
  await submit(page).click()
  await expect(page.getByRole('heading', { name: 'Market scoring is unavailable' })).toBeVisible()
  expect(await page.locator('.run-result').innerHTML()).toBe(before)
})

test('invalid inputs are caught locally before any request is sent', async ({ page, apiRequests }) => {
  api(page)
  await open(page)
  const cases = [
    [{ item: '', gold: '1', slots: '1' }, 'item', 'Enter an item id.'],
    [{ item: '0', gold: '1', slots: '1' }, 'item', /positive whole number/],
    [{ item: '-5', gold: '1', slots: '1' }, 'item', /positive whole number/],
    [{ item: 'nature', gold: '1', slots: '1' }, 'item', /positive whole number/],
    [{ item: '561', gold: '-1', slots: '1' }, 'gold', /whole number of coins/],
    [{ item: '561', gold: '9007199254740992', slots: '1' }, 'gold', /whole number of coins/],
    [{ item: '561', gold: '1.5', slots: '1' }, 'gold', /whole number of coins/],
    [{ item: '561', gold: '1', slots: '9' }, 'slots', /0 to 8/],
    [{ item: '561', gold: '1', slots: '-1' }, 'slots', /0 to 8/],
  ]
  for (const [values, name, message] of cases) {
    await fill(page, values)
    await submit(page).click()
    const error = page.locator(`#quote-${name}-error`)
    await expect(error).toHaveText(message)
    await expect(page.locator(`#quote-${name}`)).toBeFocused()
    await expect(page.locator(`#quote-${name}`)).toHaveAttribute('aria-invalid', 'true')
  }
  expect(paths(apiRequests).filter(path => path.startsWith('/api/quote/'))).toHaveLength(0)

  // Zero is valid for gold and Slots; an error clears when its field changes.
  await fill(page, { item: '561', gold: '0', slots: '0' })
  await expect(page.locator('#quote-item-error')).toHaveCount(0)
  await submit(page).click()
  await expect(result(page)).toBeVisible()
  expect(paths(apiRequests).filter(path => path.startsWith('/api/quote/'))).toEqual(['/api/quote/555'.replace('555', '561')])
})

test('an unadvertised saved default must be replaced before a Quote is sent', async ({ page, apiRequests }) => {
  const stale = fixtures.preferences_unadvertised_default.body
  const { answers } = api(page)
  answers['/api/preferences'] = fixtures.preferences_unadvertised_default
  await open(page)
  const horizon = page.getByLabel('Quote Horizon')
  await expect(horizon).toHaveValue('')
  const enabled = await horizon.locator('option:not([disabled])').evaluateAll(options => options.map(option => option.value))
  expect(enabled).toEqual(stale.available_horizons.map(String))
  await fill(page)
  await submit(page).click()
  await expect(horizon).toBeFocused()
  await expect(page.locator('#quote-horizon-error')).toHaveText('Choose one of the Horizons Flip offers.')
  expect(paths(apiRequests).filter(path => path.startsWith('/api/quote/'))).toHaveLength(0)
})

test('Enter submits, the form is keyboard reachable, and the Horizon chosen is the one sent', async ({ page }) => {
  const { quotes } = api(page)
  await open(page)
  const other = fixtures.preferences.body.available_horizons.find(minutes => minutes !== fixtures.preferences.body.default_horizon_minutes)
  await fill(page)
  await page.getByLabel('Quote Horizon').selectOption(String(other))
  await page.getByLabel('Quote Slots').press('Enter')
  await expect(result(page)).toBeVisible()
  expect(quotes()[0].search).toBe(`?horizon=${other}&gold=10000000&slots=8&active_offers=%5B%5D`)
  await page.getByLabel('Quote item id').focus()
  await page.keyboard.press('Tab')
  await expect(page.getByLabel('Quote gold')).toBeFocused()
})

test('a changed input discards a reply still on its way', async ({ page }) => {
  const { answers } = api(page)
  let release
  const gate = new Promise(resolve => { release = resolve })
  answers['/api/quote'] = async route => { await gate; return fulfill(route, fixtures.quote_admitted) }
  await open(page)
  await fill(page)
  await submit(page).click()
  await expect(submit(page)).toBeDisabled()
  await page.getByLabel('Quote gold').fill('5')
  await page.getByLabel('Quote live Offers').fill('[]')
  await expect(submit(page)).toBeEnabled()
  release()
  await page.waitForTimeout(100)
  await expect(result(page)).toHaveCount(0)
})

test('server text is rendered as text, never markup', async ({ page }) => {
  const markup = structuredClone(fixtures.quote_admitted)
  markup.body.name = 'Earth <img src=x onerror=alert(187)> rune'
  markup.body.rejected = '<b>prefilter</b>'
  api(page, markup)
  await open(page)
  await fill(page)
  await submit(page).click()
  await expect(result(page).getByRole('heading')).toContainText('Earth <img src=x onerror=alert(187)> rune')
  await expect(result(page).locator('img, b')).toHaveCount(0)
  await expect(result(page).getByRole('note')).toContainText('<b>prefilter</b>')
})

test('the lookup fits the viewport without horizontal scroll', async ({ page }) => {
  api(page, fixtures.quote_live_capped)
  await open(page)
  await fill(page)
  await submit(page).click()
  await expect(result(page)).toBeVisible()
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
  expect(overflow).toBeLessThanOrEqual(0)
  const box = await lookup(page).boundingBox()
  expect(box.width).toBeLessThanOrEqual(page.viewportSize().width)
})
