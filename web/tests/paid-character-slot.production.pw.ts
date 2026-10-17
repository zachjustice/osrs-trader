import { execFileSync } from 'node:child_process'
import { expect, test } from '@playwright/test'
import { z } from 'zod'
import { detectCharacter, pluginBearer, registerVerified } from './qa'

test('a purchased slot previews its first switch and shows the running cooldown', async ({
  page,
  request,
}) => {
  test.setTimeout(180_000)
  await registerVerified(
    page,
    'paid-slot@example.com',
    'paid slot browser journey password',
  )
  const me = z
    .object({ user: z.object({ user_id: z.string() }) })
    .parse(await (await page.request.get('/api/me')).json())
  const journal = process.env.FLIP_QA_JOURNAL
  const seed = process.env.FLIP_QA_SEED_SLOT
  if (!journal || !seed) throw new Error('QA slot seed helper is unavailable')
  execFileSync(seed, [journal, me.user.user_id, 'browser-paid-slot'])

  const bearer = await pluginBearer(page, request)
  await detectCharacter(request, bearer, {
    hash: '4401',
    name: 'Main',
    membership: 'member',
  })
  const alt = await detectCharacter(request, bearer, {
    hash: '4402',
    name: 'Alt',
    membership: 'member',
  })
  await page.goto(alt.website_path ?? '')
  await expect(
    page.getByRole('heading', { name: 'Confirm a Character' }),
  ).toBeVisible()
  await expect(page.getByRole('main')).toContainText(
    'takes an open Character slot',
  )
  await page.getByRole('button', { name: 'Confirm Character' }).click()
  await expect(
    page.getByRole('heading', { name: 'Character confirmed' }),
  ).toBeVisible()
  await page.goto('/account')
  const altRow = page
    .getByRole('list', { name: 'Characters' })
    .getByRole('listitem')
    .filter({ has: page.getByRole('heading', { name: 'Alt' }) })
  await expect(altRow).toContainText(
    'Active, using the purchased Character slot',
  )
  await expect(altRow).not.toContainText('Its slot can be reassigned after')

  const slots = z
    .object({
      slots: z.array(
        z.object({
          kind: z.enum(['free', 'purchased']),
          character_id: z.string().nullable(),
        }),
      ),
    })
    .parse(await (await page.request.get('/api/characters')).json()).slots
  const freeHolder = slots.find((slot) => slot.kind === 'free')?.character_id
  const paidHolder = slots.find(
    (slot) => slot.kind === 'purchased',
  )?.character_id
  expect(freeHolder).toBeTruthy()
  expect(paidHolder).toBeTruthy()
  expect(paidHolder).not.toBe(freeHolder)

  const third = await detectCharacter(request, bearer, {
    hash: '4403',
    name: 'Third',
    membership: 'member',
  })
  await page.goto(third.website_path ?? '')
  await page.getByRole('radio', { name: 'Reassign purchased slot 1' }).check()
  const preview = page.getByRole('main')
  await expect(preview).toContainText(
    'Alt becomes Inactive and keeps its link and trade history.',
  )
  await expect(preview).toContainText(
    'A 30-day cooldown starts when you confirm and ends about',
  )
  const sent = page.waitForRequest(
    (req) => req.url().includes('/confirm') && req.method() === 'POST',
  )
  await page
    .getByRole('button', { name: 'Confirm and reassign purchased slot 1' })
    .click()
  const requestBody = z
    .object({ choice: z.string(), slot_id: z.string(), replaces: z.string() })
    .parse((await sent).postDataJSON())
  expect(requestBody).toMatchObject({
    choice: 'reassign',
    slot_id: 'browser-paid-slot',
    replaces: paidHolder,
  })
  await expect(
    page.getByRole('heading', { name: 'Character confirmed' }),
  ).toBeVisible()

  const afterSwitch = await page.request.get('/api/characters')
  expect(afterSwitch.status()).toBe(200)
  const listed = z
    .object({
      characters: z.array(
        z.object({
          character_id: z.string(),
          display_label: z.string(),
          access: z.enum(['active', 'no_capacity', 'unassigned', 'cooldown']),
          slot_kind: z.enum(['free', 'purchased']).nullable(),
          reassignment_deadline_ms: z.number().nullable(),
        }),
      ),
    })
    .parse(await afterSwitch.json())
  const previousHolder = listed.characters.find(
    (character) => character.character_id === paidHolder,
  )
  const newHolder = listed.characters.find(
    (character) => character.display_label === 'Third',
  )
  expect(newHolder?.access).toBe('active')
  expect(newHolder?.slot_kind).toBe('purchased')
  expect(newHolder?.reassignment_deadline_ms).toBeGreaterThan(Date.now())
  expect(previousHolder?.display_label).toBe('Alt')
  expect(previousHolder?.access).toBe('no_capacity')
  expect(previousHolder?.slot_kind).toBeNull()
  expect(previousHolder?.reassignment_deadline_ms).toBe(
    newHolder?.reassignment_deadline_ms,
  )

  const detected = await request.post('/api/character-detections', {
    headers: { Authorization: `Bearer ${bearer}` },
    data: {
      account_hash: '4402',
      profile_type: 'standard',
      display_name: 'Alt',
      membership: 'member',
    },
  })
  expect(detected.status()).toBe(200)
  const plugin = z
    .object({
      outcome: z.literal('inactive'),
      character: z.object({
        character_id: z.string(),
        access: z.literal('no_capacity'),
        slot_kind: z.null(),
        reassignment_deadline_ms: z.number(),
      }),
    })
    .parse(await detected.json())
  expect(plugin.character.character_id).toBe(paidHolder)
  expect(plugin.character.reassignment_deadline_ms).toBe(
    previousHolder?.reassignment_deadline_ms,
  )

  await page.goto('/account')
  const thirdRow = page
    .getByRole('list', { name: 'Characters' })
    .getByRole('listitem')
    .filter({ has: page.getByRole('heading', { name: 'Third' }) })
  await expect(thirdRow).toContainText(
    'Active, using the purchased Character slot',
  )
  await expect(thirdRow).toContainText('Its slot can be reassigned after')
  await expect(altRow).toContainText('A purchased slot can be reassigned after')
})
