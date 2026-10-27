import AxeBuilder from '@axe-core/playwright'
import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'
import { z } from 'zod'
import { mailedLink, pluginRequest } from './qa'

// One compiled deployment serves this whole file, and it allows each client
// address three lifecycle emails per hour and five sign-ins per minute. The
// journey therefore shares one Account across its steps and sends exactly
// one registration, one reset and one email change.
const email = 'access-production@example.com'
const changed = 'access-production-new@example.com'
const first = 'first production access password'
const second = 'second production access password'
const device = 'RuneLite (production access journey)'

const nav = (page: Page) =>
  page.getByRole('navigation', { name: 'Main navigation' })
const heading = (page: Page, name: string) =>
  page.getByRole('heading', { level: 1, name, exact: true })
async function signIn(page: Page, address: string, password: string) {
  await page.getByLabel('Email address').fill(address)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
}
async function signOut(page: Page) {
  await nav(page).getByRole('button', { name: 'Sign out' }).click()
  await expect(heading(page, 'Sign in')).toBeVisible()
}
async function fits(page: Page) {
  for (const scale of ['200%', '100%']) {
    await page.addStyleTag({ content: `html { font-size: ${scale} }` })
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true)
  }
}

test('supporting journeys stay usable on every screen and explain dead ends', async ({
  page,
  context,
}) => {
  const errors: string[] = []
  page.on('console', (message) => {
    if (
      message.type() === 'error' &&
      !message.location().url.endsWith('/api/me') &&
      !message.location().url.endsWith('/account/no-such-section')
    )
      errors.push(message.text())
  })
  for (const [path, title] of [
    ['/login', 'Sign in'],
    ['/register', 'Create your Account'],
    ['/forgot-password', 'Reset your password'],
    ['/verify-email', 'Verify your email'],
    ['/reset-password', 'Choose a new password'],
    ['/change-email/confirm', 'Confirm your new email'],
    ['/reactivate', 'Reactivation links are no longer used'],
  ] as const) {
    const response = await page.goto(path)
    expect(response?.status()).toBe(200)
    await expect(heading(page, title)).toBeVisible()
    await fits(page)
  }

  // An old reactivation link's credential leaves the address bar unused.
  await page.goto('/')
  await page.goto('/reactivate#bGVnYWN5LXJlYWN0aXZhdGlvbi10b2tlbg')
  await expect(page).toHaveURL(/\/reactivate$/)
  await expect(page.getByRole('main')).toContainText(
    'flip doesn’t reactivate Accounts from emailed links',
  )
  await expect(
    page.getByRole('main').getByRole('link', { name: 'Sign in' }),
  ).toHaveAttribute('href', '/login')

  const missing = await page.goto('/account/no-such-section')
  expect(missing?.status()).toBe(404)
  await expect(heading(page, 'Page not found')).toBeVisible()
  const suggested = page.getByRole('navigation', { name: 'Suggested pages' })
  await expect(suggested.getByRole('link', { name: 'Home' })).toBeVisible()
  await expect(suggested.getByRole('link', { name: 'Sign in' })).toBeVisible()
  await fits(page)
  expect(
    (
      await new AxeBuilder({ page })
        .withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'])
        .analyze()
    ).violations,
  ).toEqual([])

  // Keyboard users reach the page content first and land on announced errors.
  const keyboard = await context.newPage()
  await keyboard.goto('/forgot-password')
  await expect(heading(keyboard, 'Reset your password')).toBeVisible()
  await expect(keyboard.locator('#main')).toBeFocused()
  await keyboard.keyboard.press('Tab')
  await expect(keyboard.getByLabel('Email address')).toBeFocused()
  await keyboard.getByLabel('Email address').press('Enter')
  await expect(keyboard.getByRole('alert')).toBeFocused()
  await expect(keyboard.getByRole('alert')).toHaveText(
    'Enter a valid email address.',
  )
  await keyboard.close()
  expect(errors).toEqual([])
})

test('a Plugin connection, recovery and return destinations survive the real Account lifecycle', async ({
  page,
  baseURL,
}, testInfo) => {
  test.skip(
    testInfo.project.name !== 'desktop-1440',
    'one deployment allows one registration journey',
  )
  test.setTimeout(120_000)
  const plugin = await pluginRequest(device)
  try {
    let handle = ''
    await test.step('the Plugin request leads to sign-in and registration', async () => {
      await page.goto(plugin.entry)
      await expect(page).toHaveURL(
        /\/login\?return_to=%2Fauthorize%3Frequest_id%3D[A-Za-z0-9_-]+$/,
      )
      handle =
        new URLSearchParams(
          new URL(page.url()).searchParams.get('return_to')?.split('?')[1],
        ).get('request_id') ?? ''
      expect(handle).not.toBe('')
      await expect(page.getByText('CONNECT RUNELITE')).toBeVisible()
      await page.getByRole('link', { name: 'Create an Account' }).click()
      await expect(heading(page, 'Create your Account')).toBeVisible()
      await page.getByLabel('Display name').press('Enter')
      await expect(page.getByRole('alert')).toBeFocused()
      await page.getByLabel('Display name').fill('Access Journey')
      await page.getByLabel('Email address').fill(email)
      await page.getByLabel('Password', { exact: true }).fill(first)
      await page.getByRole('button', { name: 'Create Account' }).click()
      await expect(heading(page, 'Check your email')).toBeVisible()
      await page.getByRole('link', { name: 'Go to sign in' }).click()
      await expect(page).toHaveURL(
        '/login?return_to=' +
          encodeURIComponent('/authorize?request_id=' + handle),
      )
    })

    await test.step('a pending Account resumes the request and keeps Account access', async () => {
      await signIn(page, email, first)
      await expect(page).toHaveURL('/authorize?request_id=' + handle)
      await expect(heading(page, 'Verify your email')).toBeVisible()
      await expect(page.getByRole('main')).toContainText(email)
      await nav(page).getByRole('link', { name: 'Account' }).click()
      await expect(heading(page, 'Account')).toBeVisible()
      await page.goto('/history')
      await expect(heading(page, 'Verify your email')).toBeVisible()
    })

    await test.step('the emailed link verifies and returns to the request', async () => {
      const link = await mailedLink(email, 'Verify your email address')
      expect(new URL(link).origin).toBe(new URL(baseURL ?? '').origin)
      await page.goto(link)
      await expect(page).toHaveURL(/\/verify-email$/)
      await page.getByRole('button', { name: 'Verify email' }).click()
      await expect(heading(page, 'Email verified')).toBeVisible()
      await page
        .getByRole('link', { name: 'Continue to RuneLite connection' })
        .click()
      await expect(heading(page, 'Connect RuneLite')).toBeVisible()
      await expect(page.getByRole('main')).toContainText(device)
      expect(
        await page.locator('meta[name=referrer]').getAttribute('content'),
      ).toBe('same-origin')
      const decision = page.waitForRequest((request) =>
        request.url().endsWith('/api/auth/authorize/approve'),
      )
      const callback = page.waitForURL(/^http:\/\/127\.0\.0\.1:\d+\/callback\?/)
      await page.getByRole('button', { name: 'Approve connection' }).click()
      const posted = await decision
      expect(posted.headers().origin).toBe(new URL(baseURL ?? '').origin)
      expect(
        new URLSearchParams(posted.postData() ?? '').get('request_id'),
      ).toBe(handle)
      await callback
      expect(plugin.callbacks).toHaveLength(1)
      expect(plugin.callbacks[0]?.searchParams.get('state')).toBe(plugin.state)
      expect(plugin.callbacks[0]?.searchParams.get('code')).toBeTruthy()
    })

    await test.step('a request is denied from a page no other site can frame', async () => {
      const denied = await pluginRequest(device + ' denied')
      try {
        const document = await page.goto(denied.entry)
        await expect(heading(page, 'Connect RuneLite')).toBeVisible()
        expect(new URL(document?.url() ?? '').pathname).toBe('/authorize')
        const headers = (await document?.allHeaders()) ?? {}
        expect(headers['content-security-policy']).toBe(
          "frame-ancestors 'none'",
        )
        expect(headers['x-frame-options']).toBe('DENY')
        expect(headers['x-content-type-options']).toBe('nosniff')
        // The QA deployment's origin is loopback.
        expect(headers['strict-transport-security']).toBeUndefined()
        const decision = page.waitForRequest((request) =>
          request.url().endsWith('/api/auth/authorize/deny'),
        )
        const callback = page.waitForURL(
          /^http:\/\/127\.0\.0\.1:\d+\/callback\?/,
        )
        await page.getByRole('button', { name: 'Deny connection' }).click()
        expect((await decision).headers().origin).toBe(
          new URL(baseURL ?? '').origin,
        )
        await callback
        expect(denied.callbacks).toHaveLength(1)
        expect(denied.callbacks[0]?.searchParams.get('state')).toBe(
          denied.state,
        )
        expect(denied.callbacks[0]?.searchParams.get('error')).toBe(
          'access_denied',
        )
      } finally {
        await denied.close()
      }
    })

    await test.step('a verified Account opens History', async () => {
      await page.goto('/history')
      await expect(heading(page, 'Analytics')).toBeVisible()
      await signOut(page)
    })

    await test.step('password recovery replaces the password and signs every browser out', async () => {
      await page.getByRole('link', { name: 'Forgot your password?' }).click()
      await page.getByLabel('Email address').fill(email)
      await page.getByRole('button', { name: 'Send reset link' }).click()
      await expect(page.getByRole('status')).toContainText(
        'If that email is registered and eligible',
      )
      await page.goto(await mailedLink(email, 'Reset your password'))
      await expect(page).toHaveURL(/\/reset-password$/)
      await page.getByLabel('New password', { exact: true }).fill(second)
      await page.getByRole('button', { name: 'Change password' }).click()
      await expect(heading(page, 'Password changed')).toBeVisible()
      await page
        .getByRole('main')
        .getByRole('link', { name: 'Sign in' })
        .click()
    })

    await test.step('a malicious return is refused and sign-in opens History once the request is decided', async () => {
      await page.goto('/login?return_to=https%3A%2F%2Fattacker.example%2Fsteal')
      await expect(page).toHaveURL(/\/login$/)
      await page.goto(
        '/login?return_to=' +
          encodeURIComponent('/authorize?request_id=x&next=//attacker.example'),
      )
      await expect(
        page.getByRole('link', { name: 'Create an Account' }),
      ).toHaveAttribute('href', '/register')
      await signIn(page, email, first)
      await expect(page.getByRole('alert')).toHaveText(
        'Incorrect email or password.',
      )
      await signIn(page, email, second)
      await expect(page).toHaveURL(/\/history$/)
      await expect(heading(page, 'Analytics')).toBeVisible()
      await signOut(page)
    })

    await test.step('an explicit return destination survives sign-in', async () => {
      await page.goto('/account')
      await expect(page).toHaveURL('/login?return_to=%2Faccount')
      await signIn(page, email, second)
      await expect(page).toHaveURL(/\/account$/)
      await expect(heading(page, 'Account')).toBeVisible()
    })

    await test.step('an email-change link still confirms the new address', async () => {
      const csrf = z
        .object({ csrf_token: z.string() })
        .parse(await (await page.request.get('/api/auth/csrf')).json())
      const requested = await page.request.post('/api/me/email', {
        data: { new_email: changed, current_password: second },
        headers: { 'X-CSRF-Token': csrf.csrf_token, Referer: page.url() },
      })
      expect(requested.status()).toBe(202)
      await page.goto(
        await mailedLink(changed, 'Confirm your new email address'),
      )
      await expect(page).toHaveURL(/\/change-email\/confirm$/)
      await page.getByRole('button', { name: 'Confirm new email' }).click()
      await expect(heading(page, 'Email address changed')).toBeVisible()
      await expect(
        nav(page).getByRole('link', { name: 'Sign in' }),
      ).toBeVisible()
      await page
        .getByRole('main')
        .getByRole('link', { name: 'Sign in' })
        .click()
      await signIn(page, changed, second)
      await expect(page).toHaveURL(/\/history$/)
    })
  } finally {
    await plugin.close()
  }
})
