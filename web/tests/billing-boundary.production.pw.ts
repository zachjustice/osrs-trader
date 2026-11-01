import { openBillingTask } from './billing-helpers'
import { writeFile } from 'node:fs/promises'
import { expect, test } from '@playwright/test'
import { z } from 'zod'
import { detectCharacter, pluginBearer, registerVerified } from './qa'

const stripeURL = process.env.FLIP_QA_STRIPE_URL
const clockFile = process.env.FLIP_QA_CLOCK_FILE
if (!stripeURL || !clockFile)
  throw new Error(
    'Billing boundary journey needs fake Stripe and the QA clock file',
  )

const email = 'billing-boundary@example.com'
const password = 'billing boundary browser journey password'
const characterState = z.object({
  characters: z.array(
    z.object({
      display_label: z.string(),
      slot_kind: z.enum(['free', 'purchased']).nullable(),
      access: z.string(),
      is_primary: z.boolean(),
    }),
  ),
})

test('cancellation keeps two Characters active until the exact paid boundary, then falls back to Primary', async ({
  page,
  request,
}) => {
  test.setTimeout(180_000)
  await registerVerified(page, email, password)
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

  const bearer = await pluginBearer(page, request)
  await detectCharacter(request, bearer, {
    hash: '33901',
    name: 'Renewal Main',
    membership: 'member',
  })
  const alt = await detectCharacter(request, bearer, {
    hash: '33902',
    name: 'Renewal Alt',
    membership: 'member',
  })
  await page.goto(alt.website_path ?? '')
  await page.getByRole('button', { name: 'Confirm Character' }).click()
  await expect(
    page.getByRole('heading', { name: 'Character confirmed' }),
  ).toBeVisible()
  const beforeCharacters = characterState.parse(
    await (await page.request.get('/api/characters')).json(),
  ).characters
  expect(
    beforeCharacters.filter((character) => character.access === 'active'),
  ).toHaveLength(2)

  await page.goto('/billing')
  await openBillingTask(page, 'Renewal')
  await page.getByRole('button', { name: 'Review cancelling renewal' }).click()
  await page.getByRole('button', { name: 'Cancel renewal' }).click()
  await expect(
    page.getByText('Renewal will stop at the end of your paid period.'),
  ).toBeVisible()
  const plan = z
    .object({
      future: z.object({
        renew: z.literal(false),
        effective_at_ms: z.number(),
      }),
    })
    .parse(await (await page.request.get('/api/billing')).json())
  const boundary = Math.floor(plan.future.effective_at_ms / 1000)
  await writeFile(clockFile, String(boundary - 1))
  expect(
    (
      await request.post(stripeURL + '/_fake/clock', {
        data: { unix: boundary - 1 },
      })
    ).status(),
  ).toBe(200)
  await page.reload()
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('3 Characters')

  await writeFile(clockFile, String(boundary))
  expect(
    (
      await request.post(stripeURL + '/_fake/clock', {
        data: { unix: boundary },
      })
    ).status(),
  ).toBe(200)
  await page.reload()
  const ended = z
    .object({ plan: z.literal('free'), capacity: z.number().optional() })
    .parse(await (await page.request.get('/api/billing')).json())
  expect(ended.capacity ?? 0).toBe(0)
  const after = characterState.parse(
    await (await page.request.get('/api/characters')).json(),
  ).characters
  expect(after.find((character) => character.is_primary)?.slot_kind).toBe(
    'free',
  )
  expect(
    after.find((character) => character.display_label === 'Renewal Alt')
      ?.access,
  ).toBe('no_capacity')
})
