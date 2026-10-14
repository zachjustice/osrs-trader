import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'
import { z } from 'zod'
import { completedOffer, pluginUploads, registerVerified } from './qa'

// Two Accounts on one deployment. Registration budgets are per address, so
// the Account change runs once rather than at every viewport.
const password = 'history isolation journey password'
const nav = (page: Page) =>
  page.getByRole('navigation', { name: 'Main navigation' })
const activeFilters = (page: Page) =>
  page.getByRole('list', { name: 'Active filters' })

test('History selections and items never cross an Account change', async ({
  page,
  request,
}, testInfo) => {
  test.skip(
    testInfo.project.name !== 'desktop-1440',
    'One Account change covers the isolation contract.',
  )
  test.setTimeout(120_000)
  const owner = 'history-isolation-owner@example.com'
  await registerVerified(page, owner, password)
  const now = Date.now()
  const fire = { id: 554, name: 'Fire rune' }
  const upload = await pluginUploads(page, request)
  await upload([
    completedOffer('iso-buy', fire, true, 100, 1, now - 2 * 86_400_000),
    completedOffer('iso-sell', fire, false, 150, 1, now - 3_600_000),
  ])
  await page.reload()
  const search = page.getByRole('searchbox', { name: 'Search your items' })
  await search.fill('fire')
  await page
    .getByRole('list', { name: 'Matching items' })
    .getByRole('button', { name: 'Fire rune' })
    .click()
  await page
    .getByRole('group', { name: 'Date range' })
    .getByRole('button', { name: '30 days' })
    .click()
  await expect(activeFilters(page)).toContainText('Item: Fire rune')
  await search.fill('fi')

  await nav(page).getByRole('button', { name: 'Sign out' }).click()
  await expect(page.getByRole('heading', { name: 'Sign in' })).toBeVisible()
  await registerVerified(page, 'history-isolation-other@example.com', password)
  await expect(
    page
      .getByRole('group', { name: 'Date range' })
      .getByRole('button', { name: '7 days' }),
  ).toHaveAttribute('aria-pressed', 'true')
  await expect(activeFilters(page)).toHaveCount(0)
  await expect(search).toHaveValue('')
  await expect(page.getByText('Your first Flip starts here')).toBeVisible()
  await search.fill('fire')
  await expect(
    page.getByText('None of your Flip items contain “fire”.'),
  ).toBeVisible()
  const other = z
    .object({
      items: z.array(z.unknown()),
      summary: z.object({ flip_count: z.number() }),
    })
    .parse(
      await (
        await page.request.get('/api/history?range=all&item_id=554')
      ).json(),
    )
  expect(other).toEqual({ items: [], summary: other.summary })
  expect(other.summary.flip_count).toBe(0)
})
