import { openBillingTask } from './billing-helpers'
import { writeFile } from 'node:fs/promises'
import { expect, test } from '@playwright/test'
import { z } from 'zod'
import { registerVerified } from './qa'

const stripeURL = process.env.FLIP_QA_STRIPE_URL
const clockFile = process.env.FLIP_QA_CLOCK_FILE
if (!stripeURL || !clockFile)
  throw new Error(
    'Billing interval journey needs fake Stripe and the QA clock file',
  )

test('monthly membership previews annual charge, schedules one future and renews at the chosen price', async ({
  page,
  request,
}) => {
  test.setTimeout(180_000)
  await registerVerified(
    page,
    'billing-interval@example.com',
    'billing interval browser journey password',
  )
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
  await page.getByRole('link', { name: 'View plan and billing' }).click()
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('3 Characters')

  await openBillingTask(page, 'Billing schedule')
  await page.getByRole('button', { name: 'Review annual billing' }).click()
  await expect(
    page.getByText(/3 Character slots.*\$20\.00 annual at renewal/),
  ).toBeVisible()
  await page.getByRole('button', { name: 'Schedule annual billing' }).click()
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('Next change')
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('3 Character slots · annual')

  const summary = z
    .object({
      capacity: z.literal(3),
      interval: z.literal('monthly'),
      future: z.object({
        interval: z.literal('annual'),
        capacity: z.literal(3),
        effective_at_ms: z.number(),
      }),
    })
    .parse(await (await page.request.get('/api/billing')).json())
  const boundary = Math.floor(summary.future.effective_at_ms / 1000)
  const state = z
    .object({ subscriptions: z.array(z.object({ id: z.string() })) })
    .parse(await (await request.get(stripeURL + '/_fake/state')).json())
  const sub = state.subscriptions[0]?.id
  expect(sub).toBeTruthy()
  await writeFile(clockFile, String(boundary))
  expect(
    (
      await request.post(stripeURL + '/_fake/clock', {
        data: { unix: boundary },
      })
    ).status(),
  ).toBe(200)
  expect(
    (
      await request.post(
        stripeURL + `/_fake/subscriptions/${sub}/pay-invoice`,
        { data: {} },
      )
    ).status(),
  ).toBe(200)
  await expect
    .poll(async () => {
      const current = z
        .object({ capacity: z.number(), interval: z.string() })
        .parse(await (await page.request.get('/api/billing')).json())
      return `${current.capacity} ${current.interval}`
    })
    .toBe('3 annual')
  await page.reload()
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('3 Characters')
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('$20.00 / year')
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('annual billing')
})
