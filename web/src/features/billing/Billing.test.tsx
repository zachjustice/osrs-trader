import { QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { z } from 'zod'
import { Billing } from './Billing'
import { createSession } from '../../infrastructure/session'
import {
  billingFixtures,
  charactersFixtures,
  getFixture,
  response,
  sessionFixtures,
} from '../../../tests/fixtures'

it('waits for a verified Account billing summary and retries a failed read before enabling Checkout', async () => {
  let release: (value: Response) => void = () => {
    throw new Error('billing read did not start')
  }
  let reads = 0
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/billing/preview')
      return Promise.resolve(
        new Response(
          JSON.stringify({
            characters: 1,
            interval: 'monthly',
            amount_cents: 100,
            currency: 'usd',
            effective: 'after payment confirmation',
          }),
        ),
      )
    if (path === '/api/characters')
      return Promise.resolve(response(getFixture(charactersFixtures, 'empty')))
    if (path === '/api/billing') {
      reads++
      return reads === 1
        ? new Promise<Response>((resolve) => {
            release = resolve
          })
        : Promise.resolve(response(getFixture(billingFixtures, 'unopened')))
    }
    throw new Error('Unexpected request')
  })
  const session = createSession({ fetcher })
  await session.resolveIdentity()
  render(
    <QueryClientProvider client={session.queryClient}>
      <Billing
        session={session}
        status="verified"
        context={null}
        purchase={null}
        onContext={() => {}}
        onCheckout={() => {}}
      />
    </QueryClientProvider>,
  )
  expect(await screen.findByText('Loading your billing summary…')).toBeTruthy()
  expect(
    screen.queryByRole('form', { name: 'Choose Character capacity' }),
  ).toBeNull()
  release(new Response('{"detail":42}'))
  expect(
    await screen.findByRole('button', { name: 'Retry billing summary' }),
  ).toBeTruthy()
  expect(
    screen.queryByRole('form', { name: 'Choose Character capacity' }),
  ).toBeNull()
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Retry billing summary' }))
  expect(
    (
      await screen.findByRole('button', {
        name: 'Continue to Stripe Checkout',
      })
    ).hasAttribute('disabled'),
  ).toBe(false)
})

it('shows a paid Account its current plan without a purchase form', async () => {
  const paid = getFixture(billingFixtures, 'paid_unopened')
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/billing')
      return Promise.resolve(
        response({
          ...paid,
          body: {
            ...z.record(z.string(), z.unknown()).parse(paid.body),
            capacity: 3,
            interval: 'monthly',
            amount_cents: 200,
          },
        }),
      )
    if (path === '/api/billing/preview')
      return Promise.resolve(
        new Response(
          JSON.stringify({
            characters: 1,
            interval: 'monthly',
            amount_cents: 100,
            currency: 'usd',
            effective: 'after payment confirmation',
          }),
        ),
      )
    if (path === '/api/characters')
      return Promise.resolve(response(getFixture(charactersFixtures, 'empty')))
    throw new Error('Unexpected request')
  })
  const session = createSession({ fetcher })
  await session.resolveIdentity()
  render(
    <QueryClientProvider client={session.queryClient}>
      <Billing
        session={session}
        status="verified"
        context={null}
        purchase={null}
        onContext={() => {}}
        onCheckout={() => {}}
      />
    </QueryClientProvider>,
  )
  expect(
    (await screen.findByRole('region', { name: 'Current membership' }))
      .textContent,
  ).toContain('3 Character slots')
  expect(
    screen.queryByRole('form', { name: 'Choose Character capacity' }),
  ).toBeNull()
})

it('shows a saved purchase awaiting verification without a conflicting default price', async () => {
  const session = createSession({
    fetcher: (path) =>
      path === '/api/me'
        ? Promise.resolve(response(getFixture(sessionFixtures, 'me_pending')))
        : Promise.reject(new Error('Unexpected request')),
  })
  await session.resolveIdentity()
  render(
    <QueryClientProvider client={session.queryClient}>
      <Billing
        session={session}
        status="pending"
        context="22345678-1234-4234-8234-123456789abc"
        purchase={null}
        onContext={() => {}}
        onCheckout={() => {}}
      />
    </QueryClientProvider>,
  )
  expect(
    screen.getByText(/Verify your email to complete your purchase/),
  ).toBeTruthy()
  expect(screen.queryByText('$1.00 each month')).toBeNull()
  expect(
    screen.queryByRole('form', { name: 'Choose Character capacity' }),
  ).toBeNull()
})
