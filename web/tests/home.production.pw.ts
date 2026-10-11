import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'

async function plottedPoint(page: Page, x: number, y: number) {
  return page.locator('.chart-slider svg').evaluate(
    (svg, point) => {
      if (!(svg instanceof SVGSVGElement))
        throw new Error('chart is not an SVG element')
      const transform = svg.getScreenCTM()
      if (!transform) throw new Error('chart has no screen transform')
      const at = new DOMPoint(point.x, point.y).matrixTransform(transform)
      return { x: at.x, y: at.y }
    },
    { x, y },
  )
}

test('Home works through the compiled HTTPS deployment', async ({
  page,
}, testInfo) => {
  const errors: string[] = []
  page.on('console', (message) => {
    if (
      message.type() === 'error' &&
      !message.location().url.endsWith('/api/me')
    )
      errors.push(message.text())
  })
  await page.goto('/')
  await expect(
    page.getByRole('heading', { level: 1, name: /good flip/ }),
  ).toBeVisible()
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true)

  const card = page.getByRole('article', { name: 'Example flip opportunities' })
  await card.getByRole('button', { name: "Zulrah's scales" }).click()
  await expect(card.getByRole('heading', { level: 2 })).toHaveText(
    "Zulrah's scales",
  )
  const pause = card.getByRole('button', { name: 'Pause automatic slides' })
  await pause.click()
  await expect(
    card.getByRole('button', { name: 'Resume automatic slides' }),
  ).toBeVisible()

  const range = page.getByRole('slider', { name: 'Hour in price history' })
  await range.scrollIntoViewIfNeeded()
  await range.focus()
  await expect(range).toBeFocused()
  await page.keyboard.press('Home')
  await expect(range).toHaveValue('0')
  await page.keyboard.press('ArrowRight')
  await expect(range).toHaveValue('1')
  await page.keyboard.press('End')
  await expect(range).toHaveValue('12')

  if (testInfo.project.name === 'home-390') {
    const middle = await plottedPoint(page, 200, 90)
    await page.touchscreen.tap(middle.x, middle.y)
    await expect(range).toHaveValue('6')
  } else {
    const now = await plottedPoint(page, 350, 90)
    await page.mouse.click(now.x, now.y)
    await expect(range).toHaveValue('12')
  }

  await page.getByRole('link', { name: 'See membership pricing' }).click()
  await expect(page).toHaveURL(/#pricing$/)
  await expect(page.locator('#pricing')).toBeInViewport()
  expect(errors).toEqual([])
})
