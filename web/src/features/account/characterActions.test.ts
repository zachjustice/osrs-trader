import { afterEach, expect, it, vi } from 'vitest'
import { characterActions } from './characterActions'
import { charactersSchema } from '../../infrastructure/schemas'
import {
  characterConnectionFixtures,
  charactersFixtures,
  getFixture,
} from '../../../tests/fixtures'
import { characterConnectionSchema } from '../../infrastructure/schemas'

// The server-produced list: Zezima is the active Primary on the free slot and
// an unnamed Character is Inactive with no capacity.
const listed = charactersSchema.parse(
  getFixture(charactersFixtures, 'listed').body,
)
const [main, alt] = listed.characters
if (!main || !alt) throw new Error('Expected two Characters.')

afterEach(() => vi.unstubAllEnvs())

function kinds(actions: ReturnType<typeof characterActions>) {
  return actions.map((action) => action.kind)
}

it('previews releasing the active Primary character without moving the Primary', () => {
  const actions = characterActions(listed.characters, main)
  expect(kinds(actions)).toEqual(['release'])
  const [release] = actions
  expect(release?.label).toBe('Release Zezima')
  expect(release?.effect).toContain('Zezima becomes Inactive')
  expect(release?.effect).toContain('link and trade history stay')
  expect(release?.effect).toContain('its free slot opens')
  expect(release?.effect).toContain('will not assign it again')
  expect(release?.effect).toContain('Zezima stays your Primary character.')
})

it('previews a free replacement naming the Character it makes Inactive, with no cooldown', () => {
  const actions = characterActions(listed.characters, alt)
  expect(kinds(actions)).toEqual(['free_replace', 'primary'])
  const [replace, primary] = actions
  expect(replace?.label).toBe('Replace Zezima with Unnamed character')
  expect(replace?.effect).toBe(
    'Unnamed character takes the free Character slot and can receive recommendations. ' +
      'Zezima becomes Inactive and keeps its link and trade history. ' +
      'The free slot has no cooldown, so you can switch back at any time.',
  )
  expect(primary?.effect).toContain('Zezima stops being Primary.')
  expect(primary?.effect).toContain('No Character slot changes')
  expect(primary?.effect).toContain(
    'Analytics you already have open keeps the Character it shows',
  )
})

it('says making an Inactive Character Primary does not assign it, and how to get access', () => {
  const primary = characterActions(listed.characters, alt).find(
    (action) => action.kind === 'primary',
  )
  expect(primary?.effect).toContain(
    'Unnamed character stays Inactive: being Primary does not assign it a Character slot.',
  )
  expect(primary?.effect).toContain(
    'To receive recommendations, give it a Character slot.',
  )
  expect(primary?.done).toContain('still Inactive')

  const active = {
    ...alt,
    access: 'active' as const,
    slot_kind: 'purchased' as const,
  }
  const activePrimary = characterActions([main, active], active).find(
    (action) => action.kind === 'primary',
  )
  expect(activePrimary?.effect).not.toContain('Inactive')
  expect(activePrimary?.done).toBe(
    'Unnamed character is your Primary character.',
  )
})

it('offers an open slot to a released Character, and a free replacement only while another Character holds the free slot', () => {
  const released = { ...main, access: 'unassigned' as const, slot_kind: null }
  const purchased = {
    ...alt,
    access: 'active' as const,
    slot_kind: 'purchased' as const,
  }
  const onlyOpen = characterActions([released, purchased], released)
  expect(kinds(onlyOpen)).toEqual(['assign'])
  expect(onlyOpen[0]?.effect).toBe(
    'Zezima takes an open Character slot and can receive recommendations. Your other Characters keep their slots.',
  )

  const freeHolder = {
    ...alt,
    access: 'active' as const,
    slot_kind: 'free' as const,
  }
  expect(kinds(characterActions([released, freeHolder], released))).toEqual([
    'assign',
    'free_replace',
  ])
  expect(
    characterActions([released, purchased], purchased)[0]?.effect,
  ).toContain('its purchased slot opens')
})

it('names the purchased slot and previews the first switch deadline in the browser zone', () => {
  vi.stubEnv('TZ', 'Pacific/Honolulu')
  const connection = characterConnectionSchema.parse(
    getFixture(characterConnectionFixtures, 'pending-paid').body,
  )
  const paid = connection.slots.find((slot) => slot.kind === 'purchased')
  if (!paid) throw new Error('Expected a purchased slot')
  const third = {
    ...alt,
    character_id: 'character-third',
    display_label: 'Third',
  }
  const slot = {
    ...paid,
    character_id: alt.character_id,
    last_character_id: alt.character_id,
  }
  const actions = characterActions(
    [main, alt, third],
    third,
    [slot],
    connection.reassignment_cooldown_ms,
    1800000000000,
  )
  const paidAction = actions.find((action) => action.kind === 'reassign')
  expect(paidAction).toMatchObject({
    kind: 'reassign',
    slot_id: 'paid-slot',
    replaces: alt.character_id,
  })
  // The cooldown ends at 08:00Z, still the previous evening in Honolulu.
  expect(paidAction?.effect).toContain(
    'A 30-day cooldown starts when you confirm and ends about Feb 13, 2027, 10:00 PM if you confirm now.',
  )
  expect(paidAction?.effect).toContain('Unnamed character becomes Inactive')
  expect(
    characterActions(
      [main, alt, third],
      third,
      [{ ...slot, cooldown_ends_at_ms: 1800000000001 }],
      connection.reassignment_cooldown_ms,
      1800000000000,
    ).some((action) => action.kind === 'reassign'),
  ).toBe(false)
})

it('offers a named reassignment after a released purchased slot cooldown expires', () => {
  const connection = characterConnectionSchema.parse(
    getFixture(characterConnectionFixtures, 'pending-paid').body,
  )
  const paid = connection.slots.find((slot) => slot.kind === 'purchased')
  const free = connection.slots.find((slot) => slot.kind === 'free')
  if (!paid || !free) throw new Error('Expected a free and a purchased slot')
  const now = 1_800_000_000_000
  const released = {
    ...alt,
    access: 'unassigned' as const,
    character_id: 'character-third',
  }
  const actions = characterActions(
    [main, released],
    released,
    [
      { ...free, character_id: main.character_id },
      {
        ...paid,
        character_id: null,
        last_character_id: alt.character_id,
        cooldown_ends_at_ms: now - 1,
      },
    ],
    connection.reassignment_cooldown_ms,
    now,
  )
  expect(kinds(actions)).toEqual(['free_replace', 'reassign', 'primary'])
  expect(actions[1]).toMatchObject({ kind: 'reassign', slot_id: paid.slot_id })
})
