import { randomBytes } from 'node:crypto'
import { expect, test } from '@playwright/test'
import type { APIRequestContext, Browser, Page } from '@playwright/test'
import { z } from 'zod'
import { mailedLink, pluginRequest } from './qa'

const email = 'account-sessions-production@example.com'
const password = 'account sessions production password'
const firstDevice = 'Home RuneLite'
const secondDevice = 'Office RuneLite'

const heading = (page: Page, name: string) =>
  page.getByRole('heading', { level: 1, name, exact: true })

async function signIn(page: Page) {
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
}

async function connect(page: Page, request: APIRequestContext, name: string) {
  const plugin = await pluginRequest(name)
  await page.goto(plugin.entry)
  await expect(heading(page, 'Connect RuneLite')).toBeVisible()
  const callback = page.waitForURL(/^http:\/\/127\.0\.0\.1:\d+\/callback\?/)
  await page.getByRole('button', { name: 'Approve connection' }).click()
  await callback
  const code = plugin.callbacks[0]?.searchParams.get('code')
  expect(code).toBeTruthy()
  const exchanged = await request.post('/api/auth/token', {
    data: new URLSearchParams({
      grant_type: 'authorization_code',
      client_id: 'flip-runelite',
      code: code ?? '',
      redirect_uri: plugin.redirectURI,
      code_verifier: plugin.verifier,
    }).toString(),
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
  })
  expect(exchanged.status()).toBe(200)
  const token = z
    .object({
      access_token: z.string().min(1),
      refresh_token: z.string().min(1),
    })
    .parse(await exchanged.json())
  return { plugin, token }
}

async function refresh(
  request: APIRequestContext,
  refreshToken: string,
  requestID: string,
) {
  return request.post('/api/auth/token', {
    data: new URLSearchParams({
      grant_type: 'refresh_token',
      client_id: 'flip-runelite',
      refresh_token: refreshToken,
      refresh_request_id: requestID,
    }).toString(),
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
  })
}

async function fits(page: Page) {
  for (const width of [390, 768, 1440]) {
    await page.setViewportSize({ width, height: 900 })
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true)
  }
}

test('Account manages named Browser and RuneLite access in the compiled HTTPS deployment', async ({
  page,
  browser,
  request,
}, testInfo) => {
  test.skip(
    testInfo.project.name !== 'desktop-1440',
    'one Account lifecycle uses the deployment email budget',
  )
  test.setTimeout(120_000)
  const plugins: { close: () => Promise<void> }[] = []
  let otherContext: Awaited<ReturnType<Browser['newContext']>> | undefined
  try {
    await page.goto('/register')
    await page.getByLabel('Display name').fill('Session Operator')
    await page.getByLabel('Email address').fill(email)
    await page.getByLabel('Password', { exact: true }).fill(password)
    await page.getByRole('button', { name: 'Create Account' }).click()
    await page.getByRole('link', { name: 'Go to sign in' }).click()
    await signIn(page)
    await expect(heading(page, 'Verify your email')).toBeVisible()
    await page.goto(await mailedLink(email, 'Verify your email address'))
    await page.getByRole('button', { name: 'Verify email' }).click()
    await expect(heading(page, 'Email verified')).toBeVisible()
    await page.goto('/account')
    await expect(heading(page, 'Account')).toBeVisible()

    const first = await connect(page, request, firstDevice)
    plugins.push(first.plugin)
    await page.goto('/account/sessions')
    await expect(page).toHaveURL(/\/account#sessions$/)
    await expect(page.locator('#sessions details')).toHaveAttribute('open', '')
    await expect(
      page.locator('#sessions').getByRole('heading', { name: 'This browser' }),
    ).toBeVisible()
    await expect(
      page
        .locator('#sessions')
        .getByRole('heading', { name: 'Plugin session' }),
    ).toBeVisible()
    await expect(page.locator('#sessions').getByText(firstDevice)).toBeVisible()

    otherContext = await browser.newContext({ ignoreHTTPSErrors: true })
    const other = await otherContext.newPage()
    await other.goto('/login')
    await signIn(other)
    await expect(heading(other, 'History')).toBeVisible()
    await page.reload()
    await expect(
      page.locator('#sessions').getByRole('heading', { name: 'Other browser' }),
    ).toBeVisible()

    await page.getByRole('button', { name: 'Revoke Plugin session' }).click()
    const pluginConfirmation = page.getByLabel(
      'Revoke Plugin session confirmation',
    )
    await expect(pluginConfirmation).toContainText(firstDevice)
    await expect(pluginConfirmation).toContainText(
      'This ends access for this Plugin session only.',
    )
    const lostRefreshRequest = randomBytes(32).toString('base64url')
    const rotated = await refresh(
      request,
      first.token.refresh_token,
      lostRefreshRequest,
    )
    expect(rotated.status()).toBe(200)
    const refreshed = z
      .object({ refresh_token: z.string().min(1) })
      .parse(await rotated.json())
    await pluginConfirmation
      .getByRole('button', { name: 'Revoke session' })
      .click()
    const firstBearer = await request.get('/api/me', {
      headers: { Authorization: 'Bearer ' + first.token.access_token },
    })
    expect(firstBearer.status()).toBe(401)
    expect(
      (
        await refresh(request, first.token.refresh_token, lostRefreshRequest)
      ).status(),
    ).toBe(400)
    expect(
      (
        await refresh(
          request,
          refreshed.refresh_token,
          randomBytes(32).toString('base64url'),
        )
      ).status(),
    ).toBe(400)
    await expect(page.getByText(firstDevice)).toBeVisible()

    const second = await connect(page, request, secondDevice)
    plugins.push(second.plugin)
    await page.goto('/account/devices')
    await expect(page).toHaveURL(/\/account#devices$/)
    await expect(page.locator('#devices details')).toHaveAttribute('open', '')
    await page
      .getByRole('button', { name: 'Disconnect ' + secondDevice })
      .click()
    const deviceConfirmation = page.getByLabel(
      'Disconnect ' + secondDevice + ' confirmation',
    )
    await expect(deviceConfirmation).toContainText(
      'Reconnect this installation from RuneLite when you are ready.',
    )
    await deviceConfirmation
      .getByRole('button', { name: 'Disconnect device' })
      .click()
    await expect(page.locator('#devices')).toContainText('Disconnected')
    const secondBearer = await request.get('/api/me', {
      headers: { Authorization: 'Bearer ' + second.token.access_token },
    })
    expect(secondBearer.status()).toBe(401)
    await expect(page.locator('#devices')).toContainText(firstDevice)

    await page.goto('/account/sessions')
    await page.getByRole('button', { name: 'Revoke Other browser' }).click()
    const browserConfirmation = page.getByLabel(
      'Revoke Other browser confirmation',
    )
    await expect(browserConfirmation).toContainText(
      'This ends access for that Browser session only.',
    )
    await browserConfirmation
      .getByRole('button', { name: 'Revoke session' })
      .click()
    await expect(
      page.locator('#sessions').getByRole('heading', { name: 'This browser' }),
    ).toBeVisible()
    await expect(
      page.locator('#sessions').getByRole('heading', { name: 'Other browser' }),
    ).toHaveCount(0)
    await other.goto('/account')
    await expect(heading(other, 'Sign in')).toBeVisible()

    await page.locator('#sessions summary').focus()
    await page.keyboard.press('Space')
    await expect(page.locator('#sessions details')).not.toHaveAttribute(
      'open',
      '',
    )
    await expect(page.locator('#sessions summary')).toBeFocused()
    await page.keyboard.press('Space')
    await expect(page.locator('#sessions details')).toHaveAttribute('open', '')
    await expect(page.locator('#sessions summary')).toBeFocused()
    await fits(page)

    await page.getByRole('button', { name: 'Revoke This browser' }).click()
    const currentConfirmation = page.getByLabel(
      'Revoke This browser confirmation',
    )
    await expect(currentConfirmation).toContainText(
      'This signs you out of flip on this Browser.',
    )
    await currentConfirmation
      .getByRole('button', { name: 'Revoke session' })
      .click()
    await expect(heading(page, 'Sign in')).toBeVisible()
  } finally {
    await otherContext?.close()
    for (const plugin of plugins) await plugin.close()
  }
})
