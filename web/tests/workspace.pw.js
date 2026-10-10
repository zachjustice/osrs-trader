import { expect, fulfill, held, loadFixtures, paths, test } from './support.js'

// The trading workspace at / (issue #185). Every /api/** response is a live
// server response recorded by e2e/cli_web_workspace_recommendations_test.go
// (workspace-responses.json); see support.js. Regenerate it there with
// -update; never edit it by hand.
const fixtures = loadFixtures('workspace-responses')
const run = fixtures.recommendations.body
const preferences = fixtures.preferences.body

const body = page => page.locator('.shell-body')
const form = page => page.getByRole('form', { name: 'Request Recommendations' })
const submit = page => page.getByRole('button', { name: 'Get Recommendations' })
const outcome = page => page.locator('.run-outcome')
const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/

const counts = new Intl.NumberFormat('en-US')
const gp = value => `${counts.format(value)} gp`
const gpDecimal = value => `${value} gp`

// fact is the value a definition list shows for term within scope.
const fact = (scope, term) => scope.locator('.fact').filter({ has: scope.page().locator('dt', { hasText: new RegExp(`^${term}$`) }) }).locator('dd')

// api answers each API path from the named fixtures; answers may be changed
// mid-test, and a function answers with its own route handling. Every POST
// /api/recommendations is recorded with its key and exact body.
function api(page, answers = {}) {
  const current = { '/api/me': fixtures.me, '/api/auth/csrf': fixtures.csrf, '/api/preferences': fixtures.preferences, '/api/recommendations': fixtures.recommendations, ...answers }
  const sent = []
  page.route('**/api/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path === '/api/recommendations') sent.push({ method: request.method(), key: await request.headerValue('idempotency-key'), body: request.postData() })
    const answer = current[path]
    if (!answer) return route.abort()
    return typeof answer === 'function' ? answer(route) : fulfill(route, answer)
  })
  return { answers: current, sent }
}

async function fill(page, { gold = '10000000', slots = '8', skip = '', holding = '' } = {}) {
  await page.getByLabel('Spendable gold').fill(gold)
  await page.getByLabel('Active Offers').fill('[]')
  await page.getByLabel('Free Slots').fill(slots)
  await page.getByLabel('Skip item ids (optional)').fill(skip)
  await page.getByLabel('Holding item ids (optional)').fill(holding)
}

async function open(page) {
  await page.goto('/')
  await expect(form(page)).toBeVisible()
}

test('loading, reloading and navigating to the workspace never requests a run', async ({ page, apiRequests }) => {
  api(page)
  await open(page)
  await page.reload()
  await expect(form(page)).toBeVisible()
  await page.getByRole('link', { name: 'Account', exact: true }).click()
  await expect(body(page).getByRole('heading', { name: 'Account settings' })).toBeVisible()
  await page.getByRole('link', { name: 'Workspace', exact: true }).click()
  await expect(form(page)).toBeVisible()
  await page.goBack()
  await page.goForward()
  await expect(form(page)).toBeVisible()
  await page.getByLabel('Spendable gold').focus()
  await page.getByLabel('Horizon', { exact: true }).focus()
  expect(paths(apiRequests)).not.toContain('/api/recommendations')
})

test('the saved default Horizon is preselected and only advertised Horizons are offered', async ({ page }) => {
  api(page)
  await open(page)
  const horizon = page.getByLabel('Horizon', { exact: true })
  await expect(horizon).toHaveValue(String(preferences.default_horizon_minutes))
  const offered = await horizon.locator('option').evaluateAll(options => options.map(option => option.value))
  expect(offered).toEqual(preferences.available_horizons.map(String))
  await expect(form(page).getByText(`Preferences version ${preferences.version}`)).toBeVisible()
})

test('a saved default the server no longer advertises is not selectable and must be replaced', async ({ page, apiRequests }) => {
  const stale = fixtures.preferences_unadvertised_default.body
  api(page, { '/api/preferences': fixtures.preferences_unadvertised_default })
  await open(page)
  const horizon = page.getByLabel('Horizon', { exact: true })
  await expect(horizon).toHaveValue('')
  const enabled = await horizon.locator('option:not([disabled])').evaluateAll(options => options.map(option => option.value))
  expect(enabled).toEqual(stale.available_horizons.map(String))
  await expect(form(page).getByText(/is not offered now/)).toBeVisible()

  await fill(page)
  await submit(page).click()
  await expect(horizon).toBeFocused()
  await expect(horizon).toHaveAttribute('aria-invalid', 'true')
  await expect(page.locator('#horizon-error')).toHaveText('Choose one of the Horizons Flip offers.')
  expect(paths(apiRequests)).not.toContain('/api/recommendations')

  await horizon.selectOption(String(stale.available_horizons[1]))
  await expect(page.locator('#horizon-error')).toHaveCount(0)
})

test('each deliberate submit sends one request with a new key and renders every field as received', async ({ page }) => {
  const { sent } = api(page)
  await open(page)
  await fill(page, { gold: '10,000,000', skip: '4151, 2', holding: '561' })
  await submit(page).click()
  await expect(outcome(page).getByRole('heading', { name: `Recommendation ${run.recommendation_id}` })).toBeFocused()

  expect(sent).toHaveLength(1)
  expect(sent[0].method).toBe('POST')
  expect(sent[0].key).toMatch(uuid)
  expect(JSON.parse(sent[0].body)).toEqual({ gold: 10000000, slots: 8, active_offers: [], skip: [4151, 2], holding: [561], horizon_minutes: preferences.default_horizon_minutes })

  const result = outcome(page)
  await expect(fact(result, 'Scored at').locator('time')).toHaveAttribute('datetime', new Date(run.score_generated_at_ms).toISOString())
  await expect(fact(result, 'Requested at').locator('time')).toHaveAttribute('datetime', new Date(run.requested_at_ms).toISOString())
  await expect(fact(result, 'Horizon')).toContainText(`${run.horizon_minutes} minutes`)
  await expect(fact(result, 'Preferences version')).toHaveText(String(run.preferences_version))
  await expect(fact(result, 'Effective gold')).toHaveText(gp(run.remaining_gold))
  await expect(fact(result, 'Free Slots')).toHaveText(String(run.remaining_slots))
  await expect(fact(result, 'Open Offers')).toHaveText(String(run.open_offers))

  const cards = result.locator('article.suggestion')
  await expect(cards).toHaveCount(run.items.length)
  for (const [index, item] of run.items.entries()) {
    const card = cards.nth(index)
    await expect(card.getByRole('heading', { level: 3 })).toHaveText(item.name)
    await expect(card.getByText(`Item ${item.item_id}`, { exact: true })).toBeVisible()
    const passive = card.getByRole('region', { name: 'Passive offer' })
    const instant = card.getByRole('region', { name: 'Instant prices' })
    const history = card.getByRole('region', { name: 'Your history and limits' })
    await expect(fact(passive, 'Passive buy')).toHaveText(gp(item.buy))
    await expect(fact(passive, 'Passive sell')).toHaveText(gp(item.sell))
    await expect(fact(passive, 'Quantity')).toHaveText(counts.format(item.qty))
    await expect(fact(passive, 'Net per unit')).toHaveText(gpDecimal(item.net_unit))
    await expect(fact(passive, 'Expected profit')).toHaveText(gpDecimal(item.e_profit))
    await expect(fact(passive, 'Score')).toHaveText(String(item.score))
    await expect(fact(instant, 'Instant buy')).toHaveText(item.insta_buy === null ? 'Unknown' : gp(item.insta_buy))
    await expect(fact(instant, 'Instant sell')).toHaveText(item.insta_sell === null ? 'Unknown' : gp(item.insta_sell))
    await expect(fact(history, 'Your last buy')).toHaveText(item.last_buy_price === null ? 'No buys yet' : gp(item.last_buy_price))
    await expect(fact(history, 'Your last sell')).toHaveText(item.last_sell_price === null ? 'No sells yet' : gp(item.last_sell_price))
    await expect(fact(history, 'Full quantity')).toHaveText(counts.format(item.full_qty))
    await expect(fact(history, 'Remaining buy limit')).toHaveText(counts.format(item.remaining_buy_limit))
  }
  // The fixture holds both kinds of last price, so both renderings ran.
  expect(run.items.some(item => item.last_buy_price === null)).toBe(true)
  expect(run.items.some(item => item.last_buy_price !== null)).toBe(true)

  // Instant prices are a different group, label and style from the passive offer.
  const card = cards.first()
  const passiveStyle = await card.getByRole('region', { name: 'Passive offer' }).evaluate(element => getComputedStyle(element).borderStyle)
  const instantStyle = await card.getByRole('region', { name: 'Instant prices' }).evaluate(element => getComputedStyle(element).borderStyle)
  expect(passiveStyle).not.toBe(instantStyle)
  await expect(card.getByRole('region', { name: 'Instant prices' })).toContainText('not your offer')

  // Server text stays text.
  await expect(page.locator('.suggestion img')).toHaveCount(0)
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)
  expect(overflow).toBe(false)

  await submit(page).click()
  await expect(outcome(page).getByRole('heading', { name: `Recommendation ${run.recommendation_id}` })).toBeFocused()
  expect(sent).toHaveLength(2)
  expect(sent[1].key).toMatch(uuid)
  expect(sent[1].key).not.toBe(sent[0].key)
  expect(sent[1].body).toBe(sent[0].body)
})

test('an empty run is a successful result', async ({ page }) => {
  api(page, { '/api/recommendations': fixtures.recommendations_empty })
  await open(page)
  await fill(page, { gold: '0' })
  await submit(page).click()
  const result = outcome(page)
  await expect(result.getByRole('heading', { name: `Recommendation ${fixtures.recommendations_empty.body.recommendation_id}` })).toBeVisible()
  await expect(result.getByText(/No Suggestions fit these inputs/)).toBeVisible()
  await expect(fact(result, 'Effective gold')).toHaveText(gp(0))
  await expect(result.locator('article.suggestion')).toHaveCount(0)
  await expect(page.getByRole('alert')).toHaveCount(0)
})

test('a retry after a lost reply resends the identical body under the same key', async ({ page }) => {
  const { answers, sent } = api(page, { '/api/recommendations': route => route.abort('internetdisconnected') })
  await open(page)
  await fill(page)
  await submit(page).click()
  await expect(page.getByRole('heading', { name: 'Connection lost' })).toBeFocused()
  await expect(page.getByText(/may or may not have run/)).toBeVisible()

  answers['/api/recommendations'] = fixtures.recommendations
  await page.getByRole('button', { name: 'Retry' }).click()
  await expect(outcome(page).getByRole('heading', { name: `Recommendation ${run.recommendation_id}` })).toBeVisible()
  expect(sent).toHaveLength(2)
  expect(sent[1].key).toBe(sent[0].key)
  expect(sent[1].body).toBe(sent[0].body)
})

test('any input change starts a new logical request with a new key', async ({ page }) => {
  const { answers, sent } = api(page, { '/api/recommendations': route => route.abort('internetdisconnected') })
  await open(page)
  await fill(page)
  await submit(page).click()
  await expect(page.getByRole('button', { name: 'Retry' })).toBeVisible()

  await page.getByLabel('Free Slots').fill('7')
  await expect(page.getByRole('button', { name: 'Retry' })).toHaveCount(0)
  answers['/api/recommendations'] = fixtures.recommendations
  await submit(page).click()
  await expect(outcome(page).getByRole('heading', { name: `Recommendation ${run.recommendation_id}` })).toBeVisible()
  expect(sent).toHaveLength(2)
  expect(sent[1].key).not.toBe(sent[0].key)
  expect(JSON.parse(sent[1].body).slots).toBe(7)

  // Changing the Horizon back and forth is still a change.
  answers['/api/recommendations'] = route => route.abort('internetdisconnected')
  await submit(page).click()
  await expect(page.getByRole('button', { name: 'Retry' })).toBeVisible()
  await page.getByLabel('Horizon', { exact: true }).selectOption(String(preferences.available_horizons[1]))
  await page.getByLabel('Horizon', { exact: true }).selectOption(String(preferences.default_horizon_minutes))
  await expect(page.getByRole('button', { name: 'Retry' })).toHaveCount(0)
})

test('a request is never sent twice while one is in flight', async ({ page }) => {
  const reply = held(fixtures.recommendations)
  const { sent } = api(page, { '/api/recommendations': reply.handle })
  await open(page)
  await fill(page)
  await submit(page).click()
  await reply.reached
  await expect(page.getByRole('button', { name: 'Requesting…' })).toBeDisabled()
  await page.getByLabel('Spendable gold').press('Enter')
  reply.release()
  await expect(outcome(page).getByRole('heading', { name: `Recommendation ${run.recommendation_id}` })).toBeVisible()
  expect(sent).toHaveLength(1)
})

test('editing an in-flight request invalidates its reply and lets a new request run', async ({ page }) => {
  const stale = { ...fixtures.recommendations, body: { ...run, recommendation_id: 999 } }
  const reply = held(stale)
  let first = true
  const { sent } = api(page, {
    '/api/recommendations': route => {
      if (first) {
        first = false
        return reply.handle(route)
      }
      return fulfill(route, fixtures.recommendations)
    },
  })
  await open(page)
  await fill(page)
  await submit(page).click()
  await reply.reached
  await expect(page.getByRole('button', { name: 'Requesting…' })).toBeDisabled()

  await page.getByLabel('Spendable gold').fill('5000000')

  await page.getByLabel('Active Offers').fill('[]')
  await expect(submit(page)).toBeEnabled()
  await expect(outcome(page)).toHaveCount(0)
  await submit(page).click()
  await expect(outcome(page).getByRole('heading', { name: `Recommendation ${run.recommendation_id}` })).toBeVisible()
  expect(sent).toHaveLength(2)
  expect(sent[1].key).not.toBe(sent[0].key)
  expect(JSON.parse(sent[1].body).gold).toBe(5000000)

  reply.release()
  await expect(outcome(page).getByRole('heading', { name: 'Recommendation 999' })).toHaveCount(0)
})

// Each failure: the recorded response, the heading it renders, and whether
// Retry (same key, same body) is offered.
const failures = [
  ['recommendations_unavailable', 'Market scoring is unavailable', true, /Try again later/],
  ['recommendations_key_reused', 'This request was already used', false, /Submit again to start a new request/],
  ['recommendations_invalid', 'Flip rejected these inputs', false, /horizon_minutes must be one of/],
  ['recommendations_pending', 'Verify your email', false, /must be verified/],
  ['recommendations_failed', 'Recommendations could not be created', true, /saved nothing/],
]

for (const [name, heading, canRetry, text] of failures) {
  test(`${fixtures[name].status} ${fixtures[name].body.code} renders its own recoverable message`, async ({ page }) => {
    const { answers, sent } = api(page, { '/api/recommendations': fixtures[name] })
    await open(page)
    await fill(page)
    await submit(page).click()
    const alert = page.getByRole('alert')
    await expect(alert.getByRole('heading', { name: heading })).toBeFocused()
    await expect(alert).toContainText(text)
    await expect(page.locator('article.suggestion')).toHaveCount(0)
    await expect(alert.getByRole('button', { name: 'Retry' })).toHaveCount(canRetry ? 1 : 0)
    await expect(submit(page)).toBeEnabled()

    answers['/api/recommendations'] = fixtures.recommendations
    if (canRetry) {
      await alert.getByRole('button', { name: 'Retry' }).click()
      expect(sent.at(-1).key).toBe(sent[0].key)
    } else {
      await submit(page).click()
      expect(sent.at(-1).key).not.toBe(sent[0].key)
    }
    await expect(outcome(page).getByRole('heading', { name: `Recommendation ${run.recommendation_id}` })).toBeVisible()
    expect(sent.at(-1).body).toBe(sent[0].body)
  })
}

test('the pending-Account 403 links to email verification', async ({ page }) => {
  api(page, { '/api/recommendations': fixtures.recommendations_pending })
  await open(page)
  await fill(page)
  await submit(page).click()
  await page.getByRole('alert').getByRole('link', { name: 'Enter a verification link' }).click()
  await expect(page).toHaveURL(/\/verify-email$/)
})

test('a 429 waits out Retry-After before retrying the same request', async ({ page }) => {
  const limited = fixtures.recommendations_rate_limited
  const { answers, sent } = api(page, { '/api/recommendations': limited })
  await open(page)
  await fill(page)
  await submit(page).click()
  const alert = page.getByRole('alert')
  await expect(alert.getByRole('heading', { name: 'Too many requests' })).toBeFocused()
  await expect(alert).toContainText(`Retry in ${limited.headers['Retry-After']} second`)
  await expect(alert.getByRole('button', { name: 'Retry available shortly' })).toBeDisabled()
  await expect(alert.getByRole('button', { name: 'Retry', exact: true })).toBeEnabled({ timeout: 5000 })

  answers['/api/recommendations'] = fixtures.recommendations
  await alert.getByRole('button', { name: 'Retry', exact: true }).click()
  await expect(outcome(page).getByRole('heading', { name: `Recommendation ${run.recommendation_id}` })).toBeVisible()
  expect(sent).toHaveLength(2)
  expect(sent[1].key).toBe(sent[0].key)
})

test('an unreadable success is an error, never a fabricated Suggestion', async ({ page }) => {
  const broken = { status: 200, body: { ...run, items: [{ ...run.items[0], buy: null }] } }
  api(page, { '/api/recommendations': broken })
  await open(page)
  await fill(page)
  await submit(page).click()
  await expect(page.getByRole('heading', { name: 'Unreadable response' })).toBeFocused()
  await expect(page.locator('article.suggestion')).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Retry' })).toBeVisible()
})

const invalid = [
  ['Spendable gold', { gold: '-5' }, 'gold', /whole number of coins/],
  ['Spendable gold', { gold: '9007199254740992' }, 'gold', /whole number of coins/],
  ['Spendable gold', { gold: '' }, 'gold', /Enter your spendable gold/],
  ['Spendable gold', { gold: '1,2' }, 'gold', /whole number of coins/],
  ['Spendable gold', { gold: '1 2' }, 'gold', /whole number of coins/],
  ['Free Slots', { slots: '9' }, 'slots', /0 to 8/],
  ['Free Slots', { slots: '1.5' }, 'slots', /0 to 8/],
  ['Skip item ids (optional)', { skip: '4151 4151' }, 'skip', /listed twice/],
  ['Holding item ids (optional)', { holding: '0' }, 'holding', /positive whole numbers/],
  ['Holding item ids (optional)', { holding: 'abc' }, 'holding', /positive whole numbers/],
]

for (const [label, values, name, message] of invalid) {
  test(`invalid ${name} ${JSON.stringify(values[name])} is rejected at its field`, async ({ page, apiRequests }) => {
    api(page)
    await open(page)
    await fill(page, values)
    await submit(page).click()
    const input = page.getByLabel(label)
    await expect(input).toBeFocused()
    await expect(input).toHaveAttribute('aria-invalid', 'true')
    await expect(input).toHaveAccessibleDescription(message)
    expect(paths(apiRequests)).not.toContain('/api/recommendations')

    await input.fill(name === 'gold' ? '1' : name === 'slots' ? '1' : '')
    await expect(input).not.toHaveAttribute('aria-invalid', 'true')
  })
}

test('the first invalid field takes focus when several are wrong', async ({ page }) => {
  api(page)
  await open(page)
  await fill(page, { gold: 'lots', slots: '12', skip: '-1' })
  await submit(page).click()
  await expect(page.getByLabel('Spendable gold')).toBeFocused()
  await expect(page.locator('.field-error')).toHaveCount(3)
})

test('the workspace works from the keyboard', async ({ page }) => {
  const { sent } = api(page)
  await open(page)
  await page.getByLabel('Spendable gold').focus()
  await page.keyboard.type('5000000')
  await page.keyboard.press('Tab')
  await page.keyboard.type('3')
  await page.keyboard.press('Tab')
  await page.keyboard.type('[]')
  await page.keyboard.press('Tab')
  await page.keyboard.press('Enter')
  await expect(outcome(page).getByRole('heading', { name: `Recommendation ${run.recommendation_id}` })).toBeFocused()
  expect(JSON.parse(sent[0].body)).toEqual({ gold: 5000000, slots: 3, active_offers: [], horizon_minutes: preferences.default_horizon_minutes })
})

test('preferences that cannot be loaded offer a retry and send no run', async ({ page, apiRequests }) => {
  const { answers } = api(page, { '/api/preferences': route => route.abort('internetdisconnected') })
  await page.goto('/')
  await expect(page.getByRole('alert').getByRole('heading', { name: 'Preferences could not be loaded' })).toBeVisible()
  await expect(form(page)).toHaveCount(0)
  answers['/api/preferences'] = fixtures.preferences
  await page.getByRole('button', { name: 'Try again' }).click()
  await expect(form(page)).toBeVisible()
  expect(paths(apiRequests)).not.toContain('/api/recommendations')
})
