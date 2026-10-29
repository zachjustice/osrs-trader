import { inspectBilling } from './billing-helpers'
import { readFile, writeFile } from 'node:fs/promises'
import { expect, test } from '@playwright/test'
import type { APIRequestContext, Page } from '@playwright/test'
import { z } from 'zod'
import { detectCharacter, pluginBearer, registerVerified } from './qa'

const stripeURL = process.env.FLIP_QA_STRIPE_URL
const clockFile = process.env.FLIP_QA_CLOCK_FILE
if (!stripeURL || !clockFile)
  throw new Error(
    'Billing grace journey needs fake Stripe and the QA clock file',
  )

const day = 24 * 60 * 60
const characterState = z.object({
  characters: z.array(
    z.object({
      display_label: z.string(),
      slot_kind: z.enum(['free', 'purchased']).nullable(),
      access_decision: z.object({ state: z.string() }),
    }),
  ),
})
const graceState = z.object({
  plan: z.enum(['free', 'paid']),
  renewal_grace: z
    .object({ deadline_ms: z.number(), expired: z.boolean() })
    .optional(),
})

async function stripeAt(request: APIRequestContext, unix: number) {
  expect(
    (
      await request.post(stripeURL + '/_fake/clock', { data: { unix } })
    ).status(),
  ).toBe(200)
}
async function access(page: Page) {
  const { characters } = characterState.parse(
    await (await page.request.get('/api/characters')).json(),
  )
  return Object.fromEntries(
    characters.map((character) => [
      character.display_label,
      `${character.access_decision.state}/${character.slot_kind ?? ''}`,
    ]),
  )
}
async function grace(page: Page) {
  return graceState.parse(await (await page.request.get('/api/billing')).json())
}

// Fake Stripe's clock runs a week behind the server's QA clock: the renewal
// failed a week ago, so its deadline is a minute ahead of the server, inside
// the day a Browser session stays signed in.
test('a failed renewal keeps paid access until the deadline, falls back to the Primary, and payment restores the plan', async ({
  page,
  request,
}) => {
  test.setTimeout(180_000)
  const start = Number((await readFile(clockFile, 'utf8')).trim())
  await registerVerified(
    page,
    'billing-grace@example.com',
    'billing grace browser journey password',
  )
  await stripeAt(request, start - 8 * day)
  await page.goto('/billing')
  await page.getByLabel('3 Characters').check()
  await page
    .getByRole('button', { name: 'Review purchase', exact: true })
    .click()
  await page
    .getByRole('button', { name: 'Continue to Stripe Checkout' })
    .click()
  await page.getByRole('button', { name: 'Pay', exact: true }).click()
  await expect(page.getByText(/Your payment is confirmed/)).toBeVisible()

  const bearer = await pluginBearer(page, request)
  await detectCharacter(request, bearer, {
    hash: '34211',
    name: 'Grace Main',
    membership: 'member',
  })
  const alt = await detectCharacter(request, bearer, {
    hash: '34212',
    name: 'Grace Alt',
    membership: 'member',
  })
  await page.goto(alt.website_path ?? '')
  await page.getByRole('button', { name: 'Confirm Character' }).click()
  await expect(
    page.getByRole('heading', { name: 'Character confirmed' }),
  ).toBeVisible()

  const failedAt = start - 7 * day + 60
  const deadline = start + 60
  const state = z
    .object({ subscriptions: z.array(z.object({ id: z.string() })) })
    .parse(await (await request.get(stripeURL + '/_fake/state')).json())
  const sub = state.subscriptions[0]?.id ?? ''
  await stripeAt(request, failedAt)
  expect(
    (
      await request.post(stripeURL + `/_fake/subscriptions/${sub}/fail-renewal`)
    ).status(),
  ).toBe(200)

  await test.step('grace shows its deadline and the payment-method remedy', async () => {
    await expect
      .poll(async () => (await grace(page)).renewal_grace?.deadline_ms)
      .toBe(deadline * 1000)
    await page.goto('/billing')
    const notice = page.getByRole('region', { name: 'Renewal payment' })
    await expect(notice).toContainText('Renewal payment failed')
    await expect(notice).toContainText('keep paid access until')
    await expect(
      page.getByRole('region', { name: 'Current membership' }),
    ).toContainText('3 Characters')
    await expect
      .poll(() => access(page))
      .toEqual({
        'Grace Main': 'paid/purchased',
        'Grace Alt': 'paid/purchased',
      })
    await inspectBilling(page, 'renewal-grace')
    await notice.getByRole('button', { name: 'Update payment method' }).click()
    await expect(
      page.getByRole('heading', { name: 'Payment details and invoices' }),
    ).toBeVisible()
    await page.getByRole('link', { name: 'Return' }).click()
  })

  await test.step('a Stripe retry keeps the deadline', async () => {
    await stripeAt(request, failedAt + 3 * day)
    expect(
      (
        await request.post(
          stripeURL + `/_fake/subscriptions/${sub}/retry-invoice`,
        )
      ).status(),
    ).toBe(200)
    await writeFile(clockFile, String(deadline - 1))
    expect((await grace(page)).renewal_grace?.deadline_ms).toBe(deadline * 1000)
    expect(await access(page)).toEqual({
      'Grace Main': 'paid/purchased',
      'Grace Alt': 'paid/purchased',
    })
  })

  await test.step('at the deadline the Primary keeps free access and the purchase form stays closed', async () => {
    await writeFile(clockFile, String(deadline))
    await page.goto('/billing')
    const notice = page.getByRole('region', { name: 'Renewal payment' })
    await expect(notice).toContainText('Renewal payment overdue')
    await inspectBilling(page, 'renewal-overdue')
    await expect(notice).toContainText('Pay the overdue invoice')
    await expect(
      page.getByRole('button', { name: 'Continue to Stripe Checkout' }),
    ).toHaveCount(0)
    expect(await access(page)).toEqual({
      'Grace Main': 'free/free',
      'Grace Alt': 'inactive/',
    })
  })

  await test.step('the free slot changes hands during the fallback', async () => {
    await page.goto('/account')
    const altRow = page
      .locator('#characters')
      .getByRole('list', { name: 'Characters' })
      .getByRole('listitem')
      .filter({ has: page.getByRole('heading', { name: /^Grace Alt/ }) })
    await altRow
      .getByRole('button', {
        name: 'Replace Grace Main with Grace Alt',
        exact: true,
      })
      .click()
    const preview = page.getByRole('form', {
      name: 'Replace Grace Main with Grace Alt confirmation',
    })
    await preview
      .getByRole('button', { name: 'Replace Grace Main', exact: true })
      .click()
    await expect(
      page.locator('#characters').getByRole('status').filter({
        hasText:
          'Grace Alt is active on the free slot, and Grace Main is Inactive.',
      }),
    ).toBeVisible()
  })

  await test.step('paying the overdue invoice restores the plan without the released Primary', async () => {
    await stripeAt(request, start)
    await writeFile(clockFile, String(deadline + 60))
    expect(
      (
        await request.post(
          stripeURL + `/_fake/subscriptions/${sub}/pay-invoice`,
        )
      ).status(),
    ).toBe(200)
    await expect.poll(async () => (await grace(page)).plan).toBe('paid')
    await page.goto('/billing')
    await expect(
      page.getByRole('region', { name: 'Current membership' }),
    ).toContainText(
      'Your overdue payment restored this plan. It covers Grace Alt.',
    )
    await expect(
      page.getByRole('region', { name: 'Renewal payment' }),
    ).toHaveCount(0)
    expect(await access(page)).toEqual({
      'Grace Main': 'inactive/',
      'Grace Alt': 'paid/purchased',
    })
  })
})
