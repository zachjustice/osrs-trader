import { expect, it } from 'vitest'
import {
  connectionChoices,
  connectionEffect,
  reviewedChoice,
  selectFreeReplacement,
  selectPaidSlot,
} from './preview'
import { characterConnectionSchema } from '../../infrastructure/schemas'
import {
  characterConnectionFixtures,
  getFixture,
} from '../../../tests/fixtures'

const fixture = (name: string) =>
  characterConnectionSchema.parse(
    getFixture(characterConnectionFixtures, name).body,
  )

it('offers a free replacement only while confirming would leave the Character Inactive beside a free-slot holder', () => {
  const inactive = fixture('pending-inactive')
  expect(connectionChoices(inactive, 1800000000000)).toEqual([
    'outcome',
    'free_replace',
  ])
  expect(connectionChoices(fixture('pending-assigned'), 1800000000000)).toEqual(
    ['outcome'],
  )
  expect(
    connectionChoices(
      { ...inactive, free_slot_character: null },
      1800000000000,
    ),
  ).toEqual(['outcome'])
})

it('previews each choice before it is sent', () => {
  const inactive = fixture('pending-inactive')
  expect(connectionEffect(inactive, 'outcome', 1800000000000)).toBe(
    'It is linked and stays Inactive: 1 of 1 Character slot is in use. Its trades are still recorded, and it can receive recommendations once it has a slot.',
  )
  expect(connectionEffect(inactive, 'free_replace', 1800000000000)).toBe(
    'It is linked and takes the free Character slot, so it can receive recommendations. ' +
      'Zezima becomes Inactive and keeps its link and trade history. ' +
      'The free slot has no cooldown, so you can switch back at any time.',
  )
  expect(
    connectionEffect(fixture('pending-assigned'), 'outcome', 1800000000000),
  ).toBe(
    'It is linked and takes an open Character slot, so it can receive recommendations.',
  )
})

it('keeps a reviewed replacement only while the same holder stands to lose the slot', () => {
  const inactive = fixture('pending-inactive')
  const free = selectFreeReplacement(inactive)
  expect(reviewedChoice(inactive, free, 1800000000000)).toBe('free_replace')
  expect(
    reviewedChoice(
      {
        ...inactive,
        free_slot_character: {
          character_id: 'character-lynx',
          display_label: 'Lynx',
        },
      },
      free,
      1800000000000,
    ),
  ).toBe('outcome')

  const paid = fixture('pending-paid')
  const reassign = selectPaidSlot(paid, 'paid-slot')
  expect(reviewedChoice(paid, reassign, 1800000000000)).toBe('paid:paid-slot')
  expect(
    reviewedChoice(
      {
        ...paid,
        slots: paid.slots.map((slot) =>
          slot.slot_id === 'paid-slot'
            ? { ...slot, character_id: 'character-lynx' }
            : slot,
        ),
      },
      reassign,
      1800000000000,
    ),
  ).toBe('outcome')
})
