import { expect, test } from '@playwright/test'
import type { Locator, Page } from '@playwright/test'
import { detectCharacter, pluginBearer, registerVerified } from './qa'

const owner = 'character-actions@example.com'
const password = 'character actions journey password'

const heading = (page: Page, name: string) =>
  page.getByRole('heading', { level: 1, name, exact: true })
async function fits(page: Page) {
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true)
}
function row(page: Page, name: string) {
  return page
    .locator('#characters')
    .getByRole('list', { name: 'Characters' })
    .getByRole('listitem')
    .filter({
      has: page.getByRole('heading', { name: new RegExp(`^${name}`) }),
    })
}
// Opens an action's preview, checks it, and commits it.
async function act(
  page: Page,
  item: Locator,
  trigger: string,
  submit: string,
  effect: string,
  done: string,
) {
  await item.getByRole('button', { name: trigger, exact: true }).click()
  const preview = page.getByRole('form', { name: `${trigger} confirmation` })
  await expect(preview).toContainText(effect)
  await fits(page)
  await preview.getByRole('button', { name: submit, exact: true }).click()
  await expect(
    page.locator('#characters').getByRole('status').filter({ hasText: done }),
  ).toBeVisible()
  await expect(preview).toHaveCount(0)
}

test('an Account holder free-replaces on confirmation, then replaces, chooses the Primary, releases and reassigns from Characters', async ({
  page,
  browser,
  request,
}) => {
  test.setTimeout(180_000)
  await registerVerified(page, owner, password)
  const bearer = await pluginBearer(page, request)
  await detectCharacter(request, bearer, {
    hash: '7364519283746501928',
    name: 'Zezima',
    membership: 'member',
  })
  const alt = await detectCharacter(request, bearer, {
    hash: '1002',
    name: 'Alt Operator',
    membership: 'f2p',
  })
  expect(alt.outcome).toBe('confirmation_needed')

  await test.step('the confirmation page previews and sends the explicit free replacement', async () => {
    await page.goto(alt.website_path ?? '')
    await expect(heading(page, 'Confirm a Character')).toBeVisible()
    const main = page.getByRole('main')
    await expect(main).toContainText('stays Inactive')
    await page
      .getByRole('radio', { name: 'Replace Zezima on the free slot' })
      .check()
    await expect(main).toContainText(
      'Zezima becomes Inactive and keeps its link and trade history.',
    )
    await fits(page)
    await page
      .getByRole('button', { name: 'Confirm and replace Zezima' })
      .click()
    await expect(heading(page, 'Character confirmed')).toBeVisible()
    await expect(page.getByRole('status')).toHaveText(
      'Alt Operator is linked to your Account and active.',
    )
  })

  await page.goto('/account')
  await expect(row(page, 'Zezima')).toContainText(
    'Inactive, every Character slot is in use',
  )
  await expect(row(page, 'Alt Operator')).toContainText(
    'Active, using the free Character slot',
  )

  await test.step('replace back on the free slot without a cooldown', async () => {
    await act(
      page,
      row(page, 'Zezima'),
      'Replace Alt Operator with Zezima',
      'Replace Alt Operator',
      'no cooldown',
      'Zezima is active on the free slot, and Alt Operator is Inactive.',
    )
    await expect(row(page, 'Zezima')).toContainText('Active, using the free')
    await expect(row(page, 'Alt Operator')).toContainText(
      'Inactive, every Character slot is in use',
    )
  })

  await test.step('choosing the Primary character moves no assignment', async () => {
    await act(
      page,
      row(page, 'Alt Operator'),
      'Make Alt Operator Primary',
      'Make Alt Operator Primary',
      'No Character slot changes',
      'Alt Operator is your Primary character and is still Inactive.',
    )
    await expect(
      page.getByRole('heading', { name: 'Alt Operator (Primary)' }),
    ).toBeVisible()
    await expect(row(page, 'Zezima')).toContainText('Active, using the free')
    await expect(row(page, 'Alt Operator')).toContainText('Inactive')
  })

  await test.step('a released Character stays released when RuneLite detects it again', async () => {
    await act(
      page,
      row(page, 'Zezima'),
      'Release Zezima',
      'Release Zezima',
      'will not assign it again',
      'Zezima was released and is Inactive.',
    )
    await expect(page.locator('#characters')).toContainText(
      '0 of 1 Character slot in use',
    )
    const detected = await detectCharacter(request, bearer, {
      hash: '7364519283746501928',
      name: 'Zezima',
      membership: 'member',
    })
    expect(detected.outcome).toBe('inactive')
    await page.reload()
    await expect(row(page, 'Zezima')).toContainText(
      'Inactive, not assigned to a Character slot',
    )
  })

  await test.step('a stale preview reports the slot another tab took, and the list shows it without a reload', async () => {
    const zezima = row(page, 'Zezima')
    await zezima.getByRole('button', { name: 'Assign Zezima a slot' }).click()
    const preview = page.getByRole('form', {
      name: 'Assign Zezima a slot confirmation',
    })
    await expect(preview).toContainText('takes an open Character slot')

    const context = await browser.newContext({
      ignoreHTTPSErrors: true,
      storageState: await page.context().storageState(),
    })
    const other = await context.newPage()
    await other.goto('/account')
    await act(
      other,
      row(other, 'Alt Operator'),
      'Assign Alt Operator a slot',
      'Assign Alt Operator',
      'takes an open Character slot',
      'Alt Operator is active.',
    )
    await context.close()

    await preview.getByRole('button', { name: 'Assign Zezima' }).click()
    await expect(preview.getByRole('alert')).toContainText(
      'Every Character slot is in use now.',
    )
    await fits(page)
    await preview.getByRole('button', { name: 'Cancel' }).click()
    await expect(row(page, 'Alt Operator')).toContainText(
      'Active, using the free Character slot',
    )
    await expect(
      row(page, 'Zezima').getByRole('button', {
        name: 'Replace Alt Operator with Zezima',
        exact: true,
      }),
    ).toBeVisible()
    await act(
      page,
      row(page, 'Zezima'),
      'Replace Alt Operator with Zezima',
      'Replace Alt Operator',
      'no cooldown',
      'Zezima is active on the free slot, and Alt Operator is Inactive.',
    )
  })
  await fits(page)
})
