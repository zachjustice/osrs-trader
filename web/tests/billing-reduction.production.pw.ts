import { inspectBilling, openBillingTask } from './billing-helpers'
import { writeFile } from 'node:fs/promises'
import { expect, test } from '@playwright/test'
import { z } from 'zod'
import { detectCharacter, pluginBearer, registerVerified } from './qa'

const stripeURL = process.env.FLIP_QA_STRIPE_URL
const clockFile = process.env.FLIP_QA_CLOCK_FILE
if (!stripeURL || !clockFile)
  throw new Error('Reduction journey needs fake Stripe and the QA clock file')

const billingState = z.object({
  capacity: z.number(),
  future: z
    .object({
      capacity: z.number(),
      effective_at_ms: z.number(),
      kept_characters: z.array(z.object({ display_label: z.string() })),
    })
    .optional(),
})
const characterState = z.object({
  characters: z.array(
    z.object({
      display_label: z.string(),
      access: z.string(),
      slot_kind: z.string().nullable(),
    }),
  ),
})
const stripeState = z.object({
  subscriptions: z.array(z.object({ id: z.string() })),
})

test('named reduction can be revised and cleared, then takes effect when the next invoice opens', async ({
  page,
  request,
}) => {
  test.setTimeout(180_000)
  page.setDefaultTimeout(5000)
  await registerVerified(
    page,
    'reduction@example.com',
    'reduction browser journey password',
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
  const bearer = await pluginBearer(page, request)
  await detectCharacter(request, bearer, {
    hash: '34001',
    name: 'Reduction Main',
    membership: 'member',
  })
  const alt = await detectCharacter(request, bearer, {
    hash: '34002',
    name: 'Reduction Alt',
    membership: 'member',
  })
  await page.goto(alt.website_path ?? '')
  await page.getByRole('button', { name: 'Confirm Character' }).click()
  await expect(
    page.getByRole('heading', { name: 'Character confirmed' }),
  ).toBeVisible()
  await page.goto('/billing')
  await openBillingTask(page, 'Character capacity')
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('3 Characters')
  await openBillingTask(page, 'Character capacity')
  await page.getByText('Reduce at renewal', { exact: true }).click()
  const section = page.getByLabel('Schedule capacity reduction')
  await section.getByLabel('1 Character').check()
  await section.getByLabel('Reduction Main').check()
  await section.getByRole('button', { name: 'Review reduction' }).click()
  await expect(section).toContainText('Keeping: Reduction Main')
  await section.getByRole('button', { name: 'Schedule reduction' }).click()
  await expect(section).toContainText('Capacity reduction scheduled')
  await page.reload()
  await openBillingTask(page, 'Character capacity')
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('Keeping Reduction Main')
  await openBillingTask(page, 'Character capacity')
  await page.getByText('Reduce at renewal', { exact: true }).click()
  const revise = page.getByLabel('Schedule capacity reduction')
  await revise.getByLabel('Reduction Main').uncheck()
  await revise.getByLabel('Reduction Alt').check()
  await revise.getByRole('button', { name: 'Review reduction' }).click()
  await expect(revise).toContainText('Keeping: Reduction Alt')
  await revise.getByRole('button', { name: 'Schedule reduction' }).click()
  await expect(revise).toContainText('Capacity reduction scheduled')
  await page.reload()
  await openBillingTask(page, 'Character capacity')
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('Keeping Reduction Alt')
  await openBillingTask(page, 'Character capacity')
  await page.getByText('Reduce at renewal', { exact: true }).click()
  const clear = page.getByLabel('Schedule capacity reduction')
  await clear.getByRole('button', { name: 'Review removing reduction' }).click()
  await expect(clear).toContainText('3 Character slots')
  await clear
    .getByRole('button', { name: 'Remove scheduled reduction' })
    .click()
  await expect(clear).toContainText('Scheduled reduction cleared')
  await page.reload()
  expect(
    billingState.parse(await (await page.request.get('/api/billing')).json())
      .future,
  ).toBeUndefined()
  await openBillingTask(page, 'Character capacity')
  await page.getByText('Reduce at renewal', { exact: true }).click()
  const choose = page.getByLabel('Schedule capacity reduction')
  await choose.getByLabel('1 Character').check()
  await choose.getByLabel('Reduction Alt').check()
  await choose.getByRole('button', { name: 'Review reduction' }).click()
  await choose.getByRole('button', { name: 'Schedule reduction' }).click()
  await expect(choose).toContainText('Capacity reduction scheduled')
  await inspectBilling(page, 'scheduled-reduction')
  const plan = billingState.parse(
    await (await page.request.get('/api/billing')).json(),
  )
  expect(plan.capacity).toBe(3)
  expect(plan.future?.capacity).toBe(1)
  expect(
    plan.future?.kept_characters.map((character) => character.display_label),
  ).toEqual(['Reduction Alt'])
  const sub = stripeState.parse(
    await (await request.get(stripeURL + '/_fake/state')).json(),
  ).subscriptions[0]?.id
  expect(sub).toBeTruthy()
  await openBillingTask(page, 'Character capacity')
  const increase = page.getByRole('form', { name: 'Add Character packs' })
  await expect(increase).toContainText('Scheduled future: 1 Character slots')
  await openBillingTask(page, 'Character capacity')
  await increase.getByRole('button', { name: 'Review increase' }).click()
  await page.getByRole('button', { name: /Pay .*and enable/ }).click()
  await expect(
    page.getByText(/Payment pending. Your 3 current slots stay available/),
  ).toBeVisible()
  expect(
    (
      await request.post(
        stripeURL + '/_fake/subscriptions/' + sub + '/settle-upgrade',
        { data: { paid: true } },
      )
    ).status(),
  ).toBe(200)
  await page.reload()
  const grown = billingState.parse(
    await (await page.request.get('/api/billing')).json(),
  )
  expect(grown.capacity).toBe(5)
  expect(grown.future?.capacity).toBe(1)
  expect(
    grown.future?.kept_characters.map((character) => character.display_label),
  ).toEqual(['Reduction Alt'])
  const boundary = Math.floor((plan.future?.effective_at_ms ?? 0) / 1000)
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
        stripeURL + '/_fake/subscriptions/' + sub + '/open-invoice',
      )
    ).status(),
  ).toBe(200)
  z.object({
    plan: z.literal('paid'),
    capacity: z.literal(1),
    future: z.undefined().optional(),
  }).parse(await (await page.request.get('/api/billing')).json())
  expect(
    (
      await request.post(
        stripeURL + '/_fake/subscriptions/' + sub + '/pay-invoice',
      )
    ).status(),
  ).toBe(200)
  await page.reload()
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('1 Character')
  const chars = characterState.parse(
    await (await page.request.get('/api/characters')).json(),
  ).characters
  expect(chars.find((ch) => ch.display_label === 'Reduction Alt')?.access).toBe(
    'active',
  )
  expect(
    chars.find((ch) => ch.display_label === 'Reduction Main')?.access,
  ).toBe('no_capacity')
})
