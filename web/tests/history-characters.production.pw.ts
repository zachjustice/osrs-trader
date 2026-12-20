import { expect, test } from '@playwright/test'
import { z } from 'zod'
import { completedOffer, pluginUploads, registerVerified } from './qa'

const password = 'history characters journey password'
const inactiveID = 'inactive-character'

test('History selects one Character per document through the compiled HTTPS deployment', async ({
  page,
  request,
}, testInfo) => {
  test.setTimeout(120_000)
  const email = `history-characters-${testInfo.project.name}@example.com`
  await registerVerified(page, email, password)
  const upload = await pluginUploads(page, request)
  const now = Date.now()
  await upload([
    completedOffer(
      'character-history-buy',
      { id: 554, name: 'Fire rune' },
      true,
      100,
      1,
      now - 86_400_000,
    ),
    completedOffer(
      'character-history-sell',
      { id: 554, name: 'Fire rune' },
      false,
      150,
      1,
      now - 3_600_000,
    ),
  ])
  const listed = await page.request.get('/api/characters')
  expect(listed.status()).toBe(200)
  const characters = z
    .object({
      characters: z.array(
        z
          .object({
            character_id: z.string(),
            display_label: z.string(),
            is_primary: z.boolean(),
            linked_at_ms: z.number(),
            membership: z.enum(['member', 'f2p', 'unknown']),
            membership_observed_at_ms: z.number().nullable(),
            access: z.enum(['active', 'no_capacity', 'unassigned']),
            slot_kind: z.enum(['free', 'purchased']).nullable(),
            reassignment_deadline_ms: z.number().nullable(),
          })
          .passthrough(),
      ),
      slot_capacity: z.number(),
      slots_assigned: z.number(),
    })
    .passthrough()
    .parse(await listed.json())
  const primary = characters.characters.find(
    (character) => character.is_primary,
  )
  expect(primary).toBeDefined()
  if (!primary) throw new Error('Primary Character missing')
  const history = await page.request.get(
    `/api/characters/${encodeURIComponent(primary.character_id)}/history?range=7d&sort=completed_at&direction=desc`,
  )
  expect(history.status()).toBe(200)
  const inactiveHistory = z
    .record(z.string(), z.unknown())
    .parse(await history.json())
  inactiveHistory.character_id = inactiveID
  const inactive = {
    ...primary,
    character_id: inactiveID,
    display_label: 'Inactive alt',
    is_primary: false,
    access: 'no_capacity' as const,
    access_decision: {
      state: 'inactive' as const,
      reason: 'no_capacity' as const,
      reassignment_deadline_ms: null,
    },
    slot_kind: null,
    allowance: null,
  }
  await page.context().route('**/api/characters', async (route) => {
    await route.fulfill({
      contentType: 'application/json',
      body: JSON.stringify({
        ...characters,
        characters: [...characters.characters, inactive],
      }),
    })
  })
  await page
    .context()
    .route(`**/api/characters/${inactiveID}/history?**`, async (route) => {
      await route.fulfill({
        contentType: 'application/json',
        body: JSON.stringify(inactiveHistory),
      })
    })

  await page.reload()
  const selector = page.getByRole('combobox', { name: 'Character' })
  await expect(selector).toHaveValue(primary.character_id)
  await expect(
    selector.locator('option', { hasText: /Inactive alt.*Inactive/ }),
  ).toHaveCount(1)
  await selector.selectOption(inactiveID)
  await expect(selector).toHaveValue(inactiveID)
  await expect(page.getByText(/completed Flip/)).toBeVisible()
  expect(new URL(page.url()).search).toBe('')
  expect(
    await page.evaluate(
      () =>
        JSON.stringify(window.history.state).includes('inactive-character') ||
        localStorage.length > 0 ||
        sessionStorage.length > 0,
    ),
  ).toBe(false)

  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true)

  // Navigation and Back within the document keep the selection.
  const nav = page.getByRole('navigation', { name: 'Main navigation' })
  await nav.getByRole('link', { name: 'Account' }).click()
  await expect(
    page.getByRole('heading', { level: 1, name: 'Account' }),
  ).toBeVisible()
  await page.goBack()
  await expect(page).toHaveURL(/\/history$/)
  await expect(
    page.getByRole('region', { name: 'Analytics', exact: true }),
  ).toBeVisible()
  await expect(
    page.getByRole('tablist', { name: 'Analytics view' }),
  ).toBeVisible()
  await expect(
    page.getByRole('heading', { level: 1, name: 'Analytics' }),
  ).toBeVisible()
  await expect(page.getByRole('combobox', { name: 'Character' })).toHaveValue(
    inactiveID,
  )

  await nav.getByRole('link', { name: 'Account' }).click()
  await nav.getByRole('link', { name: 'Analytics', exact: true }).click()
  await expect(page).toHaveURL(/\/history$/)
  await expect(selector).toHaveValue(inactiveID)

  // A reload begins from the Account's Primary Character, while a second tab
  // makes its own selection.
  const other = await page.context().newPage()
  await other.goto('/history')
  await expect(other.getByRole('combobox', { name: 'Character' })).toHaveValue(
    primary.character_id,
  )
  await page.reload()
  await expect(selector).toHaveValue(primary.character_id)

  // Retirement discards this document's investigation before the next sign-in.
  await selector.selectOption(inactiveID)
  await nav.getByRole('button', { name: 'Sign out' }).click()
  await expect(page.getByRole('heading', { name: 'Sign in' })).toBeVisible()
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(page.getByRole('combobox', { name: 'Character' })).toHaveValue(
    primary.character_id,
  )
  await other.close()
})
