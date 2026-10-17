import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'
import { detectCharacter, pluginBearer, registerVerified } from './qa'

const password = 'account characters journey password'
const widths = [390, 768, 1440]

async function fits(page: Page, width: number) {
  await page.setViewportSize({ width, height: 900 })
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true)
}

test('Account lists its Characters, and guides an Account with none, in the compiled HTTPS deployment', async ({
  page,
  request,
}, testInfo) => {
  test.setTimeout(120_000)
  await registerVerified(
    page,
    `characters-${testInfo.project.name}@example.com`,
    password,
  )
  await page.goto('/account')
  const characters = page.locator('#characters')
  await expect(
    characters.getByRole('heading', { name: 'Characters' }),
  ).toBeVisible()
  await expect(characters).toContainText('No Characters are linked yet.')
  await expect(characters).toContainText('In RuneLite, connect the flip Plugin')
  for (const width of widths) await fits(page, width)

  await detectCharacter(request, await pluginBearer(page, request), {
    hash: '7364519283746501928',
    name: 'Zezima',
    membership: 'member',
  })
  await page.reload()
  const list = characters.getByRole('list', { name: 'Characters' })
  await expect(list.getByRole('listitem')).toHaveCount(1)
  await expect(
    list.getByRole('heading', { name: 'Zezima (Primary)' }),
  ).toBeVisible()
  await expect(list).toContainText('Active, using the free Character slot')
  await expect(list).toContainText('Membership (last known): Member, observed')
  await expect(characters).toContainText('1 of 1 Character slot in use')
  await expect(characters).not.toContainText('7364519283746501928')
  for (const width of widths) {
    await fits(page, width)
    await expect(list).toBeVisible()
  }
})
