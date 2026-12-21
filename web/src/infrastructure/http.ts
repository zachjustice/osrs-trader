import type { z } from 'zod'
import { csrfSchema, errorSchema } from './schemas'

export type Lease = { generation: number; signal: AbortSignal }
type Kind =
  | 'cancelled'
  | 'network'
  | 'malformed'
  | 'unauthorized'
  | 'csrf'
  | 'forbidden'
  | 'invalid'
  | 'rate-limited'
  | 'unavailable'
  | 'server'
const messages: Record<Kind, string> = {
  cancelled: 'The request was cancelled.',
  network: 'Flip could not be reached. Check your connection and try again.',
  malformed: 'Flip sent a response this page could not read. Try again.',
  unauthorized: 'Incorrect email or password.',
  csrf: 'This request failed a security check. Reload the page and try again.',
  forbidden: 'Your Account cannot use this page yet.',
  invalid: 'Check your details and try again.',
  'rate-limited': 'Too many attempts. Wait a little, then try again.',
  unavailable: 'The service is temporarily unavailable. Try again later.',
  server: 'Something went wrong. Try again.',
}
export class ApiError extends Error {
  constructor(
    readonly kind: Kind,
    readonly status = 0,
    readonly code = '',
  ) {
    super(messages[kind])
    this.name = 'ApiError'
  }
}
export function safeMessage(error: unknown) {
  return error instanceof ApiError ? error.message : messages.server
}
export function retryRead(attempt: number, error: unknown) {
  return (
    attempt < 2 &&
    error instanceof ApiError &&
    (error.kind === 'network' ||
      (error.kind === 'server' && error.status >= 500) ||
      error.kind === 'unavailable')
  )
}
type Options = {
  method?: 'GET' | 'POST' | 'PUT' | 'DELETE'
  body?: unknown
  signal?: AbortSignal | undefined
  personal?: boolean
}
// One CSRF acquisition per generation: concurrent writes share it, a cancelled
// waiter detaches without aborting it, and an explicit rejection refreshes once
// unless another write has already replaced the rejected token.
type Ready = { status: 'ready'; generation: number; token: string }
type Csrf =
  | { status: 'empty' }
  | {
      status: 'fetching' | 'refreshing'
      generation: number
      pending: Promise<Ready>
    }
  | Ready
export class HttpClient {
  private csrf: Csrf = { status: 'empty' }
  constructor(
    private readonly fetcher: typeof fetch,
    private readonly current: (lease: Lease) => boolean,
    private readonly expire: (
      reason: 'unauthorized' | 'eligibility',
    ) => Promise<void> | void,
  ) {}
  assertCurrent(lease: Lease, signal?: AbortSignal) {
    if (!this.current(lease) || lease.signal.aborted || signal?.aborted)
      throw new ApiError('cancelled')
  }
  currentToken(lease: Lease): string | null {
    if (!this.current(lease) || lease.signal.aborted) return null
    return this.csrf.status === 'ready' &&
      this.csrf.generation === lease.generation
      ? this.csrf.token
      : null
  }
  async token(lease: Lease, signal?: AbortSignal): Promise<string> {
    return (await this.acquire(lease, signal)).token
  }
  private async acquire(
    lease: Lease,
    signal?: AbortSignal,
    rejected?: Ready,
  ): Promise<Ready> {
    this.assertCurrent(lease, signal)
    const state = this.csrf
    let pending: Promise<Ready>
    if (state.status === 'empty' || state.generation !== lease.generation)
      pending = this.fetchToken(lease, 'fetching')
    else if (state.status !== 'ready') pending = state.pending
    else if (state !== rejected) return state
    else pending = this.fetchToken(lease, 'refreshing')
    const ready = await detachable(pending, signal)
    this.assertCurrent(lease, signal)
    return ready
  }
  private fetchToken(lease: Lease, status: 'fetching' | 'refreshing') {
    const { generation } = lease
    // Only the generation's lease cancels the shared request, never a waiter.
    const pending = this.send('/api/auth/csrf', csrfSchema, lease, {}).then(
      (value): Ready => {
        const ready: Ready = {
          status: 'ready',
          generation,
          token: value.csrf_token,
        }
        if (this.csrf === entry) this.csrf = ready
        return ready
      },
      (error: unknown) => {
        if (this.csrf === entry) this.csrf = { status: 'empty' }
        throw error
      },
    )
    // Every waiter may have detached; the failure still reaches any that remain.
    pending.catch(() => undefined)
    const entry: Csrf = { status, generation, pending }
    this.csrf = entry
    return pending
  }
  async request<T>(
    path: string,
    schema: z.ZodType<T>,
    lease: Lease,
    options: Options = {},
  ): Promise<T> {
    // Callers choose API operations, never origins, owners or authentication headers.
    if (
      !/^\/api\/[a-z0-9/?_=&%.-]+$/i.test(path) ||
      path.includes('..') ||
      path.includes('//')
    )
      throw new Error('Expected a same-origin API path.')
    try {
      let grant =
        (options.method ?? 'GET') === 'GET'
          ? undefined
          : await this.acquire(lease, options.signal)
      try {
        return await this.send(path, schema, lease, options, grant?.token)
      } catch (error) {
        if (!(
          error instanceof ApiError &&
          error.kind === 'csrf' &&
          options.method !== undefined &&
          options.method !== 'GET'
        ))
          throw error
        this.assertCurrent(lease, options.signal)
        grant = await this.acquire(lease, options.signal, grant)
        return await this.send(path, schema, lease, options, grant.token)
      }
    } catch (error) {
      this.assertCurrent(lease, options.signal)
      if (error instanceof ApiError && options.personal) {
        if (error.code === 'email_verification_required')
          await this.expire('eligibility')
        else if (error.status === 401 && error.code !== 'invalid_credentials')
          await this.expire('unauthorized')
      }
      throw error
    }
  }
  private async send<T>(
    path: string,
    schema: z.ZodType<T>,
    lease: Lease,
    options: Options,
    token?: string,
  ): Promise<T> {
    this.assertCurrent(lease, options.signal)
    const method = options.method ?? 'GET'
    const headers: Record<string, string> = { Accept: 'application/json' }
    if (token !== undefined) headers['X-CSRF-Token'] = token
    const body =
      options.body === undefined ? undefined : JSON.stringify(options.body)
    if (body !== undefined) headers['Content-Type'] = 'application/json'
    this.assertCurrent(lease, options.signal)
    let response: Response
    let text: string
    try {
      response = await this.fetcher(path, {
        method,
        headers,
        body: body ?? null,
        credentials: 'same-origin',
        cache: 'no-store',
        signal: options.signal
          ? AbortSignal.any([lease.signal, options.signal])
          : lease.signal,
      })
      text = await response.text()
    } catch {
      this.assertCurrent(lease, options.signal)
      throw new ApiError('network')
    }
    this.assertCurrent(lease, options.signal)
    let payload: unknown
    try {
      payload = text === '' ? undefined : JSON.parse(text)
    } catch {
      throw new ApiError('malformed', response.status)
    }
    if (response.ok) {
      const parsed = schema.safeParse(payload)
      if (!parsed.success) throw new ApiError('malformed', response.status)
      return parsed.data
    }
    const parsed = errorSchema.safeParse(payload)
    if (!parsed.success) throw new ApiError('malformed', response.status)
    const { code } = parsed.data
    const kind: Kind =
      response.status === 401
        ? 'unauthorized'
        : response.status === 403
          ? code === 'csrf_invalid'
            ? 'csrf'
            : 'forbidden'
          : response.status === 429
            ? 'rate-limited'
            : response.status === 503
              ? 'unavailable'
              : response.status === 400 || response.status === 422
                ? 'invalid'
                : 'server'
    throw new ApiError(kind, response.status, code)
  }
}

function detachable<T>(pending: Promise<T>, signal?: AbortSignal) {
  if (!signal) return pending
  return new Promise<T>((resolve, reject) => {
    const detach = () => {
      reject(new ApiError('cancelled'))
    }
    if (signal.aborted) detach()
    signal.addEventListener('abort', detach, { once: true })
    pending.then(resolve, reject).finally(() => {
      signal.removeEventListener('abort', detach)
    })
  })
}

export function browserFetch(): typeof fetch {
  return globalThis.fetch.bind(globalThis)
}

// Failure reports go to the server's relay, never to the provider, and carry
// no cookie or referrer: the relay refuses credentials, and a report must not
// depend on the session it may be describing. Delivery is best effort.
export async function sendClientError(body: string): Promise<void> {
  try {
    await globalThis.fetch('/api/client-errors', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body,
      credentials: 'omit',
      referrerPolicy: 'no-referrer',
      cache: 'no-store',
      keepalive: true,
      redirect: 'error',
      signal: AbortSignal.timeout(5_000),
    })
  } catch {
    /* A failed report must not become another failure. */
  }
}
