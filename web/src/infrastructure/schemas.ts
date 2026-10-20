import { z } from 'zod'

export const userSchema = z.object({
  user_id: z.string().min(1),
  email: z.string().min(1),
  display_name: z.string(),
  email_verified: z.boolean(),
  status: z.enum(['pending', 'active', 'disabled', 'deactivated']),
  role: z.enum(['user', 'admin']),
})
export type User = z.infer<typeof userSchema>
export const identitySchema = z.object({
  auth_kind: z.literal('browser'),
  device_id: z.null(),
  user: userSchema,
})
export const loginSchema = z.object({ user: userSchema })
export const csrfSchema = z.object({ csrf_token: z.string().min(1) })
export const errorSchema = z.object({
  code: z.string().min(1),
  detail: z.string(),
})
export const noContentSchema = z.undefined()
export const messageSchema = z.object({ message: z.string().min(1) })
export const profileSchema = z.object({ user: userSchema })
export const preferencesSchema = z.object({
  default_horizon_minutes: z.number().int(),
  blacklist_ids: z.array(z.number().int()),
  min_profit_per_slot: z.number().int(),
  min_net_margin: z.number(),
  display: z.object({
    theme: z.enum(['system', 'light', 'dark']),
    timezone: z.string().min(1),
  }),
  notifications: z.object({ fills: z.boolean(), sound: z.boolean() }),
  version: z.number().int().positive(),
  updated_at_ms: z.number().int(),
  available_horizons: z.array(z.number().int()),
})
export type Preferences = z.infer<typeof preferencesSchema>
export const historyRanges = ['24h', '7d', '30d', 'all', 'custom'] as const
export const historySchema = z.object({
  character_id: z.string().min(1),
  start_ms: z.number().int().safe().nullable(),
  end_ms: z.number().int().safe(),
  timezone: z.string().min(1),
  bucket_interval: z.enum([
    'hour',
    'calendar_day',
    'calendar_week',
    'calendar_month',
    'calendar_year',
  ]),
  sort: z.enum(['completed_at', 'item_name', 'matched_qty', 'profit']),
  direction: z.enum(['asc', 'desc']),
  generated_at_ms: z.number().int().safe(),
  snapshot_id: z.string().min(1),
  filters: z.object({
    range: z.enum(historyRanges),
    start_date: z.string().nullable(),
    end_date: z.string().nullable(),
    item_id: z.number().int().positive().nullable(),
    query: z.string().nullable(),
  }),
  summary: z.object({
    profit: z.number().int().safe(),
    flip_count: z.number().int(),
    matched_qty: z.number().int().safe(),
    buy_cost: z.number().int().safe(),
    tax: z.number().int().safe(),
    sell_revenue_net: z.number().int().safe(),
  }),
  completeness: z.object({
    status: z.enum(['complete', 'partial', 'unknown']),
    unmatched_buy_count: z.number().int(),
    unmatched_sell_count: z.number().int(),
    unknown_time_count: z.number().int(),
    partial_flip_count: z.number().int(),
  }),
  items: z.array(
    z.object({ item_id: z.number().int().positive(), item_name: z.string() }),
  ),
  buckets: z.array(
    z.object({
      start_ms: z.number().int().safe(),
      end_ms: z.number().int().safe(),
      profit: z.number().int().safe(),
      cumulative_profit: z.number().int().safe(),
    }),
  ),
  flips: z.array(
    z.object({
      sell_uuid: z.string(),
      item_id: z.number().int(),
      item_name: z.string(),
      completed_at_ms: z.number().int().safe(),
      matched_qty: z.number().int().safe(),
      sold_qty: z.number().int().safe(),
      unmatched_qty: z.number().int().safe(),
      profit: z.number().int().safe(),
      buy_cost: z.number().int().safe(),
      tax: z.number().int().safe(),
      sell_revenue_net: z.number().int().safe(),
      lots: z.array(
        z.object({
          buy_uuid: z.string(),
          qty: z.number().int().safe(),
          buy_cost: z.number().int().safe(),
          tax: z.number().int().safe(),
          sell_revenue_net: z.number().int().safe(),
          profit: z.number().int().safe(),
          buy_completed_at_ms: z.number().int().safe().nullable(),
          sell_completed_at_ms: z.number().int().safe(),
          buy_posted_at_ms: z.number().int().safe().nullable(),
          standing_ms: z.number().int().safe().nullable(),
        }),
      ),
    }),
  ),
  next_cursor: z.string().nullable(),
})
export type HistorySnapshot = z.infer<typeof historySchema>
export const managedSessionSchema = z.object({
  id: z.string().min(1),
  kind: z.enum(['browser', 'plugin']),
  device_id: z.string().min(1).nullable(),
  label: z.string(),
  created_at_ms: z.number().int().safe(),
  last_seen_at_ms: z.number().int().safe().nullable(),
  expires_at_ms: z.number().int().safe(),
  current: z.boolean(),
})
export const sessionsSchema = z.object({
  sessions: z.array(managedSessionSchema),
})
export type ManagedSession = z.infer<typeof managedSessionSchema>
export const linkedDeviceSchema = z.object({
  id: z.string().min(1),
  name: z.string(),
  created_at_ms: z.number().int().safe(),
  last_seen_at_ms: z.number().int().safe().nullable(),
  revoked_at_ms: z.number().int().safe().nullable(),
})
export const linkedDevicesSchema = z.object({
  devices: z.array(linkedDeviceSchema),
})
export type LinkedDevice = z.infer<typeof linkedDeviceSchema>
export const accessDecisionSchema = z.object({
  state: z.enum(['free', 'free_exhausted', 'paid', 'inactive']),
  reason: z.enum(['unassigned', 'no_capacity', 'cooldown']).nullable(),
  reassignment_deadline_ms: z.number().int().safe().nullable(),
})
export const billingNoticeSchema = z
  .object({
    kind: z.enum(['payment_pending', 'payment_failed', 'renewal_grace']),
    deadline_ms: z.number().int().safe().nullable(),
  })
  .nullable()
export const allowanceSchema = z.object({
  uses: z.number().int().nonnegative(),
  limit: z.number().int().positive(),
  window_end_ms: z.number().int().safe().nullable(),
})
export const keptCharacterSchema = z.object({
  character_id: z.string().min(1),
  display_label: z.string().min(1),
})
export const reductionPreviewSchema = z.object({
  revision: z.number().int().nonnegative(),
  effective_at_ms: z.number().int().safe(),
  current_capacity: z.union([
    z.literal(1),
    z.literal(3),
    z.literal(5),
    z.literal(7),
  ]),
  current_amount_cents: z.number().int().nonnegative(),
  future_capacity: z.union([
    z.literal(1),
    z.literal(3),
    z.literal(5),
    z.literal(7),
  ]),
  future_amount_cents: z.number().int().nonnegative(),
  future_interval: z.enum(['monthly', 'annual']),
  renew: z.boolean(),
  kept_characters: z.array(keptCharacterSchema),
})
export const billingSchema = z.object({
  plan: z.enum(['free', 'paid']),
  billing_notice: billingNoticeSchema,
  allowance: allowanceSchema.nullable(),
  capacity: z.number().int().nonnegative().optional(),
  interval: z.enum(['monthly', 'annual']).optional(),
  amount_cents: z.number().int().nonnegative().optional(),
  period_end_ms: z.number().int().safe().optional(),
  pending_purchase_id: z.string().optional(),
  pending_increase_id: z.string().optional(),
  pending_capacity: z.number().int().nonnegative().optional(),
  future_revision: z.number().int().nonnegative().optional(),
  future: z
    .object({
      capacity: z.union([
        z.literal(1),
        z.literal(3),
        z.literal(5),
        z.literal(7),
      ]),
      interval: z.enum(['monthly', 'annual']),
      renew: z.boolean(),
      effective_at_ms: z.number().int().safe(),
      kept_characters: z.array(keptCharacterSchema).default([]),
    })
    .optional(),
  renewal_grace: z
    .object({ deadline_ms: z.number().int().safe(), expired: z.boolean() })
    .optional(),
  restored: z
    .object({
      restored_at_ms: z.number().int().safe(),
      characters: z.array(keptCharacterSchema),
    })
    .optional(),
})
export const renewalPreviewSchema = z.object({
  revision: z.number().int().nonnegative(),
  effective_at_ms: z.number().int().safe(),
  current_capacity: z.union([
    z.literal(1),
    z.literal(3),
    z.literal(5),
    z.literal(7),
  ]),
  current_interval: z.enum(['monthly', 'annual']),
  current_amount_cents: z.number().int().nonnegative(),
  future_capacity: z.union([
    z.literal(1),
    z.literal(3),
    z.literal(5),
    z.literal(7),
  ]),
  future_interval: z.enum(['monthly', 'annual']),
  future_amount_cents: z.number().int().nonnegative(),
  currency: z.literal('usd'),
  renew: z.boolean(),
})
export const billingPreviewSchema = z.object({
  characters: z.union([z.literal(1), z.literal(3), z.literal(5), z.literal(7)]),
  interval: z.enum(['monthly', 'annual']),
  amount_cents: z.number().int().nonnegative(),
  currency: z.literal('usd'),
  effective: z.string(),
})
export const increasePreviewSchema = z.object({
  amount_cents: z.number().int().nonnegative(),
  proration_date: z.number().int().positive(),
  currency: z.literal('usd'),
  effective: z.string(),
  current_capacity: z.number().int().positive(),
  resulting_capacity: z.union([z.literal(3), z.literal(5), z.literal(7)]),
  period_end_ms: z.number().int().safe(),
  interval: z.enum(['monthly', 'annual']),
  scheduled_future: z.number().int().nullable(),
  scheduled_kept_characters: z.array(keptCharacterSchema).default([]),
})
export const increaseSchema = z.object({
  increase_id: z.string().uuid(),
  status: z.enum(['pending', 'completed', 'failed']),
  current_capacity: z.number().int().nonnegative(),
  resulting_capacity: z.union([z.literal(3), z.literal(5), z.literal(7)]),
})
export const billingContextSchema = z.object({
  context: z.string().uuid(),
  characters: z.union([z.literal(1), z.literal(3), z.literal(5), z.literal(7)]),
  interval: z.enum(['monthly', 'annual']),
  target_character_id: z.string().optional(),
})
export const checkoutSchema = z.object({
  purchase_id: z.string().uuid(),
  url: z.url(),
})
export const purchaseSchema = z.object({
  purchase_id: z.string().uuid(),
  status: z.enum(['pending', 'completed', 'abandoned', 'failed']),
  characters: z.union([z.literal(1), z.literal(3), z.literal(5), z.literal(7)]),
  interval: z.enum(['monthly', 'annual']),
})
export const portalSchema = z.object({ url: z.url() })
export const characterSchema = z.object({
  access_decision: accessDecisionSchema,
  billing_notice: billingNoticeSchema,
  allowance: allowanceSchema.nullable(),
  character_id: z.string().min(1),
  display_label: z.string().min(1),
  is_primary: z.boolean(),
  linked_at_ms: z.number().int().safe(),
  membership: z.enum(['member', 'f2p', 'unknown']),
  membership_observed_at_ms: z.number().int().safe().nullable(),
  access: z.enum(['active', 'no_capacity', 'unassigned', 'cooldown']),
  slot_kind: z.enum(['free', 'purchased']).nullable(),
  reassignment_deadline_ms: z.number().int().safe().nullable(),
})
export const charactersSchema = z.object({
  characters: z.array(characterSchema),
  slots: z.array(
    z.object({
      slot_id: z.string().min(1),
      kind: z.enum(['free', 'purchased']),
      character_id: z.string().min(1).nullable(),
      holder_label: z.string().min(1).nullable(),
      last_character_id: z.string().min(1).nullable(),
      cooldown_ends_at_ms: z.number().int().safe().nullable(),
    }),
  ),
  slot_capacity: z.number().int().safe().nonnegative(),
  slots_assigned: z.number().int().safe().nonnegative(),
  reassignment_cooldown_ms: z.number().int().safe().positive(),
})
export type AccountCharacter = z.infer<typeof characterSchema>
export type CharacterSlot = z.infer<typeof charactersSchema>['slots'][number]
// A connection names its Character with the detection DTO, which has no
// reassignment deadline. character is null exactly while pending.
export const characterConnectionSchema = z
  .object({
    status: z.enum(['pending', 'confirmed']),
    display_label: z.string().min(1),
    membership: z.enum(['member', 'f2p', 'unknown']),
    outcome: z.enum(['assigned', 'inactive']),
    character: characterSchema.nullable(),
    // The Character a free replacement would make Inactive, named only while
    // confirming would leave this one Inactive.
    free_slot_character: z
      .object({
        character_id: z.string().min(1),
        display_label: z.string().min(1),
      })
      .nullable(),
    slot_capacity: z.number().int().safe().nonnegative(),
    slots_assigned: z.number().int().safe().nonnegative(),
    slots: charactersSchema.shape.slots,
    reassignment_cooldown_ms: z.number().int().safe().positive(),
    expires_at_ms: z.number().int().safe(),
  })
  .refine((value) => (value.status === 'confirmed') === !!value.character)
export type CharacterConnection = z.infer<typeof characterConnectionSchema>
export const characterAssignmentSchema = z.object({
  character: characterSchema,
  replaced_character_id: z.string().min(1).nullable(),
})
export const primaryCharacterSchema = z.object({
  character_id: z.string().min(1),
})
export const authorizationSchema = z.object({
  account: z.object({ display_name: z.string(), email: z.string() }),
  device_name: z.string(),
  device_hint: z.enum(['none', 'reauthorization', 'revoked']),
  expires_at_ms: z.number().int().safe(),
  scopes: z.array(
    z.enum([
      'recommendations:read',
      'trades:read',
      'offers:write',
      'decisions:write',
    ]),
  ),
})
