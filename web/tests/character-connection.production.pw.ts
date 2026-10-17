import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'
import {
  detectCharacter,
  mailedLink,
  pluginBearer,
  registerVerified,
} from './qa'

// One compiled deployment serves this file per viewport. Its budgets allow
// three lifecycle emails per hour and five sign-ins per minute per client
// address, so the journey registers two Accounts and signs in three times.
const owner = 'character-connection-owner@example.com'
const newcomer = 'character-connection-newcomer@example.com'
const password = 'character connection journey password'

const heading = (page: Page, name: string) =>
  page.getByRole('heading', { level: 1, name, exact: true })
async function signIn(page: Page, address: string) {
  await page.getByLabel('Email address').fill(address)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
}
async function fits(page: Page) {
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true)
}
async function websiteAction(
  bearer: string,
  request: Parameters<typeof detectCharacter>[0],
  hash: string,
  name: string,
) {
  const detected = await detectCharacter(request, bearer, {
    hash,
    name,
    membership: 'f2p',
  })
  expect(detected.outcome).toBe('confirmation_needed')
  expect(detected.website_path).toMatch(
    /^\/characters\/confirm\?connection=[A-Za-z0-9_-]{43}$/,
  )
  return detected.website_path ?? ''
}

test('an Account holder confirms a detected Character after signing in, and a new Account keeps the context through signup but cannot use it', async ({
  page,
  request,
  browser,
}) => {
  test.setTimeout(180_000)
  await registerVerified(page, owner, password)
  const bearer = await pluginBearer(page, request)
  await detectCharacter(request, bearer, {
    hash: '7364519283746501928',
    name: 'Zezima',
    membership: 'member',
  })
  const altPage = await websiteAction(bearer, request, '1002', 'Alt Operator')
  const otherPage = await websiteAction(bearer, request, '1003', 'Not Yours')

  await test.step('sign-in leads to the confirmation, which links the Character as Inactive', async () => {
    const context = await browser.newContext({ ignoreHTTPSErrors: true })
    const visitor = await context.newPage()
    await visitor.goto(altPage)
    await expect(heading(visitor, 'Sign in')).toBeVisible()
    await signIn(visitor, owner)
    await expect(heading(visitor, 'Confirm a Character')).toBeVisible()
    expect(new URL(visitor.url()).pathname).toBe('/characters/confirm')
    const main = visitor.getByRole('main')
    await expect(main).toContainText('Alt Operator')
    await expect(main).toContainText('Free-to-play')
    await expect(main).toContainText(
      'stays Inactive: 1 of 1 Character slot is in use',
    )
    await fits(visitor)
    await visitor.getByRole('button', { name: 'Confirm Character' }).click()
    await expect(heading(visitor, 'Character confirmed')).toBeVisible()
    await expect(visitor.getByRole('status')).toHaveText(
      'Alt Operator is linked to your Account and Inactive.',
    )
    await fits(visitor)
    await visitor.getByRole('link', { name: 'View your Characters' }).click()
    const list = visitor
      .locator('#characters')
      .getByRole('list', { name: 'Characters' })
    await expect(list.getByRole('listitem')).toHaveCount(2)
    await expect(
      list.getByRole('heading', { name: 'Zezima (Primary)' }),
    ).toBeVisible()
    await expect(
      list.getByRole('listitem').filter({ hasText: 'Alt Operator' }),
    ).toContainText('Inactive, every Character slot is in use')
    await context.close()
  })

  await test.step('signup and email verification keep the context, and the new Account is refused it', async () => {
    const context = await browser.newContext({ ignoreHTTPSErrors: true })
    const visitor = await context.newPage()
    await visitor.goto(otherPage)
    await expect(heading(visitor, 'Sign in')).toBeVisible()
    await visitor.getByRole('link', { name: 'Create an Account' }).click()
    await visitor.getByLabel('Display name').fill('Newcomer')
    await visitor.getByLabel('Email address').fill(newcomer)
    await visitor.getByLabel('Password', { exact: true }).fill(password)
    await visitor.getByRole('button', { name: 'Create Account' }).click()
    await expect(heading(visitor, 'Check your email')).toBeVisible()
    await visitor.getByRole('link', { name: 'Go to sign in' }).click()
    await signIn(visitor, newcomer)
    await expect(heading(visitor, 'Verify your email')).toBeVisible()
    expect(new URL(visitor.url()).pathname).toBe('/characters/confirm')

    await visitor.goto(await mailedLink(newcomer, 'Verify your email address'))
    await visitor.getByRole('button', { name: 'Verify email' }).click()
    await visitor
      .getByRole('link', { name: 'Continue to Character confirmation' })
      .click()
    await expect(heading(visitor, 'Confirmation unavailable')).toBeVisible()
    await expect(visitor.getByRole('alert')).toContainText(
      'expired or was started for another Account',
    )
    await expect(
      visitor.getByRole('button', { name: 'Confirm Character' }),
    ).toHaveCount(0)
    await fits(visitor)
    await visitor.goto('/account')
    await expect(visitor.locator('#characters')).toContainText(
      'No Characters are linked yet.',
    )
    await context.close()
  })

  await page.goto('/account')
  await expect(
    page
      .locator('#characters')
      .getByRole('list', { name: 'Characters' })
      .getByRole('listitem'),
  ).toHaveCount(2)
})
