import { z } from 'zod'
import session from './fixtures/session-responses.json' with { type: 'json' }
import authorization from './fixtures/authorize-responses.json' with { type: 'json' }
import isolation from './fixtures/isolation-responses.json' with { type: 'json' }
import recovery from './fixtures/recovery-responses.json' with { type: 'json' }
import resend from './fixtures/resend-responses.json' with { type: 'json' }
import account from './fixtures/account-responses.json' with { type: 'json' }
import preferences from './fixtures/preferences-responses.json' with { type: 'json' }
import accountSessions from './fixtures/account-sessions-responses.json' with { type: 'json' }
import characters from './fixtures/characters-responses.json' with { type: 'json' }
import billing from './fixtures/billing-responses.json' with { type: 'json' }
import billingIncrease from './fixtures/billing-increase-responses.json' with { type: 'json' }
import billingReduction from './fixtures/billing-reduction-responses.json' with { type: 'json' }
import billingGrace from './fixtures/billing-grace-responses.json' with { type: 'json' }
import characterConnection from './fixtures/character-connection-responses.json' with { type: 'json' }
import characterAssignment from './fixtures/character-assignment-responses.json' with { type: 'json' }
import historySnapshot from './fixtures/history-snapshot-responses.json' with { type: 'json' }

const fixture = z.object({
  status: z.number().int(),
  headers: z.record(z.string(), z.string()).optional(),
  body: z.unknown(),
})
const recorded = z.record(z.string(), fixture)
export const sessionFixtures = recorded.parse(session)
export const authorizationFixtures = recorded.parse(authorization)
export const isolationFixtures = recorded.parse(isolation)
export const recoveryFixtures = recorded.parse(recovery)
export const resendFixtures = recorded.parse(resend)
export const accountFixtures = recorded.parse(account)
export const preferencesFixtures = recorded.parse(preferences)
export const accountSessionsFixtures = recorded.parse(accountSessions)
export const charactersFixtures = recorded.parse(characters)
export const billingFixtures = recorded.parse(billing)
export const billingIncreaseFixtures = recorded.parse(billingIncrease)
export const billingReductionFixtures = recorded.parse(billingReduction)
export const billingGraceFixtures = recorded.parse(billingGrace)
export const characterConnectionFixtures = recorded.parse(characterConnection)
export const characterAssignmentFixtures = recorded.parse(characterAssignment)
export const historySnapshotFixtures = recorded.parse(historySnapshot)
export type Fixture = z.infer<typeof fixture>
export function getFixture(
  fixtures: Record<string, Fixture>,
  name: string,
): Fixture {
  const value = fixtures[name]
  if (!value) throw new Error('Missing server-produced fixture: ' + name)
  return value
}
export function response(value: Fixture) {
  return new Response(value.body === null ? null : JSON.stringify(value.body), {
    status: value.status,
    headers: { 'Content-Type': 'application/json', ...value.headers },
  })
}
