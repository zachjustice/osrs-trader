import { QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { z } from 'zod'
import { History } from './History'
import { createSession } from '../../infrastructure/session'
import type { Session } from '../../infrastructure/session'
import { historySchema } from '../../infrastructure/schemas'
import {
  getFixture,
  characterAssignmentFixtures,
  charactersFixtures,
  historySnapshotFixtures,
  response,
  sessionFixtures,
} from '../../../tests/fixtures'
import type { Fixture } from '../../../tests/fixtures'

const zone = Intl.DateTimeFormat().resolvedOptions().timeZone
const zoneParam =
  zone && zone !== 'UTC'
    ? 'tz=' + encodeURIComponent(zone).replaceAll('%20', '+') + '&'
    : ''
const base =
  '/api/characters/character-main/history?range=7d&' + zoneParam + 'sort='
function cursorOf(name: string) {
  return z
    .object({ next_cursor: z.string() })
    .parse(getFixture(historySnapshotFixtures, name).body).next_cursor
}
const pageTwo = (view: string, first: string) =>
  base + view + '&cursor=' + encodeURIComponent(cursorOf(first))
const routes: Record<string, string> = {
  [base + 'completed_at&direction=desc']: 'history',
  [pageTwo('completed_at&direction=desc', 'history')]: 'history_page_two',
  [base + 'profit&direction=desc']: 'history_profit_desc',
  [pageTwo('profit&direction=desc', 'history_profit_desc')]:
    'history_profit_desc_page_two',
  [base + 'profit&direction=asc']: 'history_profit_asc',
  [base + 'item_name&direction=asc']: 'history_item_name_asc',
}

function setup(
  overrides: Record<string, string> = {},
  changeFixture: (name: string, fixture: Fixture) => Fixture = (_, fixture) =>
    fixture,
  characterFixture: string | (() => Fixture) = 'listed',
) {
  const fixtures = { ...routes, ...overrides }
  const fetcher = vi.fn<typeof fetch>((input) => {
    const path = typeof input === 'string' ? input : ''
    if (path === '/api/me')
      return Promise.resolve(response(getFixture(sessionFixtures, 'me')))
    if (path === '/api/characters')
      return Promise.resolve(
        response(
          typeof characterFixture === 'string'
            ? getFixture(charactersFixtures, characterFixture)
            : characterFixture(),
        ),
      )
    const character = path.includes('/character-alt/')
      ? 'character-alt'
      : 'character-main'
    const name = fixtures[path.replace('/character-alt/', '/character-main/')]
    if (!name) throw new Error('Unexpected request ' + path)
    const recorded = changeFixture(
      name,
      getFixture(historySnapshotFixtures, name),
    )
    return Promise.resolve(
      response({
        ...recorded,
        body:
          recorded.status === 200
            ? {
                ...z.record(z.string(), z.unknown()).parse(recorded.body),
                character_id: character,
              }
            : recorded.body,
      }),
    )
  })
  const session = createSession({ fetcher })
  return { session, fetcher, fixtures }
}

it('keeps the empty History view when the Account has no Character yet', async () => {
  const { session, fetcher } = setup({}, (_, fixture) => fixture, 'empty')
  await session.resolveIdentity()
  show(session)
  expect(await screen.findByText('Your first Flip starts here')).toBeTruthy()
  expect(
    fetcher.mock.calls.some(
      ([path]) => typeof path === 'string' && path.includes('/history?'),
    ),
  ).toBe(false)
})

it('selects one linked Character, including an inactive Character, at a time', async () => {
  const { session, fetcher } = setup()
  await session.resolveIdentity()
  const user = userEvent.setup()
  show(session)

  const selector = await screen.findByLabelText('Character')
  if (!(selector instanceof HTMLSelectElement))
    throw new Error('Character selector is not a select')
  expect(selector.value).toBe('character-main')
  expect(
    within(selector).getByRole('option', {
      name: /Unnamed character.*Inactive/,
    }),
  ).toBeTruthy()

  await user.click(screen.getByRole('tab', { name: 'Flips' }))
  await user.click(await screen.findByRole('button', { name: /^Profit/ }))
  await screen.findByText('Sorted by Profit, descending')
  await user.selectOptions(selector, 'character-alt')
  expect(selector.value).toBe('character-alt')
  expect(
    screen.getByRole('tab', { name: 'Overview' }).getAttribute('aria-selected'),
  ).toBe('true')
  expect(screen.queryByRole('table', { name: /Completed Flips/ })).toBeNull()
  expect(fetcher).toHaveBeenCalledWith(
    base.replace('/character-main/', '/character-alt/') +
      'completed_at&direction=desc',
    expect.anything(),
  )
})

it('stays on the shown Character when the Primary Character changes', async () => {
  const listed = getFixture(charactersFixtures, 'listed')
  const swapped = {
    ...listed,
    body: {
      ...z.record(z.string(), z.unknown()).parse(listed.body),
      characters: z
        .array(z.record(z.string(), z.unknown()))
        .parse(z.record(z.string(), z.unknown()).parse(listed.body).characters)
        .map((character) => ({
          ...character,
          is_primary: character.character_id === 'character-alt',
        })),
    },
  }
  let listing = listed
  const { session } = setup(
    {},
    (_, fixture) => fixture,
    () => listing,
  )
  await session.resolveIdentity()
  show(session)
  const selector = await screen.findByLabelText('Character')
  if (!(selector instanceof HTMLSelectElement))
    throw new Error('Character selector is not a select')
  await screen.findByText(/completed Flip/)
  expect(selector.value).toBe('character-main')

  listing = swapped
  await act(() =>
    session.queryClient.invalidateQueries({
      queryKey: session.charactersOptions().queryKey,
    }),
  )
  await act(async () => {})
  expect(selector.value).toBe('character-main')
})
it('retries the Character lookup when it fails', async () => {
  let failing = true
  const listed = getFixture(charactersFixtures, 'listed')
  const { session, fetcher } = setup(
    {},
    (_, fixture) => fixture,
    () =>
      failing
        ? {
            status: 403,
            body: { code: 'forbidden', detail: 'No.' },
          }
        : listed,
  )
  await session.resolveIdentity()
  const user = userEvent.setup()
  show(session)
  const alert = await screen.findByRole('alert')
  expect(alert.textContent).toMatch(/Couldn’t load Analytics/)
  const lookups = () =>
    fetcher.mock.calls.filter(([path]) => path === '/api/characters').length
  const before = lookups()

  failing = false
  await user.click(within(alert).getByRole('button', { name: 'Retry' }))
  await screen.findByText(/completed Flip/)
  expect(lookups()).toBe(before + 1)
  expect(screen.queryByRole('alert')).toBeNull()
})

it('does not show the previous Character’s totals while the next Character loads', async () => {
  const { fetcher } = setup()
  const proxied = vi.fn<typeof fetch>((input, init) =>
    typeof input === 'string' && input.includes('/character-alt/history')
      ? new Promise<Response>(() => {})
      : fetcher(input, init),
  )
  const hanging = createSession({ fetcher: proxied })
  await hanging.resolveIdentity()
  const user = userEvent.setup()
  show(hanging)
  const selector = await screen.findByLabelText('Character')
  await screen.findByText(/completed Flip/)

  await user.selectOptions(selector, 'character-alt')
  expect(await screen.findByText('Loading Analytics…')).toBeTruthy()
  expect(screen.queryByText(/completed Flip/)).toBeNull()
})

function withCharacters(
  change: (characters: Record<string, unknown>[]) => Record<string, unknown>[],
): Fixture {
  const listed = getFixture(charactersFixtures, 'listed')
  const body = z.record(z.string(), z.unknown()).parse(listed.body)
  return {
    ...listed,
    body: {
      ...body,
      characters: change(
        z.array(z.record(z.string(), z.unknown())).parse(body.characters),
      ),
    },
  }
}

it('retires the investigation and earlier results when the Character is no longer found', async () => {
  let lost = false
  const { fetcher } = setup({}, (_, fixture) =>
    lost ? getFixture(characterAssignmentFixtures, 'not-found') : fixture,
  )
  let release = () => {}
  const released = new Promise<void>((resolve) => {
    release = resolve
  })
  // After the loss the fresh investigation's read waits, exposing anything
  // cached from before it.
  const proxied = vi.fn<typeof fetch>((input, init) =>
    lost && input === base + 'completed_at&direction=desc'
      ? released.then(() => fetcher(input, init))
      : fetcher(input, init),
  )
  const session = createSession({ fetcher: proxied })
  const { user, view } = await openFlips(session)
  await user.click(screen.getByRole('button', { name: /^Profit/ }))
  await screen.findByText('Sorted by Profit, descending')

  lost = true
  await user.click(screen.getByRole('button', { name: 'Refresh' }))
  expect(await screen.findByText('Your first Flip starts here')).toBeTruthy()
  expect(
    screen.getByRole('tab', { name: 'Overview' }).getAttribute('aria-selected'),
  ).toBe('true')
  expect(screen.queryByText(/completed Flip/)).toBeNull()
  expect(screen.queryByText(/Couldn’t refresh/)).toBeNull()

  release()
  expect(await screen.findByText('Your first Flip starts here')).toBeTruthy()
  expect(screen.queryByText(/completed Flip/)).toBeNull()
  expect(screen.queryByText(/Couldn’t refresh/)).toBeNull()
  expect(screen.queryByRole('table', { name: /Completed Flips/ })).toBeNull()
  view.unmount()
  show(session)
  expect(
    screen.getByRole('tab', { name: 'Overview' }).getAttribute('aria-selected'),
  ).toBe('true')
  expect(screen.queryByText(/completed Flip/)).toBeNull()
})

it('recovers a retired Character after navigation and retires it again on a second loss', async () => {
  let lost = false
  const { fetcher } = setup({}, (_, fixture) =>
    lost ? getFixture(characterAssignmentFixtures, 'not-found') : fixture,
  )
  const session = createSession({ fetcher })
  await session.resolveIdentity()
  const user = userEvent.setup()
  let view = show(session)
  await screen.findByText(/completed Flip/)

  lost = true
  await user.click(screen.getByRole('button', { name: 'Refresh' }))
  expect(await screen.findByText('Your first Flip starts here')).toBeTruthy()

  lost = false
  await user.click(screen.getByRole('button', { name: 'Refresh' }))
  expect(await screen.findByText(/completed Flip/)).toBeTruthy()

  view.unmount()
  view = show(session)
  expect(await screen.findByText(/completed Flip/)).toBeTruthy()
  await screen.findByRole('button', { name: 'Refresh' })

  lost = true
  await user.click(screen.getByRole('button', { name: 'Refresh' }))
  expect(await screen.findByText('Your first Flip starts here')).toBeTruthy()
  expect(screen.queryByText(/completed Flip/)).toBeNull()
  view.unmount()
})

it('keeps a missing Character’s selections off the Primary it falls back to', async () => {
  let listing = getFixture(charactersFixtures, 'listed')
  const { session, fetcher } = setup(
    {},
    (_, fixture) => fixture,
    () => listing,
  )
  const { user, view } = await openFlips(session)
  await user.click(screen.getByRole('button', { name: /^Profit/ }))
  await screen.findByText('Sorted by Profit, descending')

  listing = withCharacters((characters) =>
    characters
      .filter((character) => character.character_id !== 'character-main')
      .map((character) => ({ ...character, is_primary: true })),
  )
  await act(() =>
    session.queryClient.invalidateQueries({
      queryKey: session.charactersOptions().queryKey,
    }),
  )
  await waitFor(() => {
    expect(screen.queryByRole('option', { name: /Zezima/ })).toBeNull()
  })
  const selector = screen.getByLabelText('Character')
  if (!(selector instanceof HTMLSelectElement))
    throw new Error('Character selector is not a select')
  expect(selector.value).toBe('character-alt')
  expect(
    screen.getByRole('tab', { name: 'Overview' }).getAttribute('aria-selected'),
  ).toBe('true')
  const altReads = fetcher.mock.calls
    .map(([path]) => (typeof path === 'string' ? path : ''))
    .filter((path) => path.includes('/character-alt/'))
  expect(altReads).toContain(
    base.replace('/character-main/', '/character-alt/') +
      'completed_at&direction=desc',
  )
  await waitFor(() => {
    expect(
      session.queryClient.getQueryCache().findAll({
        queryKey: [
          'personal',
          session.getSnapshot().generation,
          'history',
          'character-main',
        ],
      }),
    ).toHaveLength(0)
  })
  view.unmount()
  show(session)
  expect(
    screen.getByRole('tab', { name: 'Overview' }).getAttribute('aria-selected'),
  ).toBe('true')
  listing = getFixture(charactersFixtures, 'listed')
  await act(() =>
    session.queryClient.invalidateQueries({
      queryKey: session.charactersOptions().queryKey,
    }),
  )
  const selectorAfterRelink = await screen.findByLabelText('Character')
  await user.selectOptions(selectorAfterRelink, 'character-main')
  expect(screen.queryByText('Sorted by Profit, descending')).toBeNull()
  await screen.findByText(/completed Flip/)
  expect(
    fetcher.mock.calls.filter(
      ([path]) => path === base + 'completed_at&direction=desc',
    ).length,
  ).toBeGreaterThan(0)
})

it('retires a Character when Load more returns not_found', async () => {
  let lostPage = false
  const { session } = setup({}, (name, fixture) =>
    lostPage && name === 'history_page_two'
      ? getFixture(characterAssignmentFixtures, 'not-found')
      : fixture,
  )
  const { user, view } = await openFlips(session)
  lostPage = true
  await user.click(screen.getByRole('button', { name: 'Load more Flips' }))
  expect(await screen.findByText('Your first Flip starts here')).toBeTruthy()
  expect(screen.queryByText(/completed Flip/)).toBeNull()
  expect(screen.queryByRole('table', { name: /Completed Flips/ })).toBeNull()
  await waitFor(() => {
    expect(
      session.queryClient
        .getQueryCache()
        .findAll({
          queryKey: [
            'personal',
            session.getSnapshot().generation,
            'history',
            'character-main',
          ],
        })
        .every((query) => query.state.data === undefined),
    ).toBe(true)
  })
  view.unmount()
  show(session)
  expect(
    screen.getByRole('tab', { name: 'Overview' }).getAttribute('aria-selected'),
  ).toBe('true')
  expect(screen.queryByRole('table', { name: /Completed Flips/ })).toBeNull()
})

it('keeps the same selection’s results, marked stale, after a temporary refresh failure', async () => {
  const { fetcher } = setup()
  let down = false
  const proxied = vi.fn<typeof fetch>((input, init) =>
    down && typeof input === 'string' && input.includes('/history?')
      ? Promise.reject(new TypeError('Failed to fetch'))
      : fetcher(input, init),
  )
  const flaky = createSession({ fetcher: proxied })
  await flaky.resolveIdentity()
  const user = userEvent.setup()
  show(flaky)
  await screen.findByText(/completed Flip/)

  down = true
  await user.click(screen.getByRole('button', { name: 'Refresh' }))
  expect(
    await screen.findByText(/Couldn’t refresh/, undefined, { timeout: 5000 }),
  ).toBeTruthy()
  expect(screen.getByText(/completed Flip/)).toBeTruthy()
  expect(screen.queryByText('Your first Flip starts here')).toBeNull()
})

// The same rolling seven days read again after midnight: every day moves
// one later and the oldest drops out.
function rollOver(fixture: Fixture): Fixture {
  const body = historySchema.parse(fixture.body)
  const last = body.buckets.at(-1)
  if (!last) throw new Error('History fixture has no buckets')
  const day = last.end_ms - last.start_ms
  return {
    ...fixture,
    body: {
      ...body,
      start_ms: (body.start_ms ?? 0) + day,
      end_ms: body.end_ms + day,
      buckets: [
        ...body.buckets.slice(1),
        {
          start_ms: last.end_ms,
          end_ms: last.end_ms + day,
          profit: 0,
          cumulative_profit: last.cumulative_profit,
        },
      ],
    },
  }
}

it('keeps the chart on the chosen day across a refresh after midnight', async () => {
  let rolled = false
  const { session } = setup({}, (name, fixture) =>
    rolled && name === 'history' ? rollOver(fixture) : fixture,
  )
  await session.resolveIdentity()
  const user = userEvent.setup()
  show(session)
  const chart = await screen.findByRole('slider', { name: 'Cumulative profit' })
  const latest = chart.getAttribute('aria-valuenow')
  chart.focus()
  await user.keyboard('{Home}{ArrowRight}{ArrowRight}')
  expect(chart.getAttribute('aria-valuenow')).toBe('2')
  const chosen = chart.getAttribute('aria-valuetext')

  rolled = true
  await user.click(screen.getByRole('button', { name: 'Refresh' }))
  await waitFor(() => {
    expect(chart.getAttribute('aria-valuenow')).toBe('1')
  })
  expect(chart.getAttribute('aria-valuetext')).toBe(chosen)

  // The opening point is the old range's start, which the new read lacks.
  chart.focus()
  await user.keyboard('{Home}')
  rolled = false
  await user.click(screen.getByRole('button', { name: 'Refresh' }))
  expect(
    await screen.findByText(/date you selected is no longer in this chart/),
  ).toBeTruthy()
  expect(chart.getAttribute('aria-valuenow')).toBe(latest)
})

function show(session: Session) {
  return render(
    <QueryClientProvider client={session.queryClient}>
      <History key={session.getSnapshot().generation} session={session} />
    </QueryClientProvider>,
  )
}
const table = () => screen.getByRole('table', { name: /Completed Flips/ })
const bodyRows = () =>
  within(table())
    .getAllByRole('row')
    .slice(1)
    .filter((row) => within(row).queryByRole('rowheader'))
function bodyRow(index: number) {
  const row = bodyRows()[index]
  if (!row) throw new Error('Missing Flip row ' + index)
  return row
}
const pageReads = (fetcher: ReturnType<typeof setup>['fetcher']) =>
  fetcher.mock.calls.filter(
    ([path]) => typeof path === 'string' && path.includes('cursor='),
  ).length
async function openFlips(session: Session) {
  await session.resolveIdentity()
  const user = userEvent.setup()
  const view = show(session)
  await user.click(await screen.findByRole('tab', { name: 'Flips' }))
  await screen.findByRole('columnheader', { name: /Completed/ })
  return { user, view }
}

it('sorts the whole selection from headings and mobile controls without changing totals', async () => {
  const { session, fetcher } = setup()
  const { user } = await openFlips(session)
  const heading = screen.getByRole('heading', { name: '22 completed Flips' })
  expect(
    screen
      .getByRole('columnheader', { name: /Completed/ })
      .getAttribute('aria-sort'),
  ).toBe('descending')
  expect(within(bodyRow(0)).getByRole('rowheader')?.textContent).toContain(
    'Vial',
  )

  const profit = screen.getByRole('button', { name: /^Profit/ })
  await user.click(profit)
  expect(fetcher).toHaveBeenCalledWith(
    base + 'profit&direction=desc',
    expect.anything(),
  )
  await screen.findByText('Sorted by Profit, descending')
  expect(
    screen
      .getByRole('columnheader', { name: /Profit/ })
      .getAttribute('aria-sort'),
  ).toBe('descending')
  expect(
    screen
      .getByRole('columnheader', { name: /Completed/ })
      .hasAttribute('aria-sort'),
  ).toBe(false)
  expect(document.activeElement).toBe(profit)
  expect(heading?.textContent).toContain('22 completed Flips')
  expect(bodyRows()[1]?.textContent).toContain('+84 gp')

  await user.click(profit)
  await screen.findByText('Sorted by Profit, ascending')
  expect(bodyRows()[0]?.textContent).toContain('-33 gp')
  expect(table().querySelector('caption')?.textContent).toMatch(
    /sorted by Profit, ascending/,
  )
  expect(screen.getByText(/Profit after tax/).textContent).toContain('+779 gp')

  await user.selectOptions(screen.getByLabelText('Sort by'), 'Item')
  await screen.findByText('Sorted by Item, ascending')
  expect(
    within(screen.getByLabelText('Order')).getByRole('option', {
      name: 'A to Z',
      selected: true,
    }),
  ).toBeTruthy()
  expect(fetcher).toHaveBeenCalledWith(
    base + 'item_name&direction=asc',
    expect.anything(),
  )
  await user.selectOptions(screen.getByLabelText('Sort by'), 'Profit')
  await user.selectOptions(screen.getByLabelText('Order'), 'Lowest first')
  await screen.findByText('Sorted by Profit, ascending')
})

it('expands one Flip at a time with exact partial and unknown-time evidence', async () => {
  const { session } = setup()
  const { user } = await openFlips(session)
  const vial = screen.getByRole('button', { name: /^Details for Vial/ })
  expect(vial.getAttribute('aria-expanded')).toBe('false')
  await user.click(vial)
  expect(vial.getAttribute('aria-expanded')).toBe('true')
  const detail = document.getElementById(
    vial.getAttribute('aria-controls') ?? '',
  )
  if (!detail) throw new Error('Expanded Flip has no details')
  expect(detail?.textContent).toContain(
    'Buy costs are known for 3 of 4 items sold. These figures cover only those 3 items.',
  )
  const terms = Object.fromEntries(
    within(detail)
      .getAllByRole('term')
      .map((term) => [
        term.textContent,
        term.nextElementSibling?.textContent ?? '',
      ]),
  )
  expect(terms).toEqual({
    'Buy cost': '399 gp',
    'Sale total': '900 gp',
    'GE tax': '−18 gp',
    'Received after tax': '882 gp',
    'Buy price / item': '133 gp',
    'Sell price / item': '300 gp',
    'Time held': '6 days 23 hours to 7 days 23 hours',
    'Profit after tax': '+483 gp',
  })
  const lots = within(detail).getByRole('list', { name: '2 Matched lots' })
  expect(within(lots).getAllByRole('listitem')[0]?.textContent).toContain(
    'Buy cost 199 gp · Profit +389 gp',
  )
  expect(within(detail).queryByRole('heading')).toBeNull()
  expect(screen.queryByRole('combobox', { name: /outcome/i })).toBeNull()

  const coal = within(bodyRow(1)).getByRole('button', {
    name: /^Details for Coal/,
  })
  await user.click(coal)
  expect(vial.getAttribute('aria-expanded')).toBe('false')
  expect(coal.getAttribute('aria-expanded')).toBe('true')
  expect(screen.queryByText(/Buy costs are known/)).toBeNull()
  expect(screen.getByText('Time held').nextElementSibling?.textContent).toBe(
    '9 days 23 hours',
  )
})

it('reports unknown holding time for missing or reversed buy completion', async () => {
  const { session } = setup({}, (name, fixture) => {
    if (name !== 'history') return fixture
    const snapshot = historySchema.parse(fixture.body)
    const vial = snapshot.flips[0]
    const first = vial?.lots[0]
    const second = vial?.lots[1]
    if (!vial || !first || !second) throw new Error('Expected Vial lots')
    first.buy_completed_at_ms = null
    second.buy_completed_at_ms = vial.completed_at_ms + 1
    return { ...fixture, body: snapshot }
  })
  const { user } = await openFlips(session)
  await user.click(screen.getByRole('button', { name: /^Details for Vial/ }))
  expect(screen.getByText('Time held').nextElementSibling?.textContent).toBe(
    'Unknown — holding time unavailable',
  )
})

it('restores tab, order, loaded pages and the expanded Flip after leaving History', async () => {
  const { session, fetcher } = setup()
  const { user, view } = await openFlips(session)
  await user.click(screen.getByRole('button', { name: /^Profit/ }))
  await screen.findByText('Sorted by Profit, descending')
  await user.click(screen.getByRole('button', { name: 'Load more Flips' }))
  await screen.findByText('Showing 22 of 22')
  const loaded = within(bodyRow(20)).getByRole('button')
  expect(document.activeElement).toBe(loaded)
  await user.click(loaded)
  view.unmount()

  const pages = pageReads(fetcher)
  show(session)
  expect(
    screen.getByRole('tab', { name: 'Flips' }).getAttribute('aria-selected'),
  ).toBe('true')
  expect(
    screen
      .getByRole('columnheader', { name: /Profit/ })
      .getAttribute('aria-sort'),
  ).toBe('descending')
  expect(bodyRows()).toHaveLength(22)
  const restored = within(bodyRow(20)).getByRole('button')
  expect(restored.getAttribute('aria-expanded')).toBe('true')
  expect(document.activeElement).toBe(restored)
  expect(pageReads(fetcher)).toBe(pages)
})

it('restarts from the first page when an upload invalidates the loaded pages', async () => {
  const { session, fixtures } = setup()
  const { user } = await openFlips(session)
  fixtures[pageTwo('completed_at&direction=desc', 'history')] =
    'snapshot_invalidated'
  fixtures[base + 'completed_at&direction=desc'] = 'history_after_upload'
  await user.click(screen.getByRole('button', { name: 'Load more Flips' }))
  await screen.findByRole('heading', { name: '23 completed Flips' })
  expect(bodyRows()).toHaveLength(20)
  expect(screen.queryByRole('alert')).toBeNull()
})

it('discards the investigation and rows when the Account changes', async () => {
  const { session } = setup()
  const { user, view } = await openFlips(session)
  await user.click(screen.getByRole('button', { name: /^Profit/ }))
  await screen.findByText('Sorted by Profit, descending')
  await user.click(screen.getByRole('button', { name: /^Details for Vial/ }))
  view.unmount()
  act(() => session.retire())
  expect(session.queryClient.getQueryCache().getAll()).toHaveLength(0)
  await session.resolveIdentity()
  show(session)
  expect(
    screen.getByRole('tab', { name: 'Overview' }).getAttribute('aria-selected'),
  ).toBe('true')
  expect(screen.queryByRole('table', { name: /Completed Flips/ })).toBeNull()
  await user.click(await screen.findByRole('tab', { name: 'Flips' }))
  await screen.findByRole('columnheader', { name: /Completed/ })
  expect(
    screen
      .getByRole('columnheader', { name: /Completed/ })
      .getAttribute('aria-sort'),
  ).toBe('descending')
  expect(
    screen
      .getByRole('button', { name: /^Details for Vial/ })
      .getAttribute('aria-expanded'),
  ).toBe('false')
})

it('moves focus only for the Load more that appended rows', async () => {
  // A rejected cursor that does not restart the read stays beside Load more.
  const { session, fixtures } = setup({}, (name, fixture) =>
    name === 'cursor_mismatch'
      ? {
          ...fixture,
          body: {
            ...z.record(z.string(), z.unknown()).parse(fixture.body),
            code: 'invalid_cursor',
          },
        }
      : fixture,
  )
  const { user } = await openFlips(session)
  const profit = screen.getByRole('button', { name: /^Profit/ })
  await user.click(profit)
  await screen.findByText('Sorted by Profit, descending')
  await user.click(screen.getByRole('button', { name: 'Load more Flips' }))
  await screen.findByText('Showing 22 of 22')
  expect(document.activeElement).toBe(within(bodyRow(20)).getByRole('button'))

  const completed = screen.getByRole('button', { name: /^Completed/ })
  await user.click(completed)
  await screen.findByText('Sorted by Completed, descending')
  fixtures[pageTwo('completed_at&direction=desc', 'history')] =
    'cursor_mismatch'
  await user.click(screen.getByRole('button', { name: 'Load more Flips' }))
  await screen.findByRole('alert')
  // The cached Profit pages mount a row where the failed append would have.
  await user.click(profit)
  await screen.findByText('Showing 22 of 22')
  expect(document.activeElement).toBe(profit)
})

it('drops the focus of a Load more retired by a new order', async () => {
  const { session, fetcher } = setup()
  const { user } = await openFlips(session)
  const profit = screen.getByRole('button', { name: /^Profit/ })
  await user.click(profit)
  await screen.findByText('Sorted by Profit, descending')
  await user.click(screen.getByRole('button', { name: 'Load more Flips' }))
  await screen.findByText('Showing 22 of 22')
  const completed = screen.getByRole('button', { name: /^Completed/ })
  await user.click(completed)
  await screen.findByText('Sorted by Completed, descending')

  let release = () => {}
  const held = new Promise<void>((resolve) => {
    release = resolve
  })
  const original = fetcher.getMockImplementation()
  fetcher.mockImplementation(async (input, init) => {
    if (typeof input === 'string' && input.includes('cursor=')) await held
    if (!original) throw new Error('Missing fetcher')
    return original(input, init)
  })
  await user.click(screen.getByRole('button', { name: 'Load more Flips' }))
  await user.click(profit)
  await screen.findByText('Showing 22 of 22')
  expect(document.activeElement).toBe(profit)
  await act(async () => {
    release()
    await held
  })
  await user.click(completed)
  await screen.findByText('Sorted by Completed, descending')
  expect(document.activeElement).toBe(completed)
})
