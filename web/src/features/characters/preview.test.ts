import { expect, it } from 'vitest'
import { connectionChoices, connectionEffect } from './preview'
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
