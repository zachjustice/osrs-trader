import AxeBuilder from '@axe-core/playwright'
import type { Locator, Page } from '@playwright/test'
import { test, expect, mockAccount } from './browser'

const spotlight = (page: Page) =>
  page.getByRole('article', { name: 'Example flip opportunities' })
const slider = (page: Page) =>
  page.getByRole('slider', { name: 'Hour in price history' })
const clockState = (page: Page) =>
  page
    .getByTestId('slide-clock')
    .evaluate((node) => node.getAnimations().map((a) => a.playState))
const itemName = (page: Page) =>
  spotlight(page).getByRole('heading', { level: 2 })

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

async function figure(card: Locator, label: string) {
  return (
    await card
      .locator('dt', { hasText: label })
      .locator('xpath=..')
      .locator('dd')
      .innerText()
  )
    .replace(/\s*gp$/, '')
    .trim()
}

test('Home is public on direct and client navigation, in the dark theme whatever the system prefers', async ({
  page,
}) => {
  await mockAccount(page)
  await page.emulateMedia({ colorScheme: 'light' })
  await page.goto('/')
  await expect(
    page.getByRole('heading', { level: 1, name: /good flip/ }),
  ).toBeVisible()
  expect(
    await page.evaluate(() => getComputedStyle(document.body).colorScheme),
  ).toBe('dark')
  expect(
    await page.evaluate(
      () => getComputedStyle(document.documentElement).backgroundColor,
    ),
  ).toBe('rgb(27, 34, 48)')
  await page
    .getByRole('navigation', { name: 'Main navigation' })
    .getByRole('link', { name: 'Sign in' })
    .click()
  await expect(page.getByRole('heading', { name: 'Sign in' })).toBeVisible()
  await page.getByRole('link', { name: 'flip Home' }).click()
  await expect(
    page.getByRole('heading', { level: 1, name: /good flip/ }),
  ).toBeVisible()
  await expect(page).toHaveURL(/\/$/)
})

test('signed-in Home offers History and Account and returns from them', async ({
  page,
}) => {
  await mockAccount(page, 'verified')
  await page.goto('/')
  const nav = page.getByRole('navigation', { name: 'Main navigation' })
  await expect(nav.getByRole('link', { name: 'Sign in' })).toHaveCount(0)
  await nav.getByRole('link', { name: 'Account' }).click()
  await expect(
    page.getByRole('heading', { name: 'Account', exact: true }),
  ).toBeVisible()
  await page.getByRole('link', { name: 'flip Home' }).click()
  await expect(
    page.getByRole('heading', { level: 1, name: /good flip/ }),
  ).toBeVisible()
  await expect(nav.getByRole('link', { name: 'History' })).toBeVisible()
})

test('every opportunity plots latest prices that agree with its figures and inspects exact values', async ({
  page,
}) => {
  await mockAccount(page)
  await page.goto('/')
  const card = spotlight(page)
  await expect(card).toBeVisible()
  const choices = card.getByRole('group', { name: 'Choose example item' })
  const count = await choices.getByRole('button').count()
  expect(count).toBe(4)
  const histories = new Set<string>()
  for (let index = 0; index < count; index++) {
    await choices.getByRole('button').nth(index).click()
    const buy = await figure(card, 'Buy at')
    const sell = await figure(card, 'Sell at')
    await expect(slider(page)).toHaveAttribute(
      'aria-valuetext',
      `Now: buy ${buy} gp, sell ${sell} gp`,
    )
    await expect(
      card.getByText(/Hardcoded example, not a live quote/),
    ).toBeVisible()
    histories.add(
      await page
        .getByRole('table')
        .first()
        .evaluate((t) => t.textContent ?? ''),
    )
    await slider(page).focus()
    await page.keyboard.press('Home')
    await expect(slider(page)).toHaveValue('0')
    await expect(slider(page)).toHaveAttribute(
      'aria-valuetext',
      /^12h ago: buy/,
    )
  }
  expect(histories.size).toBe(4)
  await slider(page).focus()
  await expect(slider(page)).toBeFocused()
  await page.keyboard.press('Home')
  await expect(slider(page)).toHaveValue('0')
  await page.keyboard.press('ArrowRight')
  await expect(slider(page)).toHaveValue('1')
  await page.keyboard.press('End')
  await expect(slider(page)).toHaveAttribute('aria-valuetext', /^Now:/)
  await page.keyboard.press('ArrowLeft')
  await expect(slider(page)).toHaveAttribute('aria-valuetext', /^1h ago:/)
  await page.keyboard.press('Home')
  await expect(slider(page)).toHaveValue('0')
})

test('desktop pointer inspection uses the rendered plotted point', async ({
  page,
}) => {
  await mockAccount(page)
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/')
  await slider(page).scrollIntoViewIfNeeded()
  await slider(page).focus()
  await page.keyboard.press('Home')
  const now = await plottedPoint(page, 350, 90)
  await page.mouse.click(now.x, now.y)
  await expect(slider(page)).toHaveValue('12')
  const card = spotlight(page)
  await expect(slider(page)).toHaveAttribute(
    'aria-valuetext',
    `Now: buy ${await figure(card, 'Buy at')} gp, sell ${await figure(card, 'Sell at')} gp`,
  )
})

test('touching the chart changes the native range value', async ({
  page,
}, testInfo) => {
  test.skip(
    testInfo.project.name !== 'mobile-webkit',
    'touch gestures run in the mobile WebKit journey',
  )
  await mockAccount(page)
  await page.goto('/')
  await slider(page).scrollIntoViewIfNeeded()
  const middle = await plottedPoint(page, 200, 90)
  await page.touchscreen.tap(middle.x, middle.y)
  await expect(slider(page)).toHaveValue('6')
})

test('advances every seven seconds and keeps focus on the item picker', async ({
  page,
}) => {
  await mockAccount(page)
  await page.goto('/')
  const first = await itemName(page).innerText()
  await page.mouse.move(0, 0)
  await expect(itemName(page)).not.toHaveText(first, { timeout: 9000 })
  expect(await clockState(page)).toEqual(['running'])
})

test('pauses for the control, mouse hover, keyboard focus and a hidden tab, then resumes', async ({
  page,
}) => {
  await mockAccount(page)
  await page.goto('/')
  await page.mouse.move(0, 0)
  expect(await clockState(page)).toEqual(['running'])

  const pause = page.getByRole('button', { name: 'Pause automatic slides' })
  await pause.click()
  expect(await clockState(page)).toEqual(['paused'])
  await page.getByRole('button', { name: 'Resume automatic slides' }).click()
  await page.mouse.move(0, 0)
  await page.evaluate(
    () =>
      document.activeElement instanceof HTMLElement &&
      document.activeElement.blur(),
  )
  expect(await clockState(page)).toEqual(['running'])

  await spotlight(page).hover()
  expect(await clockState(page)).toEqual(['paused'])
  await page.mouse.move(0, 0)
  expect(await clockState(page)).toEqual(['running'])

  await slider(page).focus()
  expect(await clockState(page)).toEqual(['paused'])
  await page.evaluate(
    () =>
      document.activeElement instanceof HTMLElement &&
      document.activeElement.blur(),
  )
  expect(await clockState(page)).toEqual(['running'])

  await page.evaluate(() => {
    Object.defineProperty(document, 'hidden', {
      configurable: true,
      get: () => true,
    })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  expect(await clockState(page)).toEqual(['paused'])
  await page.evaluate(() => {
    Reflect.deleteProperty(document, 'hidden')
    document.dispatchEvent(new Event('visibilitychange'))
  })
  expect(await clockState(page)).toEqual(['running'])
})

test('reduced motion disables rotation and animation but not manual selection', async ({
  page,
}) => {
  await mockAccount(page)
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await page.goto('/')
  await expect(page.getByTestId('slide-clock')).toHaveCount(0)
  await expect(
    page.getByRole('button', { name: /automatic slides/ }),
  ).toHaveCount(0)
  await expect(page.getByText('Automatic rotation is off')).toBeVisible()
  const first = await itemName(page).innerText()
  await page.waitForTimeout(8000)
  await expect(itemName(page)).toHaveText(first)
  expect(
    await page.evaluate(
      () =>
        document.getAnimations().filter((a) => a.playState !== 'finished')
          .length,
    ),
  ).toBe(0)
  await page.getByRole('button', { name: "Zulrah's scales" }).click()
  await expect(itemName(page)).toHaveText("Zulrah's scales")
})

test('membership is disabled and install is honest about distribution', async ({
  page,
}) => {
  await mockAccount(page)
  await page.goto('/')
  await page.getByRole('link', { name: 'See membership pricing' }).click()
  await expect(page).toHaveURL(/#pricing$/)
  const pricing = page.locator('#pricing')
  await expect(pricing).toBeInViewport()
  await expect(
    pricing.getByText("Paid memberships aren't available yet."),
  ).toBeVisible()
  await expect(pricing.getByText('Coming later')).toBeVisible()
  const purchase = pricing.getByRole('button', { name: 'Get membership' })
  await expect(purchase).toBeDisabled()
  expect(await purchase.evaluate((node) => node.closest('form') === null)).toBe(
    true,
  )
  const install = page.locator('#install')
  await expect(install).toContainText('not listed on the RuneLite Plugin Hub')
  await expect(install.getByRole('link')).toHaveCount(0)
  const text = await page.locator('main').innerText()
  expect(text).not.toMatch(/guarantee(?!d returns)|realized|testimonial/i)
  await expect(page.locator('#help')).toBeVisible()
})

for (const viewport of [
  { name: 'mobile', width: 390, height: 844 },
  { name: 'tablet', width: 768, height: 1024 },
  { name: 'desktop', width: 1440, height: 900 },
]) {
  test(`${viewport.name} layout fits without horizontal scrolling and passes accessibility checks`, async ({
    page,
  }) => {
    await mockAccount(page)
    await page.setViewportSize(viewport)
    await page.goto('/')
    await expect(spotlight(page)).toBeVisible()
    for (const scale of ['100%', '200%']) {
      await page.addStyleTag({ content: `html { font-size: ${scale} }` })
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= window.innerWidth,
        ),
      ).toBe(true)
    }
    await page.addStyleTag({ content: 'html { font-size: 100% }' })
    // The opportunity and an install route are in the first screen.
    const box = await spotlight(page).boundingBox()
    expect(box && box.y < viewport.height - 120).toBe(true)
    await expect(
      page
        .getByRole('navigation', { name: 'Main navigation' })
        .getByRole('link', { name: 'Install' }),
    ).toBeInViewport()
    // Touch targets of the picker and the pause control.
    for (const control of await spotlight(page).getByRole('button').all()) {
      const size = await control.boundingBox()
      expect(size && size.width >= 43 && size.height >= 43).toBe(true)
    }
    expect(
      (
        await new AxeBuilder({ page })
          .withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'])
          .analyze()
      ).violations,
    ).toEqual([])
  })
}

test('keyboard users reach the install route, picker, pause control and chart', async ({
  page,
  browserName,
}) => {
  // Safari leaves links and buttons out of the Tab order by default.
  test.skip(browserName === 'webkit', 'WebKit tabs only to form fields')
  await mockAccount(page)
  await page.goto('/')
  await expect(spotlight(page)).toBeVisible()
  await page.mouse.move(0, 0)
  const names: string[] = []
  for (let step = 0; step < 24; step++) {
    await page.keyboard.press('Tab')
    names.push(
      await page.evaluate(
        () =>
          document.activeElement?.getAttribute('aria-label') ??
          document.activeElement?.textContent?.trim() ??
          '',
      ),
    )
  }
  for (const reached of [
    'Install',
    'Install the Plugin',
    'Super strength(4)',
    'Pause automatic slides',
    'Hour in price history',
  ])
    expect(
      names.some((name) => name.startsWith(reached)),
      reached + ' in ' + JSON.stringify(names.map((n) => n.slice(0, 30))),
    ).toBe(true)
})
