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
  await expect(
    page.getByRole('heading', { name: 'Character membership' }),
  ).toBeVisible()
  await page.getByLabel('3 Characters').check()
  await page.getByLabel('Annual · pay for 10 months').check()
  await expect(page.getByText('$20.00 each year')).toBeVisible()
  await expect(
    page.getByRole('region', { name: 'Character membership' }),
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
})
