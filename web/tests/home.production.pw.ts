import { expect, test } from '@playwright/test'
import type { Locator, Page } from '@playwright/test'
import { z } from 'zod'
import { plottedPoint } from './chart-point'
import { clockState, clockTiming, finishClock } from './slide-clock'

const card = (page: Page) =>
  page.getByRole('article', { name: 'Example flip opportunities' })
const slider = (page: Page) =>
  page.getByRole('slider', { name: 'Hour in price history' })
async function figure(spotlight: Locator, label: string) {
  return (
    await spotlight
      .locator('dt', { hasText: label })
      .locator('xpath=..')
      .locator('dd')
      .innerText()
  )
    .replace(/\s*gp$/, '')
    .trim()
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
  for (const scale of ['100%', '200%']) {
    await page.addStyleTag({ content: `html { font-size: ${scale} }` })
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true)
  }
  await page.addStyleTag({ content: 'html { font-size: 100% }' })
  const nav = page.getByRole('navigation', { name: 'Main navigation' })
  await expect(nav.getByRole('link', { name: 'Sign in' })).toBeVisible()
  await nav.getByRole('link', { name: 'Sign in' }).click()
  await expect(page.getByRole('heading', { name: 'Sign in' })).toBeVisible()
  await page.getByRole('link', { name: 'flip Home' }).click()
  await expect(page.getByRole('heading', { level: 1 })).toContainText(
    'good flip',
  )

  const spotlight = card(page)
  await spotlight.getByRole('button', { name: "Zulrah's scales" }).click()
  await expect(spotlight.getByRole('heading', { level: 2 })).toHaveText(
    "Zulrah's scales",
  )
  await expect(slider(page)).toHaveAttribute(
    'aria-valuetext',
    `Now: buy ${await figure(spotlight, 'Buy at')} gp, sell ${await figure(spotlight, 'Sell at')} gp`,
  )
  await expect(
    spotlight.getByText(/Hardcoded example, not a live quote/),
  ).toBeVisible()
  const pause = spotlight.getByRole('button', {
    name: 'Pause automatic slides',
  })
  await pause.click()
  expect(await clockState(page)).toEqual(['paused'])
  await expect(
    spotlight.getByRole('button', { name: 'Resume automatic slides' }),
  ).toBeVisible()
  await spotlight
    .getByRole('button', { name: 'Resume automatic slides' })
    .click()
  await page.mouse.move(0, 0)
  await page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement)
      document.activeElement.blur()
  })
  expect(await clockState(page)).toEqual(['running'])
  await spotlight.hover()
  expect(await clockState(page)).toEqual(['paused'])
  await page.mouse.move(0, 0)
  expect(await clockState(page)).toEqual(['running'])

  const range = slider(page)
  await range.scrollIntoViewIfNeeded()
  await range.focus()
  await expect(range).toBeFocused()
  expect(await clockState(page)).toEqual(['paused'])
  await page.keyboard.press('Home')
  await expect(range).toHaveValue('0')
  await page.keyboard.press('ArrowRight')
  await expect(range).toHaveValue('1')
  await page.keyboard.press('End')
  await expect(range).toHaveValue('12')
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

  if (testInfo.project.name === 'phone-390') {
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
  const pricing = page.locator('#pricing')
  await expect(pricing).toBeInViewport()
  await expect(
    pricing.getByText(
      'Unlimited recommendations for one character cost $1 a month or $10 a year.',
    ),
  ).toBeVisible()
  await expect(
    pricing.getByRole('link', { name: 'Choose membership' }),
  ).toHaveAttribute('href', '/billing')
  const install = page.locator('#install')
  await expect(install).toContainText('not listed on the RuneLite Plugin Hub')
  await expect(install.getByRole('link')).toHaveCount(0)
  await expect(page.locator('#help')).toBeVisible()
  const text = await page.locator('main').innerText()
  expect(text).not.toMatch(/guarantee(?!d returns)|realized|testimonial/i)
  expect(errors).toEqual([])
})

test('compiled Home rotates after seven seconds and respects reduced motion', async ({
  page,
}, testInfo) => {
  test.skip(
    testInfo.project.name !== 'desktop-1440',
    'one viewport covers the clock',
  )
  await page.clock.install()
  await page.goto('/')
  await page.mouse.move(0, 0)
  const name = card(page).getByRole('heading', { level: 2 })
  const first = await name.innerText()
  expect(await clockTiming(page)).toEqual([
    { duration: 7000, playState: 'running' },
  ])
  await finishClock(page)
  await expect(name).not.toHaveText(first)
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await expect(page.getByTestId('slide-clock')).toHaveCount(0)
  await expect(page.getByText('Automatic rotation is off')).toBeVisible()
  const still = await name.innerText()
  await page.clock.runFor(8_000)
  await expect(name).toHaveText(still)
  await card(page).getByRole('button', { name: "Zulrah's scales" }).click()
  await expect(name).toHaveText("Zulrah's scales")
})

test('signed-in navigation returns to compiled Home', async ({
  page,
}, testInfo) => {
  test.skip(
    testInfo.project.name !== 'desktop-1440',
    'one viewport covers sign-in',
  )
  const email = 'home-production@example.com'
  const password = 'production home browser journey password'
  await page.goto('/')
  const csrf = await page.context().request.get('/api/auth/csrf')
  expect(csrf.ok()).toBe(true)
  const token = z.object({ csrf_token: z.string() }).parse(await csrf.json())
  const registered = await page.context().request.post('/api/auth/register', {
    data: { email, password, display_name: 'Home Browser' },
    headers: { 'X-CSRF-Token': token.csrf_token, Referer: page.url() },
  })
  expect(registered.status()).toBe(202)
  await page
    .getByRole('navigation', { name: 'Main navigation' })
    .getByRole('link', { name: 'Sign in' })
    .click()
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  const nav = page.getByRole('navigation', { name: 'Main navigation' })
  await expect(nav.getByRole('link', { name: 'Account' })).toBeVisible()
  await nav.getByRole('link', { name: 'Account' }).click()
  await expect(
    page.getByRole('heading', { name: 'Account', exact: true }),
  ).toBeVisible()
  await page.getByRole('link', { name: 'flip Home' }).click()
  await expect(page.getByRole('heading', { level: 1 })).toContainText(
    'good flip',
  )
  await expect(nav.getByRole('link', { name: 'Analytics' })).toBeVisible()
})
