import { inspectBilling, openBillingTask } from './billing-helpers'
import { expect, test } from '@playwright/test'
import { z } from 'zod'
import { mailedLink } from './qa'

const stripeURL = process.env.FLIP_QA_STRIPE_URL
if (!stripeURL)
  throw new Error('Billing journey needs fake Stripe from tools/qa')

const stateSchema = z.object({
  subscriptions: z.array(z.object({ id: z.string() })),
})

test('signup keeps a purchase choice; declined and pending payments grant no capacity until confirmation', async ({
  page,
  request,
}) => {
  test.setTimeout(180_000)
  const email = 'purchase@example.com'
  const password = 'purchase browser journey password'
  await page.goto('/billing')
  await expect(page.getByRole('heading', { name: 'Your plan' })).toBeVisible()
  await inspectBilling(page, 'free')
  for (const label of [
    '1 Character',
    '3 Characters',
    '5 Characters',
    '7 Characters',
  ]) {
    await page.getByLabel(label, { exact: true }).check()
    await expect(page.getByLabel(label, { exact: true })).toBeChecked()
  }
  await inspectBilling(page, 'seven-characters')
  await page.getByLabel('3 Characters').check()
  await page.getByLabel('Annual · pay for 10 months').check()
  await expect(page.getByText('$20.00 each year')).toBeVisible()
  await expect(
    page.getByRole('region', { name: 'Your plan' }),
  ).not.toContainText('quantity')
  await page.getByRole('button', { name: 'Continue to signup' }).click()
  await expect(
    page.getByRole('heading', { name: 'Create your Account' }),
  ).toBeVisible()
  await page.getByLabel('Display name').fill('Buyer')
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
    page.getByText('Verify your email to complete your purchase.'),
  ).toBeVisible()
  await expect(page.getByText('$1.00 each month')).toHaveCount(0)
  await expect(
    page.getByRole('form', { name: 'Choose Character capacity' }),
  ).toHaveCount(0)
  await page.goto(await mailedLink(email, 'Verify your email address'))
  await page.getByRole('button', { name: 'Verify email' }).click()
  await page.getByRole('link', { name: 'Continue to purchase' }).click()
  await expect(page.getByText('$20.00 each year')).toBeVisible()
  await expect(page.getByLabel('3 Characters')).toBeChecked()
  await expect(page.getByLabel('Annual · pay for 10 months')).toBeChecked()
  await expect(
    page.getByText(/open RuneLite on your desktop, log in to a Character/),
  ).toBeVisible()
  await page
    .getByRole('button', { name: 'Review purchase', exact: true })
    .click()
  await page
    .getByRole('button', { name: 'Continue to Stripe Checkout' })
    .click()
  await expect(
    page.getByRole('heading', { name: 'Fake Stripe Checkout' }),
  ).toBeVisible()
  await page.getByRole('button', { name: 'Pay with a declined card' }).click()
  await expect(page.getByRole('alert')).toContainText('declined')
  const before = await page.request.get('/api/billing')
  expect(before.status()).toBe(200)
  expect(z.object({ plan: z.string() }).parse(await before.json()).plan).toBe(
    'free',
  )
  await page
    .getByRole('button', { name: 'Pay with a delayed bank payment' })
    .click()
  await expect(page.getByText(/Payment pending/)).toBeVisible()
  const pending = await page.request.get('/api/billing')
  expect(z.object({ plan: z.string() }).parse(await pending.json()).plan).toBe(
    'free',
  )
  const state = stateSchema.parse(
    await (await request.get(stripeURL + '/_fake/state')).json(),
  )
  expect(state.subscriptions).toHaveLength(1)
  const settled = await request.post(
    stripeURL +
      '/_fake/subscriptions/' +
      state.subscriptions[0]?.id +
      '/settle',
    { data: { paid: true } },
  )
  expect(settled.status()).toBe(200)
  await expect(page.getByText(/Your payment is confirmed/)).toBeVisible()
  const paid = await page.request.get('/api/billing')
  expect(
    z.object({ capacity: z.number() }).parse(await paid.json()).capacity,
  ).toBe(3)
  await page.getByRole('link', { name: 'View plan and billing' }).click()
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('3 Characters')
  await inspectBilling(page, 'paid')
  await openBillingTask(page, 'Character capacity')
  await expect(
    page.getByRole('form', { name: 'Add Character packs' }),
  ).toContainText('Scheduled future: no change scheduled')
  await expect(
    page.getByText(
      /Prorated increase after credits: .* for the rest of this annual period/,
    ),
  ).toBeVisible()
  await openBillingTask(page, 'Character capacity')
  await page.getByRole('button', { name: 'Review increase' }).click()
  await expect(
    page.getByRole('dialog', { name: 'Review increase' }),
  ).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await expect(
    page.getByRole('button', { name: 'Review increase' }),
  ).toBeFocused()
  await page.getByRole('button', { name: 'Review increase' }).click()
  await page.getByRole('button', { name: /Pay .*and enable/ }).click()
  await expect(
    page.getByText(/Payment pending. Your 3 current slots stay available/),
  ).toBeVisible()
  await inspectBilling(page, 'pending-payment')
  const whilePending = await page.request.get('/api/billing')
  expect(
    z.object({ capacity: z.number() }).parse(await whilePending.json())
      .capacity,
  ).toBe(3)
  await page.reload()
  await expect(
    page.getByText(/Payment pending. Your 3 current slots stay available/),
  ).toBeVisible()
  const upgradeState = stateSchema.parse(
    await (await request.get(stripeURL + '/_fake/state')).json(),
  )
  const upgradeSettled = await request.post(
    stripeURL +
      '/_fake/subscriptions/' +
      upgradeState.subscriptions[0]?.id +
      '/settle-upgrade',
    { data: { paid: true } },
  )
  expect(upgradeSettled.status()).toBe(200)
  await page.reload()
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('5 Characters')
  const afterUpgrade = await page.request.get('/api/billing')
  expect(
    z.object({ capacity: z.number() }).parse(await afterUpgrade.json())
      .capacity,
  ).toBe(5)
  await openBillingTask(page, 'Renewal')
  await page.getByRole('button', { name: 'Review cancelling renewal' }).click()
  await expect(
    page.getByText(
      /paid access ends and the Primary Character moves to the free slot/,
    ),
  ).toBeVisible()
  await page.getByRole('button', { name: 'Cancel renewal' }).click()
  await expect(
    page.getByText(/Renewal will stop at the end of your paid period/),
  ).toBeVisible()
  await inspectBilling(page, 'cancelled-renewal')
  const canceled = await page.request.get('/api/billing')
  expect(
    z
      .object({
        plan: z.literal('paid'),
        future: z.object({ renew: z.literal(false), capacity: z.literal(5) }),
      })
      .parse(await canceled.json()).future.renew,
  ).toBe(false)
  await page.reload()
  await openBillingTask(page, 'Renewal')
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('renewal stops; paid access ends')
  await openBillingTask(page, 'Renewal')
  await page.getByRole('button', { name: 'Review resuming renewal' }).click()
  await page.getByRole('button', { name: 'Resume renewal' }).click()
  await expect(page.getByText('Renewal will continue.')).toBeVisible()
  const resumed = await page.request.get('/api/billing')
  expect(
    z
      .object({ plan: z.literal('paid'), future: z.unknown().optional() })
      .parse(await resumed.json()).future,
  ).toBeUndefined()
})

test('monthly pack preview and failed invoice leave the original slots usable', async ({
  page,
  request,
}) => {
  test.setTimeout(180_000)
  const email = 'monthly-pack@example.com'
  const password = 'monthly pack browser journey password'
  await page.goto('/billing')
  await page.getByRole('button', { name: 'Continue to signup' }).click()
  await page.getByLabel('Display name').fill('Monthly Buyer')
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Create Account' }).click()
  await page.getByRole('link', { name: 'Go to sign in' }).click()
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await page.goto(await mailedLink(email, 'Verify your email address'))
  await page.getByRole('button', { name: 'Verify email' }).click()
  await page.getByRole('link', { name: 'Continue to sign in' }).click()
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await page
    .getByRole('button', { name: 'Review purchase', exact: true })
    .click()
  await page
    .getByRole('button', { name: 'Continue to Stripe Checkout' })
    .click()
  await page.getByRole('button', { name: 'Pay', exact: true }).click()
  await expect(page.getByText(/Your payment is confirmed/)).toBeVisible()
  await page.getByRole('link', { name: 'View plan and billing' }).click()
  await openBillingTask(page, 'Character capacity')
  await expect(
    page.getByText(
      /Prorated increase after credits: .* for the rest of this monthly period/,
    ),
  ).toBeVisible()
  await openBillingTask(page, 'Character capacity')
  await expect(
    page.getByRole('form', { name: 'Add Character packs' }),
  ).toContainText('Resulting capacity: 3')
  await openBillingTask(page, 'Character capacity')
  await page.getByRole('button', { name: 'Review increase' }).click()
  await page.getByRole('button', { name: /Pay .*and enable/ }).click()
  await expect(
    page.getByText(/Payment pending. Your 1 current slots stay available/),
  ).toBeVisible()
  const state = stateSchema.parse(
    await (await request.get(stripeURL + '/_fake/state')).json(),
  )
  expect(state.subscriptions).toHaveLength(2)
  const failed = await request.post(
    stripeURL +
      '/_fake/subscriptions/' +
      state.subscriptions.at(-1)?.id +
      '/settle-upgrade',
    { data: { paid: false } },
  )
  expect(failed.status()).toBe(200)
  await page.reload()
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('1 Character')
  const billing = await page.request.get('/api/billing')
  expect(
    z.object({ capacity: z.literal(1) }).parse(await billing.json()).capacity,
  ).toBe(1)
  await openBillingTask(page, 'Character capacity')
  await expect(page.getByText(/Payment failed/)).toBeVisible()
  await page.getByRole('button', { name: 'Review increase' }).click()
  await page.getByRole('button', { name: /Pay .*and enable/ }).click()
  await expect(
    page.getByText(/Payment pending. Your 1 current slots stay available/),
  ).toBeVisible()
  const recovered = await request.post(
    stripeURL +
      '/_fake/subscriptions/' +
      state.subscriptions.at(-1)?.id +
      '/settle-upgrade',
    { data: { paid: true } },
  )
  expect(recovered.status()).toBe(200)
  await page.reload()
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('3 Characters')
})
