import { expect, fulfill, held, loadFixtures, test } from './support.js'

// Accept and Skip on the Suggestions of the current run (issue #186). Every
// /api/** response is a live server response recorded by
// e2e/cli_web_workspace_recommendations_test.go (workspace-responses.json);
// see support.js. Regenerate it there with -update; never edit it by hand.
const fixtures = loadFixtures('workspace-responses')
const run = fixtures.recommendations.body
const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/

const card = (page, index = 0) => page.locator('article.suggestion').nth(index)
const accept = (page, index = 0) => card(page, index).getByRole('button', { name: 'Accept' })
const skip = (page, index = 0) => card(page, index).getByRole('button', { name: 'Skip' })

// api answers each path from the named fixtures and records every POST
// /api/decisions with its exact body.
function api(page, decision = fixtures.decision_recorded) {
  const current = { '/api/me': fixtures.me, '/api/auth/csrf': fixtures.csrf, '/api/preferences': fixtures.preferences, '/api/recommendations': fixtures.recommendations, '/api/decisions': decision }
  const sent = []
  page.route('**/api/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path === '/api/decisions') sent.push(JSON.parse(request.postData()))
    const answer = current[path]
    if (!answer) return route.abort()
    return typeof answer === 'function' ? answer(route) : fulfill(route, answer)
  })
  return { answers: current, sent }
}

async function runIt(page) {
  await page.goto('/')
  await page.getByLabel('Spendable gold').fill('10000000')
  await page.getByLabel('Active Offers').fill('[]')
  await page.getByLabel('Free Slots').fill('8')
  await page.getByRole('button', { name: 'Get Recommendations' }).click()
  await expect(card(page)).toBeVisible()
}

test('Accept and Skip each send exactly the rendered values under a fresh decision_id', async ({ page }) => {
  const { sent } = api(page)
  await runIt(page)
  await accept(page, 0).click()
  await expect(card(page, 0).getByText('Accepted — recorded.')).toBeVisible()
  await skip(page, 1).click()
  await expect(card(page, 1).getByText('Skipped — recorded.')).toBeVisible()

  expect(sent).toHaveLength(2)
  for (const [index, action] of [[0, 'accept'], [1, 'skip']]) {
    const item = run.items[index]
    const { decision_id, ...rest } = sent[index]
    expect(decision_id).toMatch(uuid)
    expect(rest).toEqual({ recommendation_id: run.recommendation_id, item_id: item.item_id, action, buy: item.buy, sell: item.sell, qty: item.qty, net_unit: item.net_unit })
  }
  expect(sent[0].decision_id).not.toBe(sent[1].decision_id)
  // A recorded Suggestion is decided: its controls stay disabled.
  await expect(accept(page, 0)).toBeDisabled()
  await expect(skip(page, 0)).toBeDisabled()
  await expect(accept(page, 2)).toBeEnabled()
})

test('a double-click sends one request and the controls stay disabled until it resolves', async ({ page }) => {
  const pending = held(fixtures.decision_recorded)
  const { sent } = api(page, pending.handle)
  await runIt(page)
  await accept(page).dblclick()
  await pending.reached
  await expect(accept(page)).toBeDisabled()
  await expect(skip(page)).toBeDisabled()
  expect(sent).toHaveLength(1)
  pending.release()
  await expect(card(page).getByText('Accepted — recorded.')).toBeVisible()
  expect(sent).toHaveLength(1)
})

test('a lost reply is retried with the original decision_id and body, and recorded:false is a success', async ({ page }) => {
  const { answers, sent } = api(page, route => route.abort('internetdisconnected'))
  await runIt(page)
  await skip(page).click()
  const alert = card(page).getByRole('alert')
  await expect(alert).toContainText('may or may not have been recorded')
  await expect(alert).toBeFocused()
  // Unresolved: no new Decision can be started, only the same one retried.
  await expect(accept(page)).toBeDisabled()
  await expect(skip(page)).toBeDisabled()

  answers['/api/decisions'] = fixtures.decision_replayed
  await alert.getByRole('button', { name: 'Retry' }).click()
  await expect(card(page).getByText('Skipped — recorded.')).toBeVisible()
  expect(sent).toHaveLength(2)
  expect(sent[1]).toEqual(sent[0])
})

for (const [name, status] of [['decision_id_reused', /different Decision/], ['decision_not_found', /no longer has this Suggestion/], ['decision_invalid', /rejected the values on screen/], ['decision_rate_limited', /Retry in 1 second/]]) {
  test(`${name} renders its own message and leaves the payload unchanged`, async ({ page }) => {
    const { answers, sent } = api(page, fixtures[name])
    await runIt(page)
    await accept(page).click()
    const alert = card(page).getByRole('alert')
    await expect(alert).toContainText(status)
    await expect(card(page).getByText('Accepted — recorded.')).toHaveCount(0)
    const first = sent[0]
    if (name === 'decision_rate_limited') {
      // Retry waits out Retry-After, then resends the same id and body.
      answers['/api/decisions'] = fixtures.decision_recorded
      await expect(alert.getByRole('button', { name: 'Retry' })).toBeEnabled()
      await alert.getByRole('button', { name: 'Retry' }).click()
      await expect(card(page).getByText('Accepted — recorded.')).toBeVisible()
      expect(sent[1]).toEqual(first)
    } else {
      // Nothing was regenerated or resent: only a deliberate click acts again.
      expect(sent).toHaveLength(1)
      await expect(accept(page)).toBeEnabled()
    }
  })
}

test('a 401 signs the browser out through the shared handling', async ({ page }) => {
  api(page, fixtures.decision_unauthenticated)
  await runIt(page)
  await accept(page).click()
  await expect(page).toHaveURL(/\/login/)
})

test('a new run replaces the Suggestions together with their Decision controls', async ({ page }) => {
  api(page)
  await runIt(page)
  await accept(page).click()
  await expect(card(page).getByText('Accepted — recorded.')).toBeVisible()
  await page.getByRole('button', { name: 'Get Recommendations' }).click()
  await expect(card(page).getByText('Accepted — recorded.')).toHaveCount(0)
  await expect(accept(page)).toBeEnabled()
})

test('Decision controls are keyboard operable and fit the page', async ({ page }) => {
  const { sent } = api(page)
  await runIt(page)
  await accept(page).focus()
  await page.keyboard.press('Enter')
  await expect(card(page).getByText('Accepted — recorded.')).toBeVisible()
  expect(sent).toHaveLength(1)
  expect(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)).toBe(false)
})
