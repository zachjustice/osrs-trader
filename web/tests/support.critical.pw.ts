import type { Page } from '@playwright/test'
import { test, expect, mockAccount } from './browser'

const address = 'contact@zachjustice.dev'

async function expectRequestGuidance(page: Page) {
  const requests = page.locator('#account-requests')
  await expect(requests).toBeVisible()
  await expect(
    requests.getByRole('link', { name: address }).first(),
  ).toHaveAttribute('href', 'mailto:' + address)
  await expect(requests).toContainText('email address registered')
  await expect(requests).toContainText('handled by hand')
  await expect(requests).toContainText('confirm that you own')
  await expect(requests).toContainText('remaining Paid access')
  await expect(requests).toContainText('recurring Subscription is canceled')
  await expect(requests).toContainText('.runelite/plugin-data/flip-copilot')
  await expect(requests).toContainText('locally recorded Offer data')
  await expect(requests).toContainText('saved snapshots')
  await expect(requests).toContainText('observations awaiting upload')
  await expect(requests).toContainText('close RuneLite and delete only')
  await expect(requests).toContainText('backup')
  const text = await requests.innerText()
  expect(text).not.toMatch(/deactivat|reactivat|self-service/i)
}

test('a signed-out person who cannot sign in finds the support address and Account request guidance', async ({
  page,
}) => {
  await mockAccount(page)
  await page.goto('/login')
  await page.getByRole('link', { name: 'Get help' }).click()
  await expect(page).toHaveURL(/\/#help$/)
  const support = page.locator('#support')
  await expect(support.getByRole('link', { name: address })).toHaveAttribute(
    'href',
    'mailto:' + address,
  )
  await expect(support.getByRole('link', { name: 'reset it' })).toHaveAttribute(
    'href',
    '/forgot-password',
  )
  await expect(support).toContainText('Never send your password')
  await expect(page.locator('#help')).not.toContainText(
    'No support contact has been published',
  )
  await expectRequestGuidance(page)
})

test('Account navigation reaches the support address and the request guidance', async ({
  page,
}) => {
  await mockAccount(page, 'verified')
  await page.goto('/')
  await page
    .getByRole('navigation', { name: 'Main navigation' })
    .getByRole('link', { name: 'Account' })
    .click()
  const section = page.getByRole('region', {
    name: 'Deletion and data requests',
  })
  await expect(section.getByRole('link', { name: address })).toHaveAttribute(
    'href',
    'mailto:' + address,
  )
  await section.getByRole('link', { name: 'How Account requests work' }).click()
  await expect(page).toHaveURL(/\/#account-requests$/)
  await expect(page.locator('#account-requests')).toBeInViewport()
  await expectRequestGuidance(page)
})
