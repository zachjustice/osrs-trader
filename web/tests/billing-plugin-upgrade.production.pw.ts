import { randomUUID } from 'node:crypto'
import { expect, test } from '@playwright/test'
import type { APIRequestContext, Page } from '@playwright/test'
import { z } from 'zod'
import { detectCharacter, pluginBearer, registerVerified } from './qa'

const stripeURL = process.env.FLIP_QA_STRIPE_URL
if (!stripeURL)
  throw new Error('Plugin upgrade journey needs fake Stripe from tools/qa')

const email = 'plugin-upgrade@example.com'
const password = 'plugin upgrade browser journey password'
const advice =
  '{"active_offers":[],"gold":1000000,"slots":4,"membership":"member","f2p_world":false}'

const accessSchema = z.object({
  character_id: z.string(),
  slot_capacity: z.number().int(),
  access_decision: z.object({
    state: z.string(),
    reason: z.string().nullable(),
    reassignment_deadline_ms: z.number().nullable(),
  }),
  billing_notice: z
    .object({ kind: z.string(), deadline_ms: z.number().nullable() })
    .nullable(),
})
const refusalSchema = z.object({
  code: z.literal('character_inactive'),
  character: accessSchema,
})

// The Plugin's next advice request for the Character: a refusal names its
// current access, so a payment shows without reconnecting.
async function nextAdvice(
  request: APIRequestContext,
  bearer: string,
  character: string,
) {
  const answer = await request.post(
    '/api/characters/' + encodeURIComponent(character) + '/recommendations',
    {
      headers: {
        Authorization: `Bearer ${bearer}`,
        'Content-Type': 'application/json',
        'Idempotency-Key': randomUUID(),
      },
      data: advice,
    },
  )
  return { status: answer.status(), body: await answer.text() }
}

async function signIn(page: Page) {
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
}

test("the Plugin's upgrade action opens billing for its own Character through sign-in, and the payment shows on its next request", async ({
  page,
  request,
  browser,
}) => {
  test.setTimeout(180_000)
  await registerVerified(page, email, password)
  const bearer = await pluginBearer(page, request)
  await detectCharacter(request, bearer, {
    hash: '34401',
    name: 'Upgrade Main',
    membership: 'member',
  })
  const pending = await detectCharacter(request, bearer, {
    hash: '34402',
    name: 'Upgrade Alt',
    membership: 'member',
  })
  await page.goto(pending.website_path ?? '')
  await page.getByRole('button', { name: 'Confirm Character' }).click()
  await expect(
    page.getByRole('heading', { name: 'Character confirmed' }),
  ).toBeVisible()
  const linked = await request.post('/api/character-detections', {
    headers: { Authorization: `Bearer ${bearer}` },
    data: {
      account_hash: '34402',
      profile_type: 'standard',
      display_name: 'Upgrade Alt',
      membership: 'member',
    },
  })
  const alt = z
    .object({ outcome: z.literal('inactive'), character: accessSchema })
    .parse(await linked.json()).character

  await test.step('advice for the inactive Character names its capacity', async () => {
    const refused = await nextAdvice(request, bearer, alt.character_id)
    expect(refused.status).toBe(403)
    const { character } = refusalSchema.parse(JSON.parse(refused.body))
    expect(character.access_decision).toEqual({
      state: 'inactive',
      reason: 'no_capacity',
      reassignment_deadline_ms: null,
    })
    expect(character.slot_capacity).toBe(1)
    expect(character.billing_notice).toBeNull()
  })

  // The Plugin's Upgrade asks for a context with its bearer and hands the
  // Browser only the website path.
  const opened = await request.post(
    '/api/characters/' +
      encodeURIComponent(alt.character_id) +
      '/billing-contexts',
    { headers: { Authorization: `Bearer ${bearer}` } },
  )
  expect(opened.status()).toBe(200)
  const context = z
    .object({ character_id: z.string(), website_path: z.string() })
    .strict()
    .parse(await opened.json())
  expect(context.character_id).toBe(alt.character_id)
  expect(context.website_path).toMatch(
    /^\/billing\?purchase_context=[0-9a-f-]{36}$/,
  )
  expect(context.website_path).not.toContain(bearer)

  const browserContext = await browser.newContext({ ignoreHTTPSErrors: true })
  const visitor = await browserContext.newPage()
  await test.step('a signed-out Browser signs in and keeps the Character in context', async () => {
    await visitor.goto(context.website_path)
    await expect(
      visitor.getByRole('heading', { level: 1, name: 'Sign in' }),
    ).toBeVisible()
    await signIn(visitor)
    await expect(
      visitor.getByRole('heading', { name: 'Your plan' }),
    ).toBeVisible()
    expect(new URL(visitor.url()).pathname).toBe('/billing')
    // Paid capacity replaces the free slot, so it holds both Characters.
    await expect(visitor.getByLabel('3 Characters')).toBeChecked()
    await expect(visitor.getByText('$2.00 each month')).toBeVisible()
  })

  await test.step('a pending payment offers the Plugin no second upgrade', async () => {
    await visitor
      .getByRole('button', { name: 'Review purchase', exact: true })
      .click()
    await visitor
      .getByRole('button', { name: 'Continue to Stripe Checkout' })
      .click()
    await expect(
      visitor.getByRole('heading', { name: 'Fake Stripe Checkout' }),
    ).toBeVisible()
    await visitor
      .getByRole('button', { name: 'Pay with a delayed bank payment' })
      .click()
    await expect(visitor.getByText(/Payment pending/)).toBeVisible()
    const refused = await nextAdvice(request, bearer, alt.character_id)
    expect(refused.status).toBe(403)
    expect(
      refusalSchema.parse(JSON.parse(refused.body)).character.billing_notice,
    ).toEqual({ kind: 'payment_pending', deadline_ms: null })
  })

  await test.step('the confirmed payment assigns the Character on the next request', async () => {
    const state = z
      .object({ subscriptions: z.array(z.object({ id: z.string() })) })
      .parse(await (await request.get(stripeURL + '/_fake/state')).json())
    expect(state.subscriptions).toHaveLength(1)
    const settled = await request.post(
      stripeURL +
        '/_fake/subscriptions/' +
        state.subscriptions[0]?.id +
        '/settle',
      { data: { paid: true } },
    )
    expect(settled.status()).toBe(200)
    await expect(visitor.getByText(/Your payment is confirmed/)).toBeVisible()
    // The QA deployment has no market, so allowed advice is unavailable
    // rather than refused.
    await expect
      .poll(
        async () =>
          (await nextAdvice(request, bearer, alt.character_id)).status,
      )
      .not.toBe(403)
    const detected = await request.post('/api/character-detections', {
      headers: { Authorization: `Bearer ${bearer}` },
      data: {
        account_hash: '34402',
        profile_type: 'standard',
        display_name: 'Upgrade Alt',
        membership: 'member',
      },
    })
    const now = z
      .object({ outcome: z.literal('assigned'), character: accessSchema })
      .parse(await detected.json()).character
    expect(now.access_decision.state).toBe('paid')
    expect(now.slot_capacity).toBe(3)
    expect(now.billing_notice).toBeNull()
  })
  await browserContext.close()
})
