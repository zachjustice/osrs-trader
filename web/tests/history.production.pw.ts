import AxeBuilder from '@axe-core/playwright'
import { expect, test } from '@playwright/test'
import { readFile } from 'node:fs/promises'
import { z } from 'zod'
import { mailedLink } from './qa'

const password = 'history browser journey password'

test('History keeps one owned snapshot through the compiled HTTPS deployment', async ({
  page,
  request,
}, testInfo) => {
  test.setTimeout(120_000)
  const email = `history-${testInfo.project.name}@example.com`
  await page.goto('/register')
  await page.getByLabel('Display name').fill('History Operator')
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Create Account' }).click()
  await expect(
    page.getByRole('heading', { name: 'Check your email' }),
  ).toBeVisible()
  await page.getByRole('link', { name: 'Go to sign in' }).click()
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(
    page.getByRole('heading', { name: 'Verify your email' }),
  ).toBeVisible()
  await page.goto(await mailedLink(email, 'Verify your email address'))
  await page.getByRole('button', { name: 'Verify email' }).click()
  await page.getByRole('link', { name: 'Continue to History' }).click()
  await expect(
    page.getByRole('heading', { level: 1, name: 'History' }),
  ).toBeVisible()
  await expect(page.getByText('Your first Flip starts here')).toBeVisible()
  await expect(page.getByText(/RuneLite Plugin/)).toBeVisible()

  const now = Date.now()
  const ready = z
    .object({
      event: z.literal('ready'),
      plugin: z.object({
        authorization_url: z.string(),
        client_id: z.string(),
        redirect_uri: z.string(),
        code_verifier: z.string(),
      }),
    })
    .parse(
      JSON.parse(
        (await readFile(process.env.FLIP_QA_EVENTS ?? '', 'utf8')).split(
          '\n',
        )[0] ?? '',
      ),
    )
  const authorization = await page.request.get(ready.plugin.authorization_url, {
    headers: { Accept: 'application/json' },
  })
  expect(authorization.status()).toBe(200)
  const { request_id } = z
    .object({ request_id: z.string() })
    .parse(await authorization.json())
  const csrf = z
    .object({ csrf_token: z.string() })
    .parse(await (await page.request.get('/api/auth/csrf')).json())
  const approved = await page.request.post('/api/auth/authorize/approve', {
    data: { request_id },
    headers: { 'X-CSRF-Token': csrf.csrf_token, Referer: page.url() },
    maxRedirects: 0,
  })
  expect(approved.status()).toBe(303)
  const code = new URL(approved.headers()['location'] ?? '').searchParams.get(
    'code',
  )
  expect(code).toBeTruthy()
  const exchanged = await request.post('/api/auth/token', {
    form: {
      grant_type: 'authorization_code',
      client_id: ready.plugin.client_id,
      code: code ?? '',
      redirect_uri: ready.plugin.redirect_uri,
      code_verifier: ready.plugin.code_verifier,
    },
  })
  expect(exchanged.status()).toBe(200)
  const { access_token } = z
    .object({ access_token: z.string() })
    .parse(await exchanged.json())
  const parent = (
    uuid: string,
    buy: boolean,
    price: number,
    qty: number,
    completed: number,
    item: { item_id: number; item_name: string } = {
      item_id: 1,
      item_name: 'Fire rune',
    },
    posted: number | null = completed - 60_000,
  ) => ({
    uuid,
    origin: 'imported',
    ...item,
    is_buy: buy,
    price,
    qty_filled: qty,
    qty_total: qty,
    slot: null,
    state: buy ? 'BOUGHT' : 'SOLD',
    completed_at_ms: completed,
    posted_at_ms: posted,
  })
  // One partial Vial sell: two of its four items come from a buy with no
  // posting time, one from a buy two days old, and one has no buy at all.
  const vial = { item_id: 229, item_name: 'Vial' }
  const upload = await request.post('/api/offers', {
    headers: { Authorization: `Bearer ${access_token}` },
    data: {
      offers: [
        parent('history-buy', true, 10, 22, now - 8 * 86400000),
        ...Array.from({ length: 22 }, (_, i) =>
          parent(
            'history-sell-' + i,
            false,
            i === 0 ? 20 : i === 1 ? 5 : 10,
            1,
            now - i * 60_000,
          ),
        ),
        parent(
          'history-vial-buy-1',
          true,
          100,
          2,
          now - 3 * 86400000,
          vial,
          null,
        ),
        parent(
          'history-vial-buy-2',
          true,
          200,
          1,
          now - 2 * 86400000,
          vial,
          now - 2 * 86400000 - 3_600_000,
        ),
        parent('history-vial-sell', false, 300, 4, now - 30 * 60_000, vial),
      ],
    },
  })
  expect(upload.status(), await upload.text()).toBe(200)
  const api = await page.request.get('/api/history')
  expect(api.status()).toBe(200)
  const snapshot = z
    .object({
      summary: z.object({ profit: z.number(), flip_count: z.number() }),
      buckets: z.array(z.object({ cumulative_profit: z.number() })),
      next_cursor: z.string().nullable(),
    })
    .parse(await api.json())
  expect(snapshot.summary).toMatchObject({ profit: 487, flip_count: 23 })
  expect(snapshot.buckets[0]?.cumulative_profit).toBe(0)
  expect(snapshot.buckets.at(-1)?.cumulative_profit).toBe(487)
  expect(snapshot.next_cursor).toBeTruthy()
  let mode: 'loading' | 'success' | 'failure' = 'loading'
  await page.route('**/api/history**', async (route) => {
    if (mode === 'loading')
      await new Promise((resolve) => setTimeout(resolve, 700))
    if (mode === 'failure')
      await route.fulfill({
        status: 503,
        contentType: 'application/json',
        body: JSON.stringify({ code: 'unavailable', detail: 'Try again.' }),
      })
    else await route.continue()
  })
  await page.reload()
  await expect(page.getByText('Loading History…')).toBeVisible()
  await expect(
    page.getByRole('slider', { name: 'Cumulative profit' }),
  ).toBeVisible()
  const slider = page.getByRole('slider', { name: 'Cumulative profit' })
  await slider.focus()
  await page.keyboard.press('Home')
  await expect(slider).toHaveAttribute('aria-valuenow', '0')
  await page.keyboard.press('End')
  await expect(slider).toHaveAttribute('aria-valuetext', /\+487 gold/)
  await expect(
    page.getByRole('table', { name: /Cumulative profit after tax/ }),
  ).toContainText('+487 gp')
  expect(
    (
      await new AxeBuilder({ page })
        .withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'])
        .analyze()
    ).violations,
  ).toEqual([])
  await testInfo.attach('history-overview', {
    body: await page.screenshot({ fullPage: true }),
    contentType: 'image/png',
  })
  if (process.env.FLIP_HISTORY_SCREENSHOTS)
    await page.screenshot({
      path: `${process.env.FLIP_HISTORY_SCREENSHOTS}/${testInfo.project.name}-overview.png`,
      fullPage: true,
    })
  await page.keyboard.press('ArrowLeft')
  await expect(slider).toHaveAttribute('aria-valuenow', '6')
  await slider.click({ position: { x: 1, y: 80 } })
  await expect(slider).toHaveAttribute('aria-valuenow', '0')
  if (testInfo.project.name === 'phone-390') {
    await slider.tap()
    await expect(slider).not.toHaveAttribute('aria-valuenow', '0')
  }
  await page.getByRole('button', { name: /23 completed Flips/ }).click()
  await expect(page.getByRole('tab', { name: 'Flips' })).toHaveAttribute(
    'aria-selected',
    'true',
  )
  const rows = page
    .getByRole('table', { name: /Completed Flips/ })
    .getByRole('row')
  await expect(rows).toHaveCount(21)
  await expect(rows.nth(1)).toContainText('+10 gp')
  await expect(rows.nth(2)).toContainText('-5 gp')
  expect(
    (
      await new AxeBuilder({ page })
        .withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'])
        .analyze()
    ).violations,
  ).toEqual([])
  if (testInfo.project.name === 'phone-390') {
    for (const cell of await rows.nth(1).getByRole('cell').all())
      await expect(cell).toBeInViewport()
  }
  await testInfo.attach('history-flips', {
    body: await page.screenshot({ fullPage: true }),
    contentType: 'image/png',
  })
  if (process.env.FLIP_HISTORY_SCREENSHOTS)
    await page.screenshot({
      path: `${process.env.FLIP_HISTORY_SCREENSHOTS}/${testInfo.project.name}-flips.png`,
      fullPage: true,
    })
  await page.getByRole('button', { name: 'Load more Flips' }).click()
  await expect(rows).toHaveCount(24)
  const changed = await request.post('/api/offers', {
    headers: { Authorization: `Bearer ${access_token}` },
    data: {
      offers: [
        parent('history-extra-buy', true, 10, 1, now - 120_000),
        parent('history-extra-sell', false, 13, 1, now - 1),
      ],
    },
  })
  expect(changed.status(), await changed.text()).toBe(200)
  const invalidated = await page.request.get(
    '/api/history?cursor=' + encodeURIComponent(snapshot.next_cursor ?? ''),
  )
  expect(invalidated.status()).toBe(409)
  expect(await invalidated.json()).toMatchObject({
    code: 'snapshot_invalidated',
  })
  await page.getByRole('button', { name: 'Refresh' }).click()
  await expect(page.getByText('24 completed Flips')).toBeVisible()
  await expect(rows).toHaveCount(21)
  const changedAgain = await request.post('/api/offers', {
    headers: { Authorization: `Bearer ${access_token}` },
    data: {
      offers: [
        parent('history-invalidation-buy', true, 10, 1, now - 120_000),
        parent('history-invalidation-sell', false, 14, 1, now - 2),
      ],
    },
  })
  expect(changedAgain.status(), await changedAgain.text()).toBe(200)
  await page.getByRole('button', { name: 'Load more Flips' }).click()
  await expect(page.getByText('25 completed Flips')).toBeVisible()
  await expect(rows).toHaveCount(21)
  await page.getByRole('button', { name: 'Load more Flips' }).click()
  await expect(rows).toHaveCount(26)
  await page
    .getByRole('navigation', { name: 'Main navigation' })
    .getByRole('link', { name: 'Account' })
    .click()
  await page
    .getByRole('navigation', { name: 'Main navigation' })
    .getByRole('link', { name: 'History' })
    .click()
  await expect(page.getByRole('tab', { name: 'Flips' })).toHaveAttribute(
    'aria-selected',
    'true',
  )
  mode = 'failure'
  await page.getByRole('button', { name: 'Refresh' }).click()
  await expect(page.getByText(/Showing results received/)).toBeVisible()
  await expect(rows.nth(1)).toContainText('+10 gp')
  mode = 'success'
  await page.getByRole('button', { name: 'Retry' }).click()
  await expect(page.getByText(/Showing results received/)).toHaveCount(0)

  // Sorting covers the whole selection, from headings by keyboard on wider
  // screens and from the equivalent labelled selects on phones.
  const phone = testInfo.project.name === 'phone-390'
  const status = page.getByRole('status').filter({ hasText: /^Sort/ })
  const header = (name: string) =>
    page.getByRole('columnheader', { name: new RegExp(name) })
  const sortBy = async (
    column: 'Item' | 'Profit',
    order: string,
    presses: number,
  ) => {
    if (phone) {
      await page.getByLabel('Sort by').selectOption({ label: column })
      await page.getByLabel('Order').selectOption({ label: order })
      return
    }
    const button = header(column).getByRole('button')
    await button.focus()
    for (let i = 0; i < presses; i++) await page.keyboard.press('Enter')
    await expect(button).toBeFocused()
  }
  await sortBy('Profit', 'Highest first', 1)
  await expect(status).toHaveText('Sorted by Profit, descending')
  await expect(header('Profit')).toHaveAttribute('aria-sort', 'descending')
  await expect(rows.nth(1)).toContainText('Vial')
  await expect(rows.nth(1)).toContainText('+482 gp')
  await expect(page.getByText('25 completed Flips')).toBeVisible()
  await expect(rows).toHaveCount(21)
  await sortBy('Profit', 'Lowest first', 1)
  await expect(status).toHaveText('Sorted by Profit, ascending')
  await expect(rows.nth(1)).toContainText('-5 gp')
  await sortBy('Item', 'Z to A', 2)
  await expect(status).toHaveText('Sorted by Item, descending')
  await expect(header('Item')).toHaveAttribute('aria-sort', 'descending')
  await expect(rows.nth(1).getByRole('rowheader')).toContainText(
    'Partial record',
  )

  // One Flip expands inline by keyboard and explains its exact figures.
  const vialDetails = page.getByRole('button', { name: /^Details for Vial/ })
  await vialDetails.focus()
  await page.keyboard.press('Space')
  await expect(vialDetails).toHaveAttribute('aria-expanded', 'true')
  await expect(vialDetails).toBeFocused()
  const detail = page.locator(
    '#' + ((await vialDetails.getAttribute('aria-controls')) ?? ''),
  )
  await expect(detail).toContainText(
    'Buy costs are known for 3 of 4 items sold. These figures cover only those 3 items.',
  )
  for (const [term, value] of [
    ['Buy cost', '400 gp'],
    ['Sale total', '900 gp'],
    ['GE tax', '−18 gp'],
    ['Received after tax', '882 gp'],
    ['Buy price / item', '≈133.33 gp'],
    ['Sell price / item', '300 gp'],
    ['Time held', '1 day 23 hours to 2 days 23 hours'],
    ['Profit after tax', '+482 gp'],
  ] as const)
    await expect(
      detail
        .locator('dl > div')
        .filter({
          has: page.getByRole('term').getByText(term, { exact: true }),
        })
        .getByRole('definition'),
    ).toHaveText(value)
  await expect(
    detail.getByRole('list', { name: '2 Matched lots' }),
  ).toBeVisible()
  await expect(detail.getByRole('heading')).toHaveCount(0)
  await expect(page.getByRole('combobox', { name: /outcome/i })).toHaveCount(0)
  expect(
    (
      await new AxeBuilder({ page })
        .withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'])
        .analyze()
    ).violations,
  ).toEqual([])
  await testInfo.attach('history-flip-detail', {
    body: await page.screenshot({ fullPage: true }),
    contentType: 'image/png',
  })
  if (process.env.FLIP_HISTORY_SCREENSHOTS)
    await page.screenshot({
      path: `${process.env.FLIP_HISTORY_SCREENSHOTS}/${testInfo.project.name}-detail.png`,
      fullPage: true,
    })
  // Collapsing Vial shifts the rows, so the Fire rune Flip is named exactly.
  const fireName =
    (await rows
      .nth(3)
      .getByRole('button', { name: /^Details for Fire rune/ })
      .getAttribute('aria-label')) ?? ''
  const fireDetails = page.getByRole('button', { name: fireName, exact: true })
  await fireDetails.click()
  await expect(fireDetails).toHaveAttribute('aria-expanded', 'true')
  await expect(vialDetails).toHaveAttribute('aria-expanded', 'false')
  await expect(page.getByText(/Buy costs are known/)).toHaveCount(0)
  await vialDetails.click()
  await expect(fireDetails).toHaveAttribute('aria-expanded', 'false')

  // Load more continues the same order, and focus moves to the first new
  // Flip because the button disappears with the last page.
  await page.getByRole('button', { name: 'Load more Flips' }).click()
  await expect(page.getByText('Showing 25 of 25')).toBeVisible()
  await expect(rows).toHaveCount(27)
  await expect(rows.nth(22).getByRole('button')).toBeFocused()
  await expect(
    page.getByRole('button', { name: 'Load more Flips' }),
  ).toHaveCount(0)

  // Back from another page restores the whole investigation.
  await page
    .getByRole('navigation', { name: 'Main navigation' })
    .getByRole('link', { name: 'Account' })
    .click()
  await expect(
    page.getByRole('heading', { level: 1, name: 'Account' }),
  ).toBeVisible()
  await page.goBack()
  await expect(page.getByRole('tab', { name: 'Flips' })).toHaveAttribute(
    'aria-selected',
    'true',
  )
  await expect(header('Item')).toHaveAttribute('aria-sort', 'descending')
  await expect(rows).toHaveCount(27)
  await expect(vialDetails).toHaveAttribute('aria-expanded', 'true')
  await expect(vialDetails).toBeFocused()
  await expect(page.getByText(/Buy costs are known for 3 of 4/)).toBeVisible()
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true)
  await page.addStyleTag({ content: 'html { font-size: 200% }' })
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true)
  await page
    .getByRole('navigation', { name: 'Main navigation' })
    .getByRole('button', { name: 'Sign out' })
    .click()
  await expect(page.getByRole('heading', { name: 'Sign in' })).toBeVisible()
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(page.getByRole('tab', { name: 'Overview' })).toHaveAttribute(
    'aria-selected',
    'true',
  )
  await page.getByRole('tab', { name: 'Flips' }).click()
  await expect(rows).toHaveCount(21)
  if (phone) {
    await expect(page.getByLabel('Sort by')).toHaveValue('completed_at')
    await expect(page.getByLabel('Order')).toHaveValue('desc')
  } else
    await expect(header('Completed')).toHaveAttribute('aria-sort', 'descending')
  await expect(status).toHaveText('Sorted by Completed, descending')
  await expect(
    page.getByRole('button', { name: /^Details for/, expanded: true }),
  ).toHaveCount(0)

  // A different verified Account starts with its own empty History and none
  // of the previous Account's sort, pages, or expanded detail.
  await page
    .getByRole('navigation', { name: 'Main navigation' })
    .getByRole('button', { name: 'Sign out' })
    .click()
  await expect(page.getByRole('heading', { name: 'Sign in' })).toBeVisible()
  const otherEmail = `history-other-${testInfo.project.name}@example.com`
  await page.goto('/register')
  await page.getByLabel('Display name').fill('Other Operator')
  await page.getByLabel('Email address').fill(otherEmail)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Create Account' }).click()
  await expect(
    page.getByRole('heading', { name: 'Check your email' }),
  ).toBeVisible()
  await page.goto(await mailedLink(otherEmail, 'Verify your email address'))
  await page.getByRole('button', { name: 'Verify email' }).click()
  await page.getByRole('link', { name: 'Continue to sign in' }).click()
  await page.getByLabel('Email address').fill(otherEmail)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(
    page
      .getByRole('navigation', { name: 'Main navigation' })
      .getByRole('button', { name: 'Sign out' }),
  ).toBeVisible()
  await page.goto('/history')
  await expect(page.getByText('Your first Flip starts here')).toBeVisible()
  await expect(
    page.getByRole('table', { name: /Completed Flips/ }),
  ).toHaveCount(0)
})
