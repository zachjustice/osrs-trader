import { expect, it } from 'vitest'
import { z } from 'zod'
import { characterSchema } from './schemas'
import { charactersFixtures, getFixture } from '../../tests/fixtures'

const recorded = import.meta.glob<unknown>('../../tests/fixtures/*.json', {
  eager: true,
  import: 'default',
})

// Every server-produced Character, wherever a fixture carries one.
function recordedCharacters(value: unknown): unknown[] {
  if (Array.isArray(value)) return value.flatMap(recordedCharacters)
  if (typeof value !== 'object' || value === null) return []
  const nested = Object.values(value).flatMap(recordedCharacters)
  return 'access_decision' in value && 'is_primary' in value
    ? [value, ...nested]
    : nested
}

const listed = z
  .object({ characters: z.array(z.record(z.string(), z.unknown())) })
  .parse(getFixture(charactersFixtures, 'listed').body)
const base = listed.characters[0]
if (!base) throw new Error('Expected a listed Character.')

function character(
  access_decision: {
    state: string
    reason: string | null
    reassignment_deadline_ms: number | null
  },
  allowance: Record<string, unknown> | null = null,
  billing_notice: Record<string, unknown> | null = null,
) {
  const { state, reason, reassignment_deadline_ms } = access_decision
  const phase =
    state === 'free' || state === 'free_exhausted'
      ? { access: 'active', slot_kind: 'free' }
      : state === 'paid'
        ? { access: 'active', slot_kind: 'purchased' }
        : { access: reason, slot_kind: null }
  return {
    ...base,
    ...phase,
    access_decision,
    allowance,
    billing_notice,
    reassignment_deadline_ms,
  }
}
const decision = (
  state: string,
  reason: string | null = null,
  reassignment_deadline_ms: number | null = null,
) => ({ state, reason, reassignment_deadline_ms })
const uses = (n: number) => ({
  uses: n,
  limit: 100,
  window_end_ms: n === 0 ? null : 1_787_359_402_000,
})
const deadline = 1_802_592_000_000

it('round-trips every recorded Character access payload', () => {
  const characters = Object.values(recorded).flatMap(recordedCharacters)
  expect(characters.length).toBeGreaterThan(0)
  for (const value of characters) {
    const parsed = characterSchema.parse(value)
    expect(characterSchema.parse(JSON.parse(JSON.stringify(parsed)))).toEqual(
      parsed,
    )
  }
})

it('accepts every access phase with any billing notice', () => {
  const phases = [
    character(decision('free')),
    character(decision('free'), uses(0)),
    character(decision('free'), uses(99)),
    character(decision('free_exhausted'), uses(100)),
    character(decision('free_exhausted'), uses(103)),
    character(decision('paid')),
    character(decision('paid', null, deadline)),
    character(decision('inactive', 'unassigned')),
    character(decision('inactive', 'no_capacity')),
    character(decision('inactive', 'no_capacity', deadline)),
    character(decision('inactive', 'cooldown', deadline)),
  ]
  const notices = [
    null,
    { kind: 'payment_pending', deadline_ms: null },
    { kind: 'payment_failed', deadline_ms: null },
    { kind: 'renewal_grace', deadline_ms: deadline },
  ]
  for (const phase of phases) {
    for (const billing_notice of notices) {
      const value = { ...phase, billing_notice }
      expect(characterSchema.parse(value)).toMatchObject({
        access_decision: value.access_decision,
        allowance: value.allowance,
        billing_notice,
      })
    }
  }
})

it('rejects access payloads that mix phases', () => {
  for (const value of [
    character(decision('paid'), uses(3)),
    character(decision('inactive', 'unassigned'), uses(0)),
    character(decision('inactive')),
    character(decision('paid', 'cooldown', deadline)),
    character(decision('free', null, deadline)),
    character(decision('inactive', 'cooldown')),
    character(decision('inactive', 'unassigned', deadline)),
    character(decision('free_exhausted')),
    character(decision('free_exhausted'), uses(99)),
    character(decision('free'), uses(100)),
    character(decision('free_exhausted'), {
      uses: 3,
      limit: 3,
      window_end_ms: deadline,
    }),
    character(decision('free'), { uses: 2, limit: 100, window_end_ms: null }),
    { ...character(decision('paid')), slot_kind: 'free' },
    { ...character(decision('inactive', 'unassigned')), access: 'active' },
    {
      ...character(decision('paid', null, deadline)),
      reassignment_deadline_ms: deadline + 1,
    },
    character(decision('paid'), null, {
      kind: 'renewal_grace',
      deadline_ms: null,
    }),
    character(decision('paid'), null, {
      kind: 'payment_failed',
      deadline_ms: deadline,
    }),
  ]) {
    expect(
      characterSchema.safeParse(value).success,
      JSON.stringify(value),
    ).toBe(false)
  }
})
