import { execFileSync } from 'node:child_process'
import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'
import { z } from 'zod'
import {
  detectCharacter,
  pluginBearer,
  primaryCharacterPath,
  registerVerified,
} from './qa'

const billingSchema = z.object({
  plan: z.enum(['free', 'paid']),
  allowance: z.object({
    uses: z.number(),
    limit: z.number(),
    window_end_ms: z.number().nullable(),
  }),
})

async function billing(page: Page) {
  const read = await page.request.get('/api/billing')
  expect(read.status()).toBe(200)
  return billingSchema.parse(await read.json())
}

function buyingNatureRunes(state: 'BUYING' | 'BOUGHT', filled: number) {
  return {
    uuid: 'free-allowance-buy',
    origin: 'posted',
    item_id: 561,
    item_name: 'Nature rune',
    is_buy: true,
    price: 145,
    qty_filled: filled,
    qty_total: 100,
    slot: 0,
    state,
    completed_at_ms: null,
    posted_at_ms: null,
  }
}

test('the billing destination and Characters show acted-on ideas and the reset', async ({
  page,
  request,
}) => {
  test.setTimeout(180_000)
  await registerVerified(
    page,
    'free-allowance@example.com',
    'free allowance browser journey password',
  )
  const bearer = await pluginBearer(page, request)
  await detectCharacter(request, bearer, {
    hash: '5501',
    name: 'Main',
    membership: 'member',
  })

  await page.goto('/account')
  const plan = page.getByRole('region', { name: 'Plan and billing' })
  await expect(plan).toContainText(
    'Free tier: 100 recommendations per week. The week starts when you first ask for advice on your free character. Only buy offers based on a recommendation count.',
  )
  await expect(plan.locator('time')).toHaveCount(0)
  expect(await billing(page)).toEqual({
    plan: 'free',
    allowance: { uses: 0, limit: 100, window_end_ms: null },
  })

  const journal = process.env.FLIP_QA_JOURNAL
  const slotSeed = process.env.FLIP_QA_SEED_SLOT
  const ideaSeed = process.env.FLIP_QA_SEED_IDEA
  if (!journal || !slotSeed || !ideaSeed)
    throw new Error('QA seed helpers are unavailable')
  const me = z
    .object({ user: z.object({ user_id: z.string() }) })
    .parse(await (await page.request.get('/api/me')).json())
  execFileSync(slotSeed, [journal, me.user.user_id, 'allowance-paid-slot'])
  const alt = await detectCharacter(request, bearer, {
    hash: '5502',
    name: 'Alt',
    membership: 'member',
  })
  await page.goto(alt.website_path ?? '')
  await page.getByRole('button', { name: 'Confirm Character' }).click()
  await expect(
    page.getByRole('heading', { name: 'Character confirmed' }),
  ).toBeVisible()
  await page.goto('/account')
  await expect(plan).toContainText(
    'Paid plan. Free slot: 100 recommendations per week.',
  )
  expect(await billing(page)).toEqual({
    plan: 'paid',
    allowance: { uses: 0, limit: 100, window_end_ms: null },
  })

  // The QA deployment has no market to advise from, so the idea a
  // Recommendation would record is seeded; the buy acting on it goes through
  // the compiled upload, which attributes it.
  const character = await primaryCharacterPath(page, '')
  execFileSync(ideaSeed, [
    journal,
    me.user.user_id,
    decodeURIComponent(character.split('/')[3] ?? ''),
    '561',
  ])
  const opened = await billing(page)
  expect(opened.plan).toBe('paid')
  expect(opened.allowance.uses).toBe(0)
  expect(opened.allowance.window_end_ms).toBeGreaterThan(Date.now())

  for (const offer of [
    buyingNatureRunes('BUYING', 0),
    buyingNatureRunes('BUYING', 0),
    buyingNatureRunes('BOUGHT', 100),
  ]) {
    const upload = await request.post(character + '/offers', {
      headers: { Authorization: `Bearer ${bearer}` },
      data: { offers: [offer] },
    })
    expect(upload.status(), await upload.text()).toBe(200)
  }
  expect(await billing(page)).toEqual({
    plan: 'paid',
    allowance: {
      uses: 1,
      limit: 100,
      window_end_ms: opened.allowance.window_end_ms,
    },
  })
  const resetsAt = new Date(opened.allowance.window_end_ms ?? 0).toISOString()

  await page.goto('/account')
  for (const section of [
    plan,
    page.getByRole('region', { name: 'Characters' }),
  ]) {
    const allowance = section.getByText(
      /Paid plan\. Free slot: 1 of 100 recommendations used this week\. Resets/,
    )
    await expect(allowance).toBeVisible()
    await expect(allowance.locator('time')).toHaveAttribute(
      'datetime',
      resetsAt,
    )
  }
})
