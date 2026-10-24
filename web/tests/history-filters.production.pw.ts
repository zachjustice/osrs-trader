import AxeBuilder from '@axe-core/playwright'
import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'
import { z } from 'zod'
import {
  completedOffer,
  pluginUploads,
  primaryCharacterPath,
  registerVerified,
} from './qa'
import { chartPoint } from './chart-point'

// The browser runs in Honolulu while the Account saves Kolkata, so every
// calendar boundary on the page must be Kolkata's: local midnight there is
// 08:30 the previous day in the browser.
test.use({ timezoneId: 'Pacific/Honolulu' })

const password = 'history filter journey password'
const zone = 'Asia/Kolkata'
const day = 86_400_000
const kolkataDate = (ms: number) =>
  new Intl.DateTimeFormat('en-CA', { timeZone: zone }).format(ms)
// Kolkata keeps UTC+05:30 all year.
const kolkataMidnight = (date: string) => Date.parse(date) - 5.5 * 3_600_000

const nav = (page: Page) =>
  page.getByRole('navigation', { name: 'Main navigation' })
const profit = (page: Page) =>
  page.getByRole('group', { name: 'Realized profit' })
const expectProfit = (page: Page, value: string) =>
  expect(profit(page).getByText(value + ' gp', { exact: true })).toBeVisible()
const range = (page: Page, name: string) =>
  page.getByRole('group', { name: 'Date range' }).getByRole('button', { name })
const activeFilters = (page: Page) =>
  page.getByRole('list', { name: 'Active filters' })

async function fitsWithoutPageScroll(page: Page) {
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true)
}

async function noViolations(page: Page) {
  expect(
    (
      await new AxeBuilder({ page })
        .withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'])
        .analyze()
    ).violations,
  ).toEqual([])
}

test('History filters dates in the Account calendar and searches only owned items', async ({
  page,
  request,
}, testInfo) => {
  test.setTimeout(180_000)
  const email = `history-filters-${testInfo.project.name}@example.com`
  await registerVerified(page, email, password)
  await nav(page).getByRole('link', { name: 'Account' }).click()
  await page.locator('#timezone summary').click()
  await page.locator('#timezone').getByLabel('Display timezone').fill(zone)
  await page.getByRole('button', { name: 'Save timezone' }).click()
  await expect(page.getByRole('status')).toContainText(
    'Display timezone saved.',
  )

  // Signed profits after GE tax: Fire 47, -21 and 18 against one earlier
  // buy; Cannonball 18; Nature 94; Law 46 over a year ago.
  const now = Date.now()
  const fire = { id: 554, name: 'Fire rune' }
  const nature = { id: 561, name: 'Nature rune' }
  const law = { id: 563, name: 'Law rune' }
  const cannonball = { id: 2, name: 'Cannonball' }
  const upload = await pluginUploads(page, request)
  const historyPath = await primaryCharacterPath(page, '/history')
  await upload([
    completedOffer('fire-buy', fire, true, 100, 3, now - 40 * day),
    completedOffer('fire-recent', fire, false, 150, 1, now - 3_600_000),
    completedOffer('fire-loss', fire, false, 80, 1, now - 3 * day),
    completedOffer('fire-older', fire, false, 120, 1, now - 20 * day),
    completedOffer('ball-buy', cannonball, true, 100, 1, now - 5 * day),
    completedOffer('ball-sell', cannonball, false, 120, 1, now - 2 * day),
    completedOffer('nature-buy', nature, true, 200, 1, now - 50 * day),
    completedOffer('nature-sell', nature, false, 300, 1, now - 10 * day),
    completedOffer('law-buy', law, true, 150, 1, now - 401 * day),
    completedOffer('law-sell', law, false, 200, 1, now - 400 * day),
  ])

  const history = z.object({
    start_ms: z.number().nullable(),
    end_ms: z.number(),
    timezone: z.string(),
    summary: z.object({ profit: z.number(), flip_count: z.number() }),
  })
  const today = kolkataDate(now)
  const seven = history.parse(
    await (await page.request.get(historyPath)).json(),
  )
  expect(seven).toMatchObject({
    timezone: zone,
    start_ms: kolkataMidnight(today) - 6 * day,
    end_ms: kolkataMidnight(today) + day,
    summary: { profit: 44, flip_count: 3 },
  })

  await nav(page).getByRole('link', { name: 'Analytics' }).click()
  await expect(range(page, '7 days')).toHaveAttribute('aria-pressed', 'true')
  await expectProfit(page, '+44')
  const applied = page.getByText(/ · Asia\/Kolkata$/)
  await expect(applied).toContainText(zone)
  await expect(applied).toContainText('12:00 AM up to')
  await expect(activeFilters(page)).toHaveCount(0)

  await range(page, '24 hours').click()
  await expectProfit(page, '+47')
  await expect(
    page.getByRole('button', { name: /1 completed Flips/ }),
  ).toBeVisible()
  await expect(activeFilters(page)).toContainText('24 hours')
  await page.getByRole('tab', { name: 'Flips' }).click()
  await expect(range(page, '24 hours')).toHaveAttribute('aria-pressed', 'true')
  const rows = page
    .getByRole('table', { name: /Completed Flips/ })
    .getByRole('row')
  await expect(rows).toHaveCount(2)
  await expect(rows.nth(1)).toContainText('+47 gp')
  await page.getByRole('tab', { name: 'Overview' }).click()

  await range(page, '30 days').click()
  await expectProfit(page, '+156')

  await range(page, 'All time').click()
  await expectProfit(page, '+202')
  await expect(applied).toContainText('Every Flip up to')
  const slider = page.getByRole('slider', { name: 'Cumulative profit' })
  await slider.focus()
  await page.keyboard.press('End')
  await expect(slider).toHaveAttribute('aria-valuetext', /\+202 gold/)
  await expect(slider).toHaveAttribute('aria-valuetext', /^Week of /)
  await page.keyboard.press('Home')
  await expect(slider).toHaveAttribute(
    'aria-valuetext',
    /Start of range, 0 gold/,
  )
  await expect(
    page.getByRole('table', { name: /exact values by week/ }),
  ).toContainText('+202 gp')
  await slider.scrollIntoViewIfNeeded()
  const maximum = Number(await slider.getAttribute('aria-valuemax'))
  const points: Array<[number, number]> = [
    [46, 0],
    [410, Math.round(maximum / 2)],
    [774, maximum],
  ]
  for (const [x, expected] of points) {
    const point = await chartPoint(page, '.history-chart', x, 140)
    await page.mouse.move(point.x, point.y)
    await expect(slider).toHaveAttribute('aria-valuenow', String(expected))
  }

  // Partial, case-insensitive names over owned items; a typed search is
  // applied on submit and a suggestion selects by item identity.
  const search = page.getByRole('searchbox', { name: 'Search your items' })
  await search.fill('RUNE')
  const matching = page.getByRole('list', { name: 'Matching items' })
  await expect(matching.getByRole('button')).toHaveText([
    'Fire rune',
    'Law rune',
    'Nature rune',
  ])
  await search.press('Enter')
  await expect(activeFilters(page)).toContainText('Name contains “RUNE”')
  await expectProfit(page, '+184')
  await search.fill('nat')
  await page
    .getByRole('list', { name: 'Matching items' })
    .getByRole('button', { name: 'Nature rune' })
    .click()
  await expect(search).toHaveValue('')
  await expect(activeFilters(page)).toContainText('Item: Nature rune')
  await expect(activeFilters(page)).not.toContainText('Name contains')
  await expectProfit(page, '+94')
  await page.getByRole('tab', { name: 'Flips' }).click()
  await expect(rows).toHaveCount(2)
  await expect(rows.nth(1)).toContainText('Nature rune')
  await noViolations(page)
  await fitsWithoutPageScroll(page)
  await testInfo.attach('history-filters-flips', {
    body: await page.screenshot({ fullPage: true }),
    contentType: 'image/png',
  })

  // Back after leaving restores the same selection and tab.
  await nav(page).getByRole('link', { name: 'Account' }).click()
  await expect(
    page.getByRole('heading', { level: 1, name: 'Account' }),
  ).toBeVisible()
  await page.goBack()
  await expect(page.getByRole('tab', { name: 'Flips' })).toHaveAttribute(
    'aria-selected',
    'true',
  )
  await expect(range(page, 'All time')).toHaveAttribute('aria-pressed', 'true')
  await expect(activeFilters(page)).toContainText('Item: Nature rune')
  await expect(rows).toHaveCount(2)

  await page.getByRole('button', { name: 'Remove Item: Nature rune' }).click()
  await expect(page.getByText('6 completed Flips')).toBeVisible()
  await page.getByRole('button', { name: 'Clear filters' }).click()
  await expect(range(page, '7 days')).toHaveAttribute('aria-pressed', 'true')
  await expect(page.getByText('3 completed Flips')).toBeVisible()
  await page.getByRole('tab', { name: 'Overview' }).click()

  // Inclusive custom dates are whole Kolkata dates.
  const olderDate = kolkataDate(now - 20 * day)
  const custom = history.parse(
    await (
      await page.request.get(
        `${historyPath}?range=custom&start_date=${olderDate}&end_date=${olderDate}`,
      )
    ).json(),
  )
  expect(custom).toMatchObject({
    start_ms: kolkataMidnight(olderDate),
    end_ms: kolkataMidnight(olderDate) + day,
    summary: { profit: 18, flip_count: 1 },
  })
  await range(page, 'Custom').click()
  const from = page.getByLabel('From')
  const through = page.getByLabel('Through')
  await expect(from).toHaveValue(kolkataDate(now - 6 * day))
  await expect(through).toHaveValue(today)
  await from.fill(olderDate)
  await through.fill(olderDate)
  await expectProfit(page, '+18')
  await expect(applied).toContainText('12:00 AM up to')
  await expect(applied).toContainText(zone)
  await from.fill(kolkataDate(now - 19 * day))
  await expect(
    page.getByText('The start date must be on or before the end date.'),
  ).toBeVisible()
  await expect(from).toHaveAttribute('aria-invalid', 'true')
  await expect(page.getByRole('button', { name: 'Refresh' })).toBeDisabled()
  const emptyDate = kolkataDate(now - 100 * day)
  await from.fill(emptyDate)
  await through.fill(emptyDate)
  await expect(
    page.getByRole('heading', { name: 'No Flips match these filters' }),
  ).toBeVisible()
  const clear = page.getByRole('button', { name: 'Clear filters' })
  await expect(clear).toHaveCount(2)
  await clear.last().click()
  await expectProfit(page, '+44')

  // A late answer for an earlier selection never stands in for the current
  // one, and a failed new selection shows no earlier totals.
  const slow = (url: URL) =>
    url.pathname === historyPath && url.searchParams.get('range') === '30d'
  await page.route(slow, async (route) => {
    await new Promise((resolve) => setTimeout(resolve, 1_500))
    await route.continue()
  })
  await range(page, '30 days').click()
  await range(page, '24 hours').click()
  await expectProfit(page, '+47')
  await page.waitForTimeout(2_000)
  await expectProfit(page, '+47')
  await expect(range(page, '24 hours')).toHaveAttribute('aria-pressed', 'true')
  await page.unroute(slow)
  await range(page, 'All time').click()
  await expectProfit(page, '+202')
  let failing = true
  const ball = (url: URL) =>
    url.pathname === historyPath && url.searchParams.get('query') === 'ball'
  await page.route(ball, async (route) => {
    if (failing)
      await route.fulfill({
        status: 503,
        contentType: 'application/json',
        body: JSON.stringify({ code: 'unavailable', detail: 'Try again.' }),
      })
    else await route.continue()
  })
  await search.fill('ball')
  await search.press('Enter')
  await expect(
    page.getByText(/Couldn’t load Analytics for this selection/),
  ).toBeVisible()
  await expect(profit(page)).toHaveCount(0)
  await expect(page.getByText(/Showing results received/)).toHaveCount(0)
  failing = false
  await page.getByRole('button', { name: 'Retry' }).click()
  await expectProfit(page, '+18')
  await page.unroute(ball)
  await noViolations(page)
  await fitsWithoutPageScroll(page)
  await testInfo.attach('history-filters-overview', {
    body: await page.screenshot({ fullPage: true }),
    contentType: 'image/png',
  })
  if (process.env.FLIP_HISTORY_SCREENSHOTS)
    await page.screenshot({
      path: `${process.env.FLIP_HISTORY_SCREENSHOTS}/${testInfo.project.name}-filters.png`,
      fullPage: true,
    })

  // Sign-out ends the investigation; signing back in starts fresh.
  await nav(page).getByRole('button', { name: 'Sign out' }).click()
  await expect(page.getByRole('heading', { name: 'Sign in' })).toBeVisible()
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(range(page, '7 days')).toHaveAttribute('aria-pressed', 'true')
  await expect(activeFilters(page)).toHaveCount(0)
  await expectProfit(page, '+44')
})
