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
  plan: z.literal('free'),
  allowance: z.object({
    uses: z.number(),
    limit: z.number(),
    window_end_ms: z.number().nullable(),
  }),
})

async function billing(page: Page) {
  const read = await page.request.get('/api/billing')
  expect(read.status()).toBe(200)
  return billingSchema.parse(await read.json()).allowance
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

  await page.goto('/billing')
  const plan = page.getByRole('region', { name: 'Plan and billing' })
  await expect(plan).toContainText(
    'Free tier: 10 acted-on ideas per Usage window. Your next advice request starts a 24-hour window.',
  )
  await expect(plan.locator('time')).toHaveCount(0)
  expect(await billing(page)).toEqual({
    uses: 0,
    limit: 10,
    window_end_ms: null,
  })

  // The QA deployment has no market to advise from, so the idea a
  // Recommendation would record is seeded; the buy acting on it goes through
  // the compiled upload, which attributes it.
  const journal = process.env.FLIP_QA_JOURNAL
  const seed = process.env.FLIP_QA_SEED_IDEA
  if (!journal || !seed) throw new Error('QA idea seed helper is unavailable')
  const me = z
    .object({ user: z.object({ user_id: z.string() }) })
    .parse(await (await page.request.get('/api/me')).json())
  const character = await primaryCharacterPath(page, '')
  execFileSync(seed, [
    journal,
    me.user.user_id,
    decodeURIComponent(character.split('/')[3] ?? ''),
    '561',
  ])
  const opened = await billing(page)
  expect(opened.uses).toBe(0)
  expect(opened.window_end_ms).toBeGreaterThan(Date.now())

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
    uses: 1,
    limit: 10,
    window_end_ms: opened.window_end_ms,
  })
  const resetsAt = new Date(opened.window_end_ms ?? 0).toISOString()

  await page.goto('/billing')
  for (const section of [
    plan,
    page.getByRole('region', { name: 'Characters' }),
  ]) {
    const allowance = section.getByText(
      /Free tier: 1 of 10 acted-on ideas used\. Resets/,
    )
    await expect(allowance).toBeVisible()
    await expect(allowance.locator('time')).toHaveAttribute(
      'datetime',
      resetsAt,
    )
  }
})
