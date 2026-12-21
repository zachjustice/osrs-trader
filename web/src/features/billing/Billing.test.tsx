import { QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { z } from 'zod'
import { Billing } from './Billing'
import { createSession } from '../../infrastructure/session'
import {
  billingFixtures,
  billingGraceFixtures,
  billingIncreaseFixtures,
  billingReductionFixtures,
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
        name: 'Review purchase',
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
  await openTask('Renewal')
  expect(
    (await screen.findByRole('region', { name: 'Current membership' }))
      .textContent,
  ).toContain('3 Characters')
  expect(
    screen.getByRole('button', { name: 'Review cancelling renewal' }),
  ).toBeTruthy()
  expect(
    screen.queryByRole('form', { name: 'Choose Character capacity' }),
  ).toBeNull()
})

it('previews and schedules annual billing with the future charge and retained capacity', async () => {
  const paid = getFixture(billingFixtures, 'paid_unopened')
  const base = z.record(z.string(), z.unknown()).parse(paid.body)
  let account: Record<string, unknown> = {
    ...base,
    capacity: 3,
    interval: 'monthly',
    amount_cents: 200,
  }
  const preview = {
    revision: 0,
    effective_at_ms: Date.now() + 86400000,
    current_capacity: 3,
    current_interval: 'monthly',
    current_amount_cents: 200,
    future_capacity: 3,
    future_interval: 'annual',
    future_amount_cents: 2000,
    currency: 'usd',
    renew: true,
  }
  const fetcher = vi.fn<typeof fetch>((path, init) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/characters')
      return Promise.resolve(response(getFixture(charactersFixtures, 'empty')))
    if (path === '/api/billing')
      return Promise.resolve(response({ ...paid, body: account }))
    if (path === '/api/billing/preview')
      return Promise.resolve(
        response({
          status: 200,
          body: {
            characters: 1,
            interval: 'monthly',
            amount_cents: 100,
            currency: 'usd',
            effective: 'after payment confirmation',
          },
        }),
      )
    if (path === '/api/billing/renewal/preview') {
      expect(
        JSON.parse(typeof init?.body === 'string' ? init.body : ''),
      ).toEqual({ interval: 'annual' })
      return Promise.resolve(response({ status: 200, body: preview }))
    }
    if (path === '/api/billing/renewal') {
      expect(
        z
          .object({
            interval: z.literal('annual'),
            revision: z.literal(0),
            mutation_key: z.string(),
          })
          .parse(JSON.parse(typeof init?.body === 'string' ? init.body : ''))
          .mutation_key,
      ).toBeTruthy()
      account = {
        ...account,
        future: {
          capacity: 3,
          interval: 'annual',
          renew: true,
          effective_at_ms: preview.effective_at_ms,
        },
      }
      return Promise.resolve(response({ status: 200, body: preview }))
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
  await openTask('Billing schedule')
  const user = userEvent.setup()
  await user.click(
    await screen.findByRole('button', { name: 'Review annual billing' }),
  )
  expect((await screen.findByText(/\$20\.00.*annual/)).textContent).toContain(
    '3 Character slots',
  )
  await user.click(
    screen.getByRole('button', { name: 'Schedule annual billing' }),
  )
  expect(await screen.findByText(/Next change.*annual/)).toBeTruthy()
})

it('hides reduction controls when a paid Account already has the smallest pack', async () => {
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
            capacity: 1,
            interval: 'monthly',
            amount_cents: 100,
          },
        }),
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
  ).toContain('1 Character')
  expect(screen.queryByLabelText('Schedule capacity reduction')).toBeNull()
})

it('confirms the visible renewal preview after the Account summary refreshes', async () => {
  const paid = getFixture(billingFixtures, 'paid_unopened')
  const base = z.record(z.string(), z.unknown()).parse(paid.body)
  let account: Record<string, unknown> = {
    ...base,
    capacity: 3,
    interval: 'monthly',
    amount_cents: 200,
  }
  const preview = {
    revision: 4,
    effective_at_ms: Date.now() + 86400000,
    current_capacity: 3,
    current_interval: 'monthly',
    current_amount_cents: 200,
    future_capacity: 3,
    future_interval: 'monthly',
    future_amount_cents: 0,
    currency: 'usd',
    renew: false,
  }
  const writes: unknown[] = []
  const fetcher = vi.fn<typeof fetch>((path, init) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/billing')
      return Promise.resolve(response({ ...paid, body: account }))
    if (path === '/api/characters')
      return Promise.resolve(response(getFixture(charactersFixtures, 'empty')))
    if (path === '/api/billing/preview')
      return Promise.resolve(
        response({
          status: 200,
          body: {
            characters: 1,
            interval: 'monthly',
            amount_cents: 100,
            currency: 'usd',
            effective: 'after payment confirmation',
          },
        }),
      )
    if (path === '/api/billing/renewal/preview')
      return Promise.resolve(response({ status: 200, body: preview }))
    if (path === '/api/billing/renewal') {
      writes.push(JSON.parse(typeof init?.body === 'string' ? init.body : ''))
      return Promise.resolve(response({ status: 200, body: preview }))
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
  await openTask('Renewal')
  const user = userEvent.setup()
  await user.click(
    await screen.findByRole('button', { name: 'Review cancelling renewal' }),
  )
  expect(
    await screen.findByRole('button', { name: 'Cancel renewal' }),
  ).toBeTruthy()
  account = {
    ...account,
    future: {
      capacity: 3,
      interval: 'monthly',
      renew: false,
      effective_at_ms: preview.effective_at_ms,
    },
  }
  await act(async () => {
    await session.queryClient.refetchQueries({
      queryKey: session.billingOptions().queryKey,
    })
  })
  expect(
    await screen.findByRole('button', { name: 'Review resuming renewal' }),
  ).toBeTruthy()
  // The refreshed summary now offers the opposite choice; the open review
  // must still submit what it showed, and nothing may be written before then.
  expect(writes).toEqual([])
  await user.click(screen.getByRole('button', { name: 'Cancel renewal' }))
  await vi.waitFor(() => {
    expect(screen.queryByRole('button', { name: 'Cancel renewal' })).toBeNull()
  })
  expect(writes).toHaveLength(1)
  const write = z
    .object({
      renew: z.boolean(),
      revision: z.number(),
      mutation_key: z.string(),
    })
    .strict()
    .parse(writes[0])
  expect(write.renew).toBe(preview.renew)
  expect(write.revision).toBe(preview.revision)
  expect(write.mutation_key.trim()).not.toBe('')
})

it('shows a paid Account the prorated increase and keeps current capacity while payment is pending', async () => {
  const paid = getFixture(billingFixtures, 'paid_unopened')
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/billing')
      return Promise.resolve(
        response({
          ...paid,
          body: {
            ...z.record(z.string(), z.unknown()).parse(paid.body),
            capacity: 1,
            interval: 'monthly',
            amount_cents: 100,
          },
        }),
      )
    if (path === '/api/characters')
      return Promise.resolve(response(getFixture(charactersFixtures, 'empty')))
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
    if (path === '/api/billing/preview')
      return Promise.resolve(
        new Response(
          JSON.stringify({
            characters: 3,
            interval: 'monthly',
            amount_cents: 200,
            currency: 'usd',
            effective: 'after payment confirmation',
          }),
        ),
      )
    if (path === '/api/billing/increases/preview')
      return Promise.resolve(
        response(getFixture(billingIncreaseFixtures, 'increase_preview')),
      )
    if (path === '/api/billing/increases')
      return Promise.resolve(
        response(getFixture(billingIncreaseFixtures, 'increase_pending')),
      )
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
  await openTask('Character capacity')
  expect(
    await screen.findByText(
      'Prorated increase after credits: $1.00 for the rest of this monthly period.',
    ),
  ).toBeTruthy()
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Review increase' }))
  await payIncrease()
  expect(
    await screen.findByText(
      /Payment pending. Your current Character slots remain available/,
    ),
  ).toBeTruthy()
  expect(
    screen.getByRole('region', { name: 'Current membership' }).textContent,
  ).toContain('1 Character')
  expect(screen.queryByRole('dialog')).toBeNull()
})

function paidIncreaseSession(
  options: {
    billing?: () => Response
    preview?: () => Response
    recurring?: (body: unknown) => Response
    increase?: (body: string) => Promise<Response>
  } = {},
) {
  const paid = getFixture(billingFixtures, 'paid_unopened')
  const fetcher = vi.fn<typeof fetch>((path, init) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/billing')
      return Promise.resolve(
        options.billing?.() ??
          response({
            ...paid,
            body: {
              ...z.record(z.string(), z.unknown()).parse(paid.body),
              capacity: 1,
              interval: 'monthly',
              amount_cents: 100,
            },
          }),
      )
    if (path === '/api/characters')
      return Promise.resolve(response(getFixture(charactersFixtures, 'empty')))
    if (path === '/api/billing/preview')
      return Promise.resolve(
        options.recurring?.(
          typeof init?.body === 'string' ? JSON.parse(init.body) : null,
        ) ?? response(getFixture(billingIncreaseFixtures, 'recurring_preview')),
      )
    if (path === '/api/billing/increases/preview')
      return Promise.resolve(
        options.preview?.() ??
          response(getFixture(billingIncreaseFixtures, 'increase_preview')),
      )
    if (path === '/api/billing/increases')
      return (
        options.increase?.(typeof init?.body === 'string' ? init.body : '') ??
        Promise.resolve(
          response(getFixture(billingIncreaseFixtures, 'increase_pending')),
        )
      )
    throw new Error('Unexpected request')
  })
  return createSession({ fetcher })
}

function renderPaidIncrease(session: ReturnType<typeof createSession>) {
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
}

for (const scenario of [
  {
    name: 'no_schedule',
    description:
      'increased capacity and current interval without a scheduled change',
    capacity: '7 Characters',
    charge: '$4.00 monthly',
  },
  {
    name: 'reduction',
    description: 'scheduled reduction capacity',
    capacity: '3 Characters',
    charge: '$2.00 monthly',
  },
  {
    name: 'interval_change',
    description: 'scheduled interval and its price',
    capacity: '5 Characters',
    charge: '$30.00 annual',
  },
  {
    name: 'combined_change',
    description: 'combined scheduled reduction and interval change',
    capacity: '3 Characters',
    charge: '$20.00 annual',
  },
  {
    name: 'cancelled',
    description: 'cancelled renewal without promising a recurring charge',
    capacity: null,
    charge: null,
  },
]) {
  it(`reviews an increase with ${scenario.description}`, async () => {
    const price = getFixture(billingIncreaseFixtures, `${scenario.name}_price`)
    const expectedPlan = z
      .object({ characters: z.number(), interval: z.string() })
      .parse(price.body)
    const session = paidIncreaseSession({
      billing: () =>
        response(
          getFixture(billingIncreaseFixtures, `${scenario.name}_account`),
        ),
      preview: () =>
        response(
          getFixture(billingIncreaseFixtures, `${scenario.name}_increase`),
        ),
      recurring: (body) => {
        const plan = z
          .object({ characters: z.number(), interval: z.string() })
          .parse(body)
        return plan.characters === expectedPlan.characters &&
          plan.interval === expectedPlan.interval
          ? response(price)
          : new Response(
              JSON.stringify({ detail: 'Unexpected renewal plan' }),
              { status: 422 },
            )
      },
    })
    await session.resolveIdentity()
    renderPaidIncrease(session)
    await openTask('Character capacity')
    await userEvent
      .setup()
      .click(await screen.findByRole('button', { name: 'Review increase' }))
    const dialog = within(
      await screen.findByRole('dialog', { name: 'Review increase' }),
    )
    expect(
      await dialog.findByText('7 Characters · $2.97 due now after credits.'),
    ).toBeTruthy()
    if (scenario.charge) {
      expect(
        await dialog.findByText(`At renewal: ${scenario.capacity}.`),
      ).toBeTruthy()
      expect(
        await dialog.findByText(`Recurring charge: ${scenario.charge}.`),
      ).toBeTruthy()
    } else {
      expect(
        await dialog.findByText(
          'Renewal remains cancelled. Paid access ends at the end of the current period.',
        ),
      ).toBeTruthy()
      expect(
        dialog.queryByText(
          /Recurring charge:|Checking recurring charge|Scheduled capacity remains/,
        ),
      ).toBeNull()
    }
    expect(
      dialog
        .getByRole('button', { name: /Pay .*and enable/ })
        .hasAttribute('disabled'),
    ).toBe(false)
  })
}

// Notices are found by role so the outcome is shown from the server's status
// and billing notice, never from message wording.
it('shows a pending increase that later fails and retries it with a new mutation key in the same mounted form, keeping the key for uncertain retries', async () => {
  let failed = false
  const keys: string[] = []
  const paid = getFixture(billingFixtures, 'paid_unopened')
  const session = paidIncreaseSession({
    billing: () =>
      response({
        ...paid,
        body: {
          ...z.record(z.string(), z.unknown()).parse(paid.body),
          capacity: 1,
          interval: 'monthly',
          amount_cents: 100,
          billing_notice: failed
            ? { kind: 'payment_failed', deadline_ms: null }
            : null,
        },
      }),
    increase: (body) => {
      const input = z
        .object({ mutation_key: z.string(), proration_date: z.number() })
        .parse(JSON.parse(body))
      keys.push(input.mutation_key)
      expect(input.proration_date).toBe(1790000000)
      if (keys.length === 2) return Promise.reject(new Error('connection lost'))
      return Promise.resolve(
        response(getFixture(billingIncreaseFixtures, 'increase_pending')),
      )
    },
  })
  await session.resolveIdentity()
  renderPaidIncrease(session)
  await openTask('Character capacity')
  const button = await screen.findByRole('button', {
    name: 'Review increase',
  })
  await screen.findByText(
    'Prorated increase after credits: $1.00 for the rest of this monthly period.',
  )
  const form = screen.getByRole('form', { name: 'Add Character packs' })
  expect(screen.queryByRole('alert')).toBeNull()
  await submitIncrease(button)
  expect(await within(form).findByRole('status')).toBeTruthy()
  expect(screen.queryByRole('alert')).toBeNull()
  expect(screen.queryByRole('dialog')).toBeNull()
  failed = true
  await act(async () => {
    await session.queryClient.invalidateQueries()
  })
  expect(await screen.findByRole('alert')).toBeTruthy()
  expect(within(form).queryByRole('status')).toBeNull()
  expect(form.isConnected).toBe(true)
  await submitIncrease(button)
  const review = screen.getByRole('dialog', { name: 'Review increase' })
  expect(await within(review).findByRole('alert')).toBeTruthy()
  await submitIncrease(button)
  expect(keys).toHaveLength(3)
  expect(keys[1]).not.toBe(keys[0])
  expect(keys[2]).toBe(keys[1])
})

it('refreshes an expired increase quote and retries with its new date and mutation key in the same form', async () => {
  const requests: { mutation_key: string; proration_date: number }[] = []
  let previews = 0
  const initial = getFixture(billingIncreaseFixtures, 'increase_preview')
  const session = paidIncreaseSession({
    preview: () => {
      previews++
      return previews === 1
        ? response(initial)
        : response(
            getFixture(billingIncreaseFixtures, 'increase_preview_refreshed'),
          )
    },
    increase: (body) => {
      const input = z
        .object({ mutation_key: z.string(), proration_date: z.number() })
        .parse(JSON.parse(body))
      requests.push(input)
      return Promise.resolve(
        requests.length === 1
          ? response(getFixture(billingIncreaseFixtures, 'increase_expired'))
          : response(getFixture(billingIncreaseFixtures, 'increase_pending')),
      )
    },
  })
  await session.resolveIdentity()
  renderPaidIncrease(session)
  await openTask('Character capacity')
  const button = await screen.findByRole('button', {
    name: 'Review increase',
  })
  await screen.findByText(
    'Prorated increase after credits: $1.00 for the rest of this monthly period.',
  )
  await submitIncrease(button)
  expect(
    await screen.findByText(
      'Prorated increase after credits: $1.00 for the rest of this monthly period.',
    ),
  ).toBeTruthy()
  await submitIncrease(button)
  expect(requests).toHaveLength(2)
  expect(requests[0]?.proration_date).toBe(1790000000)
  expect(requests[1]?.proration_date).toBe(1790000601)
  expect(requests[1]?.mutation_key).not.toBe(requests[0]?.mutation_key)
  expect(previews).toBe(2)
})

it('retries an uncertain increase with the key, date and amount it showed while a new attempt shows its own quote', async () => {
  const requests: { mutation_key: string; proration_date: number }[] = []
  let previews = 0
  const refreshed = getFixture(
    billingIncreaseFixtures,
    'increase_preview_refreshed',
  )
  const session = paidIncreaseSession({
    preview: () => {
      previews++
      return previews === 1
        ? response(getFixture(billingIncreaseFixtures, 'increase_preview'))
        : response({
            ...refreshed,
            body: {
              ...z.record(z.string(), z.unknown()).parse(refreshed.body),
              amount_cents: 250,
            },
          })
    },
    increase: (body) => {
      requests.push(
        z
          .object({ mutation_key: z.string(), proration_date: z.number() })
          .parse(JSON.parse(body)),
      )
      if (requests.length === 1)
        return Promise.reject(new Error('connection lost'))
      return Promise.resolve(
        response(getFixture(billingIncreaseFixtures, 'increase_failed')),
      )
    },
  })
  await session.resolveIdentity()
  renderPaidIncrease(session)
  await openTask('Character capacity')
  const button = await screen.findByRole('button', {
    name: 'Review increase',
  })
  await screen.findByText(
    'Prorated increase after credits: $1.00 for the rest of this monthly period.',
  )
  await submitIncrease(button)
  const user = userEvent.setup()
  const lost = screen.getByRole('dialog', { name: 'Review increase' })
  expect(await within(lost).findByRole('alert')).toBeTruthy()
  await user.click(
    within(lost).getByRole('button', { name: 'Back to settings' }),
  )
  await act(async () => {
    await session.queryClient.invalidateQueries({
      predicate: (query) => query.queryKey.includes('increase-preview'),
    })
  })
  await screen.findByText(
    'Prorated increase after credits: $2.50 for the rest of this monthly period.',
  )
  await user.click(button)
  const retry = screen.getByRole('dialog', { name: 'Review increase' })
  expect(within(retry).getByText(/\$1\.00 due now after credits/)).toBeTruthy()
  await user.click(
    within(retry).getByRole('button', { name: /Pay \$1\.00 and enable/ }),
  )
  await screen.findByText(/Payment failed/)
  await user.click(button)
  const fresh = screen.getByRole('dialog', { name: 'Review increase' })
  expect(within(fresh).getByText(/\$2\.50 due now after credits/)).toBeTruthy()
  await user.click(
    within(fresh).getByRole('button', { name: /Pay \$2\.50 and enable/ }),
  )
  expect(requests).toHaveLength(3)
  expect(requests[1]).toEqual(requests[0])
  expect(requests[0]?.proration_date).toBe(1790000000)
  expect(requests[2]?.proration_date).toBe(1790000601)
  expect(requests[2]?.mutation_key).not.toBe(requests[0]?.mutation_key)
})

it('shows a same-input quote as stale and blocks payment after refresh failure until Retry succeeds', async () => {
  let previews = 0
  const session = paidIncreaseSession({
    preview: () => {
      previews++
      return previews === 2
        ? new Response(
            JSON.stringify({
              code: 'invalid_fields',
              detail: 'Could not refresh quote.',
            }),
            { status: 422, headers: { 'Content-Type': 'application/json' } },
          )
        : response(getFixture(billingIncreaseFixtures, 'increase_preview'))
    },
  })
  await session.resolveIdentity()
  renderPaidIncrease(session)
  await openTask('Character capacity')
  expect(
    await screen.findByText(
      'Prorated increase after credits: $1.00 for the rest of this monthly period.',
    ),
  ).toBeTruthy()
  await act(async () => {
    await session.queryClient.invalidateQueries({
      predicate: (query) => query.queryKey.includes('increase-preview'),
    })
  })
  expect(await screen.findByText(/Quote is stale. Last received/)).toBeTruthy()
  expect(
    screen.getByText(
      'Prorated increase after credits: $1.00 for the rest of this monthly period.',
    ),
  ).toBeTruthy()
  expect(
    screen
      .getByRole('button', { name: 'Review increase' })
      .hasAttribute('disabled'),
  ).toBe(true)
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Retry quote' }))
  expect(
    (
      await screen.findByRole('button', {
        name: 'Review increase',
      })
    ).hasAttribute('disabled'),
  ).toBe(false)
  expect(previews).toBe(3)
})

it('starts a paid Account from a Plugin billing link on more capacity for that Character', async () => {
  const paid = getFixture(billingFixtures, 'paid_unopened')
  const handle = '6f3b2a10-4c8e-4d2f-9a7b-1e5c3d8f0a44'
  const previews: unknown[] = []
  const fetcher = vi.fn<typeof fetch>((path, init) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/billing/contexts/' + handle)
      return Promise.resolve(
        new Response(
          JSON.stringify({
            context: handle,
            characters: 5,
            interval: 'monthly',
            target_character_id: 'character-alt',
          }),
        ),
      )
    if (path === '/api/billing')
      return Promise.resolve(
        response({
          ...paid,
          body: {
            ...z.record(z.string(), z.unknown()).parse(paid.body),
            capacity: 1,
            interval: 'monthly',
            amount_cents: 100,
          },
        }),
      )
    if (path === '/api/characters')
      return Promise.resolve(response(getFixture(charactersFixtures, 'listed')))
    if (path === '/api/billing/preview')
      return Promise.resolve(
        new Response(
          JSON.stringify({
            characters: 5,
            interval: 'monthly',
            amount_cents: 300,
            currency: 'usd',
            effective: 'after payment confirmation',
          }),
        ),
      )
    if (path === '/api/billing/preview')
      return Promise.resolve(
        new Response(
          JSON.stringify({
            characters: 3,
            interval: 'monthly',
            amount_cents: 200,
            currency: 'usd',
            effective: 'after payment confirmation',
          }),
        ),
      )
    if (path === '/api/billing/increases/preview') {
      if (typeof init?.body !== 'string') throw new Error('Expected JSON body')
      previews.push(JSON.parse(init.body))
      return Promise.resolve(
        response(getFixture(billingIncreaseFixtures, 'increase_preview')),
      )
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
        context={handle}
        purchase={null}
        onContext={() => {}}
        onCheckout={() => {}}
      />
    </QueryClientProvider>,
  )
  expect(await screen.findByLabelText('5 Characters')).toHaveProperty(
    'checked',
    true,
  )
  expect(previews).toContainEqual({ characters: 5 })
  const target = await screen.findByRole('combobox', {
    name: 'Assign a Character when payment confirms',
  })
  await vi.waitFor(() => {
    expect(target).toHaveProperty('value', 'character-alt')
  })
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

it('lets a paid Account preview a named Character reduction', async () => {
  const paid = getFixture(billingFixtures, 'paid_unopened')
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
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
    if (path === '/api/characters')
      return Promise.resolve(response(getFixture(charactersFixtures, 'empty')))
    if (path === '/api/billing/reductions/preview')
      return Promise.resolve(
        response(getFixture(billingReductionFixtures, 'reduction_preview')),
      )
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
  await openTask('Character capacity')
  await userEvent
    .setup()
    .click(screen.getByText('Reduce at renewal', { exact: true }))
  await userEvent
    .setup()
    .click(await screen.findByRole('button', { name: 'Review reduction' }))
  expect(await screen.findByText(/On .*: 1 Character slots/)).toBeTruthy()
})

it('discards a reduction preview when the selected Characters change during the request', async () => {
  const paid = getFixture(billingFixtures, 'paid_unopened')
  let release: (value: Response) => void = () => {
    throw new Error('reduction preview did not start')
  }
  const fetcher = vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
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
    if (path === '/api/characters')
      return Promise.resolve(response(getFixture(charactersFixtures, 'listed')))
    if (path === '/api/billing/reductions/preview')
      return new Promise<Response>((resolve) => {
        release = resolve
      })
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
  await openTask('Character capacity')
  await userEvent
    .setup()
    .click(screen.getByText('Reduce at renewal', { exact: true }))
  const user = userEvent.setup()
  await user.click(
    await screen.findByRole('button', { name: 'Review reduction' }),
  )
  await user.click(screen.getByRole('checkbox', { name: 'Zezima' }))
  await act(async () => {
    release(response(getFixture(billingReductionFixtures, 'reduction_preview')))
    await Promise.resolve()
  })
  expect(
    screen.queryByRole('button', { name: 'Schedule reduction' }),
  ).toBeNull()
  expect(screen.queryByText(/On .*: 1 Character slots/)).toBeNull()
})

it('clears the over-capacity error once the kept Characters fit and schedules the reviewed revision', async () => {
  const paid = getFixture(billingFixtures, 'paid_unopened')
  const scheduled: unknown[] = []
  const fetcher = vi.fn<typeof fetch>((path, init) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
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
    if (path === '/api/characters')
      return Promise.resolve(response(getFixture(charactersFixtures, 'listed')))
    if (path === '/api/billing/reductions/preview')
      return Promise.resolve(
        response(getFixture(billingReductionFixtures, 'reduction_preview')),
      )
    if (path === '/api/billing/reductions') {
      scheduled.push(
        JSON.parse(typeof init?.body === 'string' ? init.body : ''),
      )
      return Promise.resolve(
        response(getFixture(billingReductionFixtures, 'reduction_preview')),
      )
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
  await openTask('Character capacity')
  const user = userEvent.setup()
  await user.click(screen.getByText('Reduce at renewal', { exact: true }))
  await user.click(await screen.findByRole('checkbox', { name: 'Zezima' }))
  await user.click(screen.getByRole('checkbox', { name: 'Unnamed character' }))
  await user.click(screen.getByRole('button', { name: 'Review reduction' }))
  expect(screen.getByText('Choose at most 1 Characters to keep.')).toBeTruthy()
  await user.click(screen.getByRole('checkbox', { name: 'Unnamed character' }))
  expect(screen.queryByText('Choose at most 1 Characters to keep.')).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Review reduction' }))
  await user.click(
    await screen.findByRole('button', { name: 'Schedule reduction' }),
  )
  expect(await screen.findByText('Capacity reduction scheduled.')).toBeTruthy()
  expect(scheduled).toEqual([
    expect.objectContaining({
      characters: 1,
      kept_character_ids: ['character-main'],
      revision: 1,
    }),
  ])
})

function renderGraceState(name: string, onCheckout: (url: string) => void) {
  const fetcher = vi.fn<typeof fetch>((path, init) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/billing')
      return Promise.resolve(response(getFixture(billingGraceFixtures, name)))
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
    if (path === '/api/billing/portal' && init?.method === 'POST')
      return Promise.resolve(
        new Response(
          JSON.stringify({ url: 'https://billing.stripe.com/p/session/test' }),
        ),
      )
    throw new Error('Unexpected request')
  })
  const session = createSession({ fetcher })
  return session.resolveIdentity().then(() => {
    render(
      <QueryClientProvider client={session.queryClient}>
        <Billing
          session={session}
          status="verified"
          context={null}
          purchase={null}
          onContext={() => {}}
          onCheckout={onCheckout}
        />
      </QueryClientProvider>,
    )
    return fetcher
  })
}

it('shows renewal grace with its deadline and a payment-method remedy instead of more capacity', async () => {
  const onCheckout = vi.fn<(url: string) => void>()
  await renderGraceState('grace', onCheckout)
  const notice = await screen.findByRole('region', { name: 'Renewal payment' })
  expect(notice.textContent).toContain('Renewal payment failed')
  expect(notice.textContent).toContain(new Date(1790604800000).toLocaleString())
  expect(
    screen.getByRole('region', { name: 'Current membership' }).textContent,
  ).toContain('3 Characters')
  expect(screen.queryByRole('form', { name: 'Add Character packs' })).toBeNull()
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Update payment method' }))
  await vi.waitFor(() => {
    expect(onCheckout).toHaveBeenCalledWith(
      'https://billing.stripe.com/p/session/test',
    )
  })
})

it('offers only the overdue payment after grace expires, never a second subscription', async () => {
  await renderGraceState('overdue', () => {})
  const notice = await screen.findByRole('region', { name: 'Renewal payment' })
  expect(notice.textContent).toContain('Renewal payment overdue')
  expect(notice.textContent).toContain('Pay the overdue invoice')
  expect(
    screen.getByRole('button', { name: 'Update payment method' }),
  ).toBeTruthy()
  expect(
    screen.queryByRole('form', { name: 'Choose Character capacity' }),
  ).toBeNull()
  expect(
    screen.queryByRole('region', { name: 'Current membership' }),
  ).toBeNull()
})

it('names the Characters a restored plan covers', async () => {
  await renderGraceState('restored', () => {})
  const plan = await screen.findByRole('region', { name: 'Current membership' })
  expect(plan.textContent).toContain(
    'Your overdue payment restored this plan. It covers Grace Alt, Grace Spare.',
  )
  expect(screen.queryByRole('region', { name: 'Renewal payment' })).toBeNull()
})

it('keeps confirmed capacity visible after the increase form unmounts until dismissed', async () => {
  let completed = false
  const paid = getFixture(billingFixtures, 'paid_unopened')
  const session = paidIncreaseSession({
    billing: () =>
      response({
        ...paid,
        body: {
          ...z.record(z.string(), z.unknown()).parse(paid.body),
          capacity: completed ? 5 : 1,
          interval: 'monthly',
          amount_cents: completed ? 300 : 100,
        },
      }),
    increase: () => {
      completed = true
      return Promise.resolve(
        response(getFixture(billingIncreaseFixtures, 'increase_completed')),
      )
    },
  })
  await session.resolveIdentity()
  renderPaidIncrease(session)
  const user = userEvent.setup()
  await user.click(
    await screen.findByText('Character capacity', {
      selector: 'summary strong',
    }),
  )
  await user.click(
    await screen.findByRole('button', { name: 'Review increase' }),
  )
  const previousForm = screen.getByRole('form', { name: 'Add Character packs' })
  expect(completed).toBe(false)
  await user.click(
    await screen.findByRole('button', { name: /Pay .*enable 3 Characters/ }),
  )
  expect(
    await screen.findByRole('dialog', { name: 'You’ve enabled 5 Characters' }),
  ).toBeTruthy()
  expect(previousForm.isConnected).toBe(false)
  await act(async () => {
    await session.queryClient.invalidateQueries()
  })
  expect(
    screen.getByRole('dialog', { name: 'You’ve enabled 5 Characters' }),
  ).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Done' }))
  expect(screen.queryByRole('dialog')).toBeNull()
})

async function openTask(title: string) {
  await userEvent
    .setup()
    .click(await screen.findByText(title, { selector: 'summary strong' }))
}
async function payIncrease() {
  await userEvent
    .setup()
    .click(await screen.findByRole('button', { name: /Pay .*and enable/ }))
}

async function submitIncrease(button: HTMLElement) {
  if (!screen.queryByRole('dialog', { name: 'Review increase' }))
    await userEvent.setup().click(button)
  await payIncrease()
}

it('announces submission, prevents duplicate payments and never confirms a failed increase', async () => {
  let release: (response: Response) => void = () => {
    throw new Error('not submitted')
  }
  let submissions = 0
  const session = paidIncreaseSession({
    increase: () => {
      submissions++
      return new Promise<Response>((resolve) => {
        release = resolve
      })
    },
  })
  await session.resolveIdentity()
  renderPaidIncrease(session)
  await openTask('Character capacity')
  const user = userEvent.setup()
  await user.click(
    await screen.findByRole('button', { name: 'Review increase' }),
  )
  const pay = await screen.findByRole('button', { name: /Pay .*and enable/ })
  await user.dblClick(pay)
  expect(submissions).toBe(1)
  expect(screen.getByText('Submitting your change…').getAttribute('role')).toBe(
    'status',
  )
  expect(pay.hasAttribute('disabled')).toBe(true)
  act(() => {
    release(response(getFixture(billingIncreaseFixtures, 'increase_failed')))
  })
  expect(
    await screen.findByText(
      /Payment failed. Your current Character slots remain available/,
    ),
  ).toBeTruthy()
  expect(screen.queryByRole('dialog')).toBeNull()
})

it('allows review and retries an unavailable recurring price before authorizing an increase', async () => {
  let reads = 0
  const session = paidIncreaseSession({
    recurring: () => {
      reads++
      return reads === 1
        ? response(getFixture(billingIncreaseFixtures, 'increase_expired'))
        : response(getFixture(billingIncreaseFixtures, 'recurring_preview'))
    },
  })
  await session.resolveIdentity()
  renderPaidIncrease(session)
  await openTask('Character capacity')
  const user = userEvent.setup()
  await user.click(
    await screen.findByRole('button', { name: 'Review increase' }),
  )
  expect(
    screen
      .getByRole('button', { name: /Pay .*and enable/ })
      .hasAttribute('disabled'),
  ).toBe(true)
  await user.click(screen.getByRole('button', { name: 'Retry price' }))
  expect(
    await screen.findByText('Recurring charge: $2.00 monthly.'),
  ).toBeTruthy()
  expect(
    screen
      .getByRole('button', { name: /Pay .*and enable/ })
      .hasAttribute('disabled'),
  ).toBe(false)
})

const handoffs = [
  {
    name: 'Checkout',
    path: '/api/billing/checkout',
    status: 'verified',
    summary: getFixture(billingFixtures, 'unopened'),
    body: {
      purchase_id: '9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d',
      url: 'https://checkout.stripe.com/c',
    },
    target: 'https://checkout.stripe.com/c',
    start: async (user: ReturnType<typeof userEvent.setup>) => {
      await user.click(
        await screen.findByRole('button', { name: 'Review purchase' }),
      )
      await user.click(
        screen.getByRole('button', { name: 'Continue to Stripe Checkout' }),
      )
    },
  },
  {
    name: 'signup',
    path: '/api/billing/contexts',
    status: 'anonymous',
    summary: getFixture(billingFixtures, 'unopened'),
    body: {
      context: '6f3b2a10-4c8e-4d2f-9a7b-1e5c3d8f0a44',
      characters: 1,
      interval: 'monthly',
    },
    target: '6f3b2a10-4c8e-4d2f-9a7b-1e5c3d8f0a44',
    start: async (user: ReturnType<typeof userEvent.setup>) => {
      await user.click(
        await screen.findByRole('button', { name: 'Continue to signup' }),
      )
    },
  },
  {
    name: 'portal',
    path: '/api/billing/portal',
    status: 'verified',
    summary: getFixture(billingGraceFixtures, 'grace'),
    body: { url: 'https://billing.stripe.com/p/session/test' },
    target: 'https://billing.stripe.com/p/session/test',
    start: async (user: ReturnType<typeof userEvent.setup>) => {
      await user.click(
        await screen.findByRole('button', { name: 'Update payment method' }),
      )
    },
  },
] as const

for (const handoff of handoffs) {
  for (const retired of [false, true]) {
    it(`${retired ? 'drops' : 'follows'} a ${handoff.name} handoff that resolves ${retired ? 'after its view retires' : 'while its view is live'}`, async () => {
      let release: (value: Response) => void = () => {
        throw new Error(handoff.name + ' request did not start')
      }
      const fetcher = vi.fn<typeof fetch>((path) => {
        if (path === '/api/me')
          return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
        if (path === '/api/auth/csrf')
          return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
        if (path === '/api/billing')
          return Promise.resolve(response(handoff.summary))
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
          return Promise.resolve(
            response(getFixture(charactersFixtures, 'empty')),
          )
        if (path === handoff.path)
          return new Promise<Response>((resolve) => {
            release = resolve
          })
        throw new Error('Unexpected request')
      })
      const session = createSession({ fetcher })
      await session.resolveIdentity()
      const generation = session.getSnapshot().generation
      const redirects: string[] = []
      const page = (
        <Billing
          session={session}
          status={handoff.status}
          context={null}
          purchase={null}
          onContext={(handle) => redirects.push(handle)}
          onCheckout={(url) => redirects.push(url)}
        />
      )
      const view = render(
        <QueryClientProvider client={session.queryClient}>
          {page}
        </QueryClientProvider>,
      )
      await handoff.start(userEvent.setup())
      await vi.waitFor(() => {
        expect(fetcher).toHaveBeenCalledWith(handoff.path, expect.anything())
      })
      if (retired)
        view.rerender(
          <QueryClientProvider client={session.queryClient}>
            <main>History</main>
          </QueryClientProvider>,
        )
      await act(async () => {
        release(new Response(JSON.stringify(handoff.body)))
        await new Promise((resolve) => setTimeout(resolve, 0))
      })
      expect(session.getSnapshot().generation).toBe(generation)
      if (retired) {
        expect(redirects).toEqual([])
        expect(screen.getByRole('main').textContent).toBe('History')
      } else {
        expect(redirects).toEqual([handoff.target])
      }
    })
  }
}
