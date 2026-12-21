import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, expect, it, vi } from 'vitest'
import { createAppRouter } from '../../app/router'
import { SessionProvider } from '../../app/runtime'
import { createSession } from '../../infrastructure/session'
import {
  pendingPluginContext,
  rememberConnection,
} from '../../infrastructure/navigation'
import {
  characterConnectionFixtures,
  getFixture,
  response,
  sessionFixtures,
} from '../../../tests/fixtures'
import type { Fixture } from '../../../tests/fixtures'
import { characterConnectionSchema } from '../../infrastructure/schemas'
import type { CharacterConnection } from '../../infrastructure/schemas'

const handle = 'BwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyAhIiMkJSY'
const read = '/api/character-connections/' + handle
const confirm = read + '/confirm'
const page = '/characters/confirm?connection=' + handle

beforeEach(() => window.localStorage.clear())

// The Account's server, answering the connection routes from the named
// server-produced fixtures (or variants derived from them) in order; the last
// one repeats.
function server(
  identity: 'me' | 'me_anonymous' | 'me_pending',
  answers: Record<string, (string | Fixture)[]>,
) {
  let me = identity
  return vi.fn<typeof fetch>((path) => {
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, me)))
    if (path === '/api/auth/csrf')
      return Promise.resolve(response(getFixture(sessionFixtures, 'csrf')))
    if (path === '/api/auth/login') {
      me = 'me'
      return Promise.resolve(response(getFixture(sessionFixtures, 'login')))
    }
    const queue = typeof path === 'string' ? answers[path] : undefined
    const answer = queue && (queue.length > 1 ? queue.shift() : queue[0])
    if (answer)
      return Promise.resolve(
        response(
          typeof answer === 'string'
            ? getFixture(characterConnectionFixtures, answer)
            : answer,
        ),
      )
    throw new Error('Unexpected request')
  })
}

async function open(path: string, fetcher: typeof fetch) {
  const session = createSession({ fetcher })
  const router = createAppRouter(session, {
    history: createMemoryHistory({ initialEntries: [path] }),
    loadDocument: (destination) => {
      throw new Error('Unexpected document load ' + destination)
    },
  })
  render(
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </SessionProvider>,
  )
  await screen.findByRole('heading', { level: 1 })
  return { router, session }
}

// A recorded connection changed as a later read would show it.
function variant(
  name: string,
  change: (body: CharacterConnection) => CharacterConnection,
): Fixture {
  const recorded = getFixture(characterConnectionFixtures, name)
  return {
    ...recorded,
    body: change(characterConnectionSchema.parse(recorded.body)),
  }
}

// Reads the connection again, as a tab return would, and lets Query publish
// the result (it notifies observers on a later task).
async function refresh(session: ReturnType<typeof createSession>) {
  await act(async () => {
    await session.queryClient.refetchQueries()
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
}

function calls(fetcher: ReturnType<typeof server>, path: string) {
  return fetcher.mock.calls.filter(([called]) => called === path)
}

it('carries the connection through sign-in, previews an Inactive link and confirms it once', async () => {
  const fetcher = server('me_anonymous', {
    [read]: ['pending-inactive'],
    [confirm]: ['confirmed-inactive'],
  })
  const { router } = await open(page, fetcher)
  await screen.findByRole('heading', { name: 'Sign in' })
  expect(router.state.location.search).toEqual({ return_to: page })
  expect(pendingPluginContext()).toBe(page)

  const user = userEvent.setup()
  await user.type(screen.getByLabelText('Email address'), 'ledger@example.com')
  await user.type(screen.getByLabelText('Password', { exact: true }), 'secret')
  await user.click(screen.getByRole('button', { name: 'Sign in' }))
  await screen.findByRole('form', { name: 'Confirm this Character' })
  expect(router.state.location.href).toBe(page)
  const main = screen.getByRole('main')
  expect(main.textContent).toContain('Alt')
  expect(main.textContent).toContain('Free-to-play')
  expect(main.textContent).toContain(
    'stays Inactive: 1 of 1 Character slot is in use',
  )
  expect(calls(fetcher, confirm)).toHaveLength(0)

  const form = screen.getByRole('form', { name: 'Confirm this Character' })
  fireEvent.submit(form)
  fireEvent.submit(form)
  await screen.findByRole('heading', { name: 'Character confirmed' })
  expect(calls(fetcher, confirm)).toHaveLength(1)
  const [, init] = calls(fetcher, confirm)[0] ?? []
  expect(init?.method).toBe('POST')
  expect(init?.body).toBeNull()
  expect(new Headers(init?.headers).get('X-CSRF-Token')).toBeTruthy()
  expect(screen.getByRole('status').textContent).toBe(
    'Alt is linked to your Account and Inactive.',
  )
  expect(main.textContent).toContain('Its trades are still recorded.')
  expect(main.textContent).toContain('Return to RuneLite')
  expect(pendingPluginContext()).toBeNull()
})

it('previews the open slot and reports the assigned Character', async () => {
  const fetcher = server('me', {
    [read]: ['pending-assigned'],
    [confirm]: ['confirmed-assigned'],
  })
  await open(page, fetcher)
  await screen.findByText(/takes an open Character slot/)
  await userEvent
    .setup()
    .click(screen.getByRole('button', { name: 'Confirm Character' }))
  await screen.findByRole('heading', { name: 'Character confirmed' })
  expect(screen.getByRole('status').textContent).toBe(
    'Unnamed character is linked to your Account and active.',
  )
  // The plugin asks again when its window is active; no new login is needed.
  expect(document.body.textContent).toContain('Return to RuneLite')
  expect(document.body.textContent).not.toContain('log in to it again')
})

it('explains an unavailable confirmation and stops resuming it after sign-in', async () => {
  rememberConnection(handle)
  const fetcher = server('me', { [read]: ['unavailable'] })
  await open(page, fetcher)
  await screen.findByRole('heading', { name: 'Confirmation unavailable' })
  expect(screen.getByRole('alert').textContent).toContain(
    'expired or was started for another Account',
  )
  expect(screen.queryByRole('button', { name: 'Confirm Character' })).toBeNull()
  expect(pendingPluginContext()).toBeNull()
})

it('shows a Character linked meanwhile instead of a failed confirmation', async () => {
  const fetcher = server('me', {
    [read]: ['pending-inactive'],
    [confirm]: ['conflict'],
  })
  await open(page, fetcher)
  await userEvent
    .setup()
    .click(await screen.findByRole('button', { name: 'Confirm Character' }))
  await screen.findByRole('heading', { name: 'Character already linked' })
  expect(
    screen
      .getByRole('link', { name: 'View your Characters' })
      .getAttribute('href'),
  ).toBe('/account#characters')
})

it('asks a pending Account to verify before reading the connection', async () => {
  const fetcher = server('me_pending', {})
  await open(page, fetcher)
  await screen.findByRole('heading', { name: 'Verify your email' })
  expect(calls(fetcher, read)).toHaveLength(0)
  expect(pendingPluginContext()).toBe(page)
})

it('offers an explicit free replacement without capacity, previews it, and sends that choice', async () => {
  const fetcher = server('me', {
    [read]: ['pending-inactive'],
    [confirm]: ['confirmed-assigned'],
  })
  await open(page, fetcher)
  const user = userEvent.setup()
  const keep = await screen.findByRole('radio', {
    name: 'Link it as Inactive, and keep Zezima on the free slot',
  })
  expect(keep).toHaveProperty('checked', true)
  expect(screen.getByRole('main').textContent).toContain(
    'stays Inactive: 1 of 1 Character slot is in use',
  )

  await user.click(
    screen.getByRole('radio', { name: 'Replace Zezima on the free slot' }),
  )
  const main = screen.getByRole('main')
  expect(main.textContent).toContain(
    'Zezima becomes Inactive and keeps its link and trade history.',
  )
  expect(main.textContent).toContain('no cooldown')
  expect(calls(fetcher, confirm)).toHaveLength(0)

  await user.click(
    screen.getByRole('button', { name: 'Confirm and replace Zezima' }),
  )
  await screen.findByRole('heading', { name: 'Character confirmed' })
  const [, init] = calls(fetcher, confirm)[0] ?? []
  expect(init?.body).toBe(
    '{"choice":"free_replace","replaces":"character-main"}',
  )
})

it('reads the connection again when the free slot changed before the replacement committed', async () => {
  const fetcher = server('me', {
    [read]: ['pending-inactive'],
    [confirm]: ['free-slot-changed'],
  })
  await open(page, fetcher)
  const user = userEvent.setup()
  await user.click(
    await screen.findByRole('radio', {
      name: 'Replace Zezima on the free slot',
    }),
  )
  const reads = calls(fetcher, read).length

  await user.click(
    screen.getByRole('button', { name: 'Confirm and replace Zezima' }),
  )
  expect((await screen.findByRole('alert')).textContent).toContain(
    'The free slot changed since you reviewed it.',
  )
  expect(calls(fetcher, read).length).toBeGreaterThan(reads)
  expect(
    screen.getByRole('radio', {
      name: 'Link it as Inactive, and keep Zezima on the free slot',
    }),
  ).toHaveProperty('checked', true)
  expect(calls(fetcher, confirm)).toHaveLength(1)
})

it('previews the named purchased slot and sends that exact choice at confirmation', async () => {
  const fetcher = server('me', {
    [read]: ['pending-paid'],
    [confirm]: ['confirmed-paid'],
  })
  await open(page, fetcher)
  await screen.findByRole('form', { name: 'Confirm this Character' })
  const option = screen.getByRole('radio', {
    name: 'Reassign purchased slot 1',
  })
  await userEvent.setup().click(option)
  expect(screen.getByRole('main').textContent).toContain(
    'A 30-day cooldown starts when you confirm and ends about',
  )
  await userEvent.setup().click(
    screen.getByRole('button', {
      name: 'Confirm and reassign purchased slot 1',
    }),
  )
  await screen.findByRole('heading', { name: 'Character confirmed' })
  const [, init] = calls(fetcher, confirm)[0] ?? []
  expect(init?.body).toBe(
    '{"choice":"reassign","slot_id":"paid-slot","replaces":"character-alt"}',
  )
})

// Another Character, Lynx, took the free slot after Zezima was reviewed.
const freeSlotTakenByLynx = variant('pending-inactive', (body) => ({
  ...body,
  free_slot_character: {
    character_id: 'character-lynx',
    display_label: 'Lynx',
  },
}))

it('keeps a free replacement review across a same-holder refresh', async () => {
  const fetcher = server('me', {
    [read]: ['pending-inactive'],
    [confirm]: ['confirmed-assigned'],
  })
  const { session } = await open(page, fetcher)
  const user = userEvent.setup()
  await user.click(
    await screen.findByRole('radio', {
      name: 'Replace Zezima on the free slot',
    }),
  )
  const reads = calls(fetcher, read).length
  await refresh(session)
  expect(calls(fetcher, read).length).toBeGreaterThan(reads)
  expect(
    screen.getByRole('radio', { name: 'Replace Zezima on the free slot' }),
  ).toHaveProperty('checked', true)

  await user.click(
    screen.getByRole('button', { name: 'Confirm and replace Zezima' }),
  )
  await screen.findByRole('heading', { name: 'Character confirmed' })
  const [, init] = calls(fetcher, confirm)[0] ?? []
  expect(init?.body).toBe(
    '{"choice":"free_replace","replaces":"character-main"}',
  )
})

it('does not send a free replacement of a holder the user never reviewed', async () => {
  const fetcher = server('me', {
    [read]: ['pending-inactive', freeSlotTakenByLynx],
    [confirm]: ['confirmed-assigned'],
  })
  const { session } = await open(page, fetcher)
  const user = userEvent.setup()
  await user.click(
    await screen.findByRole('radio', {
      name: 'Replace Zezima on the free slot',
    }),
  )
  await refresh(session)

  const replaceLynx = screen.getByRole('radio', {
    name: 'Replace Lynx on the free slot',
  })
  expect(replaceLynx).toHaveProperty('checked', false)
  expect(
    screen.getByRole('radio', {
      name: 'Link it as Inactive, and keep Lynx on the free slot',
    }),
  ).toHaveProperty('checked', true)
  expect(screen.getByRole('main').textContent).toContain(
    'The slot you reviewed changed. Review the choice again.',
  )
  expect(
    screen.queryByRole('button', { name: 'Confirm and replace Lynx' }),
  ).toBeNull()

  await user.click(replaceLynx)
  expect(screen.getByRole('main').textContent).not.toContain(
    'The slot you reviewed changed.',
  )
  await user.click(
    screen.getByRole('button', { name: 'Confirm and replace Lynx' }),
  )
  await screen.findByRole('heading', { name: 'Character confirmed' })
  expect(calls(fetcher, confirm)).toHaveLength(1)
  const [, init] = calls(fetcher, confirm)[0] ?? []
  expect(init?.body).toBe(
    '{"choice":"free_replace","replaces":"character-lynx"}',
  )
})

it('requires a new free replacement review even if the original holder returns', async () => {
  const fetcher = server('me', {
    [read]: ['pending-inactive', freeSlotTakenByLynx, 'pending-inactive'],
    [confirm]: ['confirmed-assigned'],
  })
  const { session } = await open(page, fetcher)
  const user = userEvent.setup()
  await user.click(
    await screen.findByRole('radio', {
      name: 'Replace Zezima on the free slot',
    }),
  )
  await refresh(session)
  expect(
    screen.getByRole('radio', { name: 'Replace Lynx on the free slot' }),
  ).toHaveProperty('checked', false)
  await refresh(session)
  const replaceZezima = screen.getByRole('radio', {
    name: 'Replace Zezima on the free slot',
  })
  expect(replaceZezima).toHaveProperty('checked', false)
  expect(screen.getByRole('button', { name: 'Confirm Character' })).toBeTruthy()

  await user.click(replaceZezima)
  await user.click(
    screen.getByRole('button', { name: 'Confirm and replace Zezima' }),
  )
  await screen.findByRole('heading', { name: 'Character confirmed' })
  const [, init] = calls(fetcher, confirm)[0] ?? []
  expect(init?.body).toBe(
    '{"choice":"free_replace","replaces":"character-main"}',
  )
})

it('preserves a purchased review for the same holder but requires a new one after the holder changes', async () => {
  const fetcher = server('me', {
    [read]: [
      'pending-paid',
      'pending-paid',
      variant('pending-paid', (body) => ({
        ...body,
        slots: body.slots.map((slot) =>
          slot.slot_id === 'paid-slot'
            ? {
                ...slot,
                character_id: 'character-lynx',
                last_character_id: 'character-lynx',
                holder_label: 'Lynx',
              }
            : slot,
        ),
      })),
      'pending-paid',
    ],
    [confirm]: ['confirmed-paid'],
  })
  const { session } = await open(page, fetcher)
  const user = userEvent.setup()
  await user.click(
    await screen.findByRole('radio', { name: 'Reassign purchased slot 1' }),
  )
  expect(screen.getByRole('main').textContent).toContain('Alt becomes Inactive')
  await refresh(session)
  expect(
    screen.getByRole('radio', { name: 'Reassign purchased slot 1' }),
  ).toHaveProperty('checked', true)
  await refresh(session)

  expect(
    screen.getByRole('radio', { name: 'Reassign purchased slot 1' }),
  ).toHaveProperty('checked', false)
  expect(screen.getByRole('main').textContent).not.toContain(
    'Lynx becomes Inactive',
  )
  expect(screen.getByRole('button', { name: 'Confirm Character' })).toBeTruthy()
  await refresh(session)
  const reassignAlt = screen.getByRole('radio', {
    name: 'Reassign purchased slot 1',
  })
  expect(reassignAlt).toHaveProperty('checked', false)
  expect(screen.getByRole('button', { name: 'Confirm Character' })).toBeTruthy()
  await user.click(reassignAlt)
  await user.click(
    screen.getByRole('button', {
      name: 'Confirm and reassign purchased slot 1',
    }),
  )
  await screen.findByRole('heading', { name: 'Character confirmed' })
  const [, init] = calls(fetcher, confirm)[0] ?? []
  expect(init?.body).toBe(
    '{"choice":"reassign","slot_id":"paid-slot","replaces":"character-alt"}',
  )
})

it('revisits a confirmation after its slot was released and shows it Inactive', async () => {
  const fetcher = server('me', { [read]: ['confirmed-assigned-now-inactive'] })
  await open(page, fetcher)
  await screen.findByRole('heading', { name: 'Character confirmed' })
  expect(screen.getByRole('status').textContent).toBe(
    'Bravo is linked to your Account and Inactive.',
  )
  const main = screen.getByRole('main')
  expect(main.textContent).toContain('Confirmation resultTook a Character slot')
  expect(main.textContent).toContain('Access nowInactive')
  expect(main.textContent).toContain('cannot receive recommendations')
  expect(main.textContent).not.toContain('It can receive recommendations')
  expect(calls(fetcher, confirm)).toHaveLength(0)
})

it('revisits an Inactive confirmation after a later assignment and shows it active', async () => {
  const fetcher = server('me', { [read]: ['confirmed-inactive-now-active'] })
  await open(page, fetcher)
  await screen.findByRole('heading', { name: 'Character confirmed' })
  expect(screen.getByRole('status').textContent).toBe(
    'Alt is linked to your Account and active.',
  )
  const main = screen.getByRole('main')
  expect(main.textContent).toContain('Confirmation resultLinked as Inactive')
  expect(main.textContent).toContain('Access nowActive')
  expect(main.textContent).toContain('It can receive recommendations')
  expect(main.textContent).not.toContain('no Character slot')
})

it('labels the last known access while checking and after a failed check, then updates on Retry', async () => {
  const fetcher = server('me', {
    [read]: ['confirmed-assigned', 'confirmed-assigned-now-inactive'],
  })
  let finishRefresh: (value: Response) => void = () => {
    throw new Error('Refresh was not started')
  }
  const refreshResponse = new Promise<Response>((resolve) => {
    finishRefresh = resolve
  })
  let reads = 0
  const { session } = await open(page, (path, init) => {
    if (path === read && ++reads === 2) return refreshResponse
    return fetcher(path, init)
  })
  await screen.findByText(/It can receive recommendations/)
  const main = screen.getByRole('main')
  const checkedAt = main.querySelector('time')?.dateTime
  expect(checkedAt).toBeTruthy()
  const refresh = session.queryClient.refetchQueries({
    queryKey: ['personal'],
    type: 'active',
  })
  await screen.findByText('Checking current access…')
  expect(main.textContent).toContain('Last known accessActive')
  expect(main.textContent).not.toContain('and active.')
  expect(main.textContent).not.toContain('It can receive recommendations')
  finishRefresh(
    response({
      status: 403,
      body: { code: 'forbidden', detail: 'Not allowed.' },
    }),
  )
  await refresh
  const alert = await screen.findByRole('alert')
  expect(alert.textContent).toContain('Character access could not be refreshed')
  expect(main.querySelector('time')?.dateTime).toBe(checkedAt)
  expect(main.textContent).toContain('Last known accessActive')
  await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
  await screen.findByText(/cannot receive recommendations/)
  expect(main.textContent).toContain('Access nowInactive')
  expect(main.querySelector('time')?.dateTime).not.toBe(checkedAt)
  expect(main.textContent).toContain('Confirmation resultTook a Character slot')
  expect(screen.queryByRole('alert')).toBeNull()
})
