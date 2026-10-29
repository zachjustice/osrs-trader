import AxeBuilder from '@axe-core/playwright'
import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'

export async function openBillingTask(page: Page, title: string) {
  const summary = page
    .locator('summary')
    .filter({ has: page.getByText(title, { exact: true }) })
  if (
    !(await summary.evaluate((node) =>
      node.parentElement?.hasAttribute('open'),
    ))
  )
    await summary.click()
}

export async function inspectBilling(page: Page, state: string) {
  await page.screenshot({
    path: test.info().outputPath(state + '.png'),
    fullPage: true,
  })
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true)
  const results = await new AxeBuilder({ page }).analyze()
  expect(results.violations).toEqual([])
  await page.evaluate(() => {
    document.documentElement.style.fontSize = '200%'
  })
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true)
  await page.screenshot({
    path: test.info().outputPath(state + '-200-percent.png'),
    fullPage: true,
  })
  await page.evaluate(() => {
    document.documentElement.style.fontSize = ''
  })
}
