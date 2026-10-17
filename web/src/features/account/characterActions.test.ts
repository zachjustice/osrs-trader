import { expect, it } from 'vitest'
import { characterActions } from './characterActions'
import { charactersSchema } from '../../infrastructure/schemas'
import { charactersFixtures, getFixture } from '../../../tests/fixtures'

// The server-produced list: Zezima is the active Primary on the free slot and
// an unnamed Character is Inactive with no capacity.
const listed = charactersSchema.parse(
  getFixture(charactersFixtures, 'listed').body,
)
const [main, alt] = listed.characters
if (!main || !alt) throw new Error('Expected two Characters.')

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
    'History you already have open keeps the Character it shows',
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
