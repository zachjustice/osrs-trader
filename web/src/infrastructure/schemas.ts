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
