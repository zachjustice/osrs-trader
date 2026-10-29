import { z } from 'zod'
import { expect, test, fulfill, mockAccount } from './browser'
import {
  billingFixtures,
  billingIncreaseFixtures,
  charactersFixtures,
  getFixture,
} from './fixtures'
import { openBillingTask } from './billing-helpers'

test('confirmed increase survives the summary replacement and Escape restores focus after its form is removed', async ({
  page,
  isMobile,
}) => {
  await page.setViewportSize({ width: isMobile ? 390 : 1440, height: 900 })
  await mockAccount(page, 'verified')
  let completed = false
  const paid = getFixture(billingFixtures, 'paid_unopened')
  await page.route('**/api/billing', (route) =>
    fulfill(route, {
      ...paid,
      body: {
        ...z.record(z.string(), z.unknown()).parse(paid.body),
        capacity: completed ? 5 : 1,
        interval: 'monthly',
        amount_cents: completed ? 300 : 100,
      },
    }),
  )
  await page.route('**/api/characters', (route) =>
    fulfill(route, getFixture(charactersFixtures, 'empty')),
  )
  await page.route('**/api/billing/preview', (route) =>
    fulfill(route, getFixture(billingIncreaseFixtures, 'recurring_preview')),
  )
  await page.route('**/api/billing/increases/preview', (route) =>
    fulfill(route, getFixture(billingIncreaseFixtures, 'increase_preview')),
  )
  await page.route('**/api/billing/increases', (route) => {
    completed = true
    return fulfill(
      route,
      getFixture(billingIncreaseFixtures, 'increase_completed'),
    )
  })
  await page.goto('/billing')
  await openBillingTask(page, 'Character capacity')
  await page.getByRole('button', { name: 'Review increase' }).click()
  await page.getByRole('button', { name: /Pay .*and enable/ }).click()
  const confirmation = page.getByRole('dialog', {
    name: 'You’ve enabled 5 Characters',
  })
  await expect(confirmation).toBeVisible()
  await expect(
    page.getByRole('region', { name: 'Current membership' }),
  ).toContainText('5 Characters')
  await expect(page.getByLabel('7 Characters', { exact: true })).toBeChecked()
  await expect(confirmation).toBeVisible()
  await expect(page.getByRole('button', { name: 'Done' })).toBeFocused()
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true)
  await page.screenshot({
    path: test.info().outputPath('upgrade-confirmation.png'),
    fullPage: true,
  })
  await page.keyboard.press('Escape')
  await expect(confirmation).toHaveCount(0)
  await expect(page.getByRole('main')).toBeFocused()
})
