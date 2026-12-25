import {
  QueryClient,
  hashKey,
  infiniteQueryOptions,
  queryOptions,
} from '@tanstack/react-query'
import type { z } from 'zod'
import { ApiError, HttpClient, retryRead, browserFetch } from './http'
import type { Lease } from './http'
import {
  authorizationSchema,
  identitySchema,
  loginSchema,
  messageSchema,
  noContentSchema,
  profileSchema,
  historySchema,
  linkedDevicesSchema,
  charactersSchema,
  billingSchema,
  renewalPreviewSchema,
  reductionPreviewSchema,
  billingPreviewSchema,
  increasePreviewSchema,
  increaseSchema,
  billingContextSchema,
  checkoutSchema,
  purchaseSchema,
  portalSchema,
  characterAssignmentSchema,
  characterConnectionSchema,
  primaryCharacterSchema,
  sessionsSchema,
} from './schemas'
import type { CharacterConnection, User, historyRanges } from './schemas'
import {
  clearPluginContexts,
  forgetPluginContext,
  safeReturnPath,
  signInDestination,
} from './navigation'

// Exactly the authenticated statuses carry a user. Signing out runs from
// signing-out to signed-out, or to sign-out-failed, which keeps the Account
// retired until a retried sign-out, a sign-in or a document load.
type Identity =
  | {
      status:
        | 'unknown'
        | 'anonymous'
        | 'signing-out'
        | 'signed-out'
        | 'sign-out-failed'
      user: null
    }
  | { status: 'pending' | 'verified'; user: User }
export type SessionSnapshot = { generation: number } & Identity
export type Credentials = { email: string; password: string }
export type Capacity = 1 | 3 | 5 | 7
export type BillingInterval = 'monthly' | 'annual'
export type HistorySnapshot = z.infer<typeof historySchema>
// One date and item selection; custom dates are inclusive Account-local
// YYYY-MM-DD values the server resolves in the Account's saved zone.
export type HistoryFilters = {
  range: (typeof historyRanges)[number]
  startDate: string
  endDate: string
  itemId: number | null
  query: string
}
type HistoryOrder = Pick<HistorySnapshot, 'sort' | 'direction'>
function historyPath(
  characterId: string,
  filters: HistoryFilters,
  { sort, direction }: HistoryOrder,
  zone: string,
  cursor?: string,
) {
  const params = new URLSearchParams({ range: filters.range })
  if (zone && zone !== 'UTC') params.set('tz', zone)
  if (filters.range === 'custom') {
    params.set('start_date', filters.startDate)
    params.set('end_date', filters.endDate)
  }
  if (filters.itemId !== null) params.set('item_id', String(filters.itemId))
  if (filters.query.trim()) params.set('query', filters.query.trim())
  params.set('sort', sort)
  params.set('direction', direction)
  if (cursor) params.set('cursor', cursor)
  return (
    '/api/characters/' +
    encodeURIComponent(characterId) +
    '/history?' +
    params.toString()
  )
}
function historySelectionKey(filters: HistoryFilters) {
  const custom = filters.range === 'custom'
  return [
    filters.range,
    custom ? filters.startDate : null,
    custom ? filters.endDate : null,
    filters.itemId,
    filters.query.trim() || null,
  ] as const
}
// A response names the selection it answers; one for any other selection
// is never shown as if it matched.
function answersSelection(filters: HistoryFilters, snapshot: HistorySnapshot) {
  const [range, startDate, endDate, itemId, query] =
    historySelectionKey(filters)
  const echoed = snapshot.filters
  return (
    echoed.range === range &&
    echoed.start_date === startDate &&
    echoed.end_date === endDate &&
    echoed.item_id === itemId &&
    echoed.query === query
  )
}
function characterAssignmentPath(characterId: string) {
  return '/api/characters/' + encodeURIComponent(characterId) + '/assignment'
}
function connectionPath(handle: string) {
  return '/api/character-connections/' + encodeURIComponent(handle)
}
function isSettledConnection(error: unknown) {
  return (
    error instanceof ApiError &&
    (error.code === 'connection_unavailable' ||
      error.code === 'connection_conflict')
  )
}
export type Registration = {
  display_name: string
  email: string
  password: string
}
// A History read that finds no Character is terminal for that Character.
const characterLost = (error: unknown) =>
  error instanceof ApiError && error.code === 'not_found'

export class Session {
  readonly queryClient: QueryClient
  private readonly http: HttpClient
  // Keep a calendar and its pagination cursors on one zone until reload.
  private readonly historyTimezone =
    Intl.DateTimeFormat().resolvedOptions().timeZone
  private state: SessionSnapshot = {
    generation: 0,
    status: 'unknown',
    user: null,
  }
  private controller = new AbortController()
  private readonly listeners = new Set<() => void>()
  private identityReceivedAt = 0
  private resolving: Promise<User | null> | null = null
  private logout: Promise<void> = Promise.resolve()
  constructor(fetcher: typeof fetch) {
    this.queryClient = new QueryClient({
      defaultOptions: {
        queries: {
          staleTime: 30_000,
          gcTime: 5 * 60_000,
          retry: retryRead,
          retryDelay: (attempt) => Math.min(500 * 2 ** attempt, 2000),
          refetchOnMount: 'always',
          refetchOnWindowFocus: true,
          refetchOnReconnect: true,
          networkMode: 'always',
        },
        mutations: { retry: false, networkMode: 'always', gcTime: 0 },
      },
    })
    this.http = new HttpClient(
      fetcher,
      (lease) => this.isCurrent(lease),
      async (reason) => {
        if (reason === 'unauthorized') {
          this.retire('anonymous')
          return
        }
        this.retire()
        await this.resolveIdentity()
      },
    )
  }
  getSnapshot = () => this.state
  subscribe = (listener: () => void) => {
    this.listeners.add(listener)
    return () => {
      this.listeners.delete(listener)
    }
  }
  capture(): Lease {
    return { generation: this.state.generation, signal: this.controller.signal }
  }
  isCurrent(lease: Lease) {
    return lease.generation === this.state.generation && !lease.signal.aborted
  }
  private publish(state: SessionSnapshot) {
    this.state = state
    for (const listener of this.listeners) listener()
  }
  private signingOut() {
    return (
      this.state.status === 'signing-out' ||
      this.state.status === 'sign-out-failed'
    )
  }
  // Retirement precedes notification: requests and both caches lose their
  // Account before subscribers can mount the next Account's UI.
  private retireTo(identity: Identity) {
    this.controller.abort()
    this.controller = new AbortController()
    this.resolving = null
    this.queryClient.clear()
    this.publish({ generation: this.state.generation + 1, ...identity })
  }
  // An unsettled sign-out owns its lease. Page cache retirement can clear
  // Query data without aborting the logout or changing its generation.
  retire(status: 'unknown' | 'anonymous' = 'unknown') {
    const current = this.state.status
    if (current === 'signing-out') {
      this.queryClient.clear()
      return
    }
    this.retireTo({
      status: current === 'sign-out-failed' ? current : status,
      user: null,
    })
  }
  identityIsStale() {
    return !this.signingOut() && Date.now() - this.identityReceivedAt >= 30_000
  }
  // While signing out, the server may still accept the retiring cookie, so no
  // identity read may start or restore it.
  resolveIdentity(): Promise<User | null> {
    if (this.signingOut()) return Promise.resolve(null)
    if (this.resolving) return this.resolving
    const lease = this.capture()
    const generation = lease.generation
    const resolving = this.queryClient
      .fetchQuery({
        queryKey: ['identity', generation],
        staleTime: 0,
        queryFn: async ({ signal }) => {
          try {
            return (
              await this.http.request(
                '/api/me',
                identitySchema,
                this.captureGeneration(generation),
                { signal },
              )
            ).user
          } catch (error) {
            if (error instanceof ApiError && error.status === 401) return null
            throw error
          }
        },
      })
      .then((user) => {
        this.http.assertCurrent(lease)
        const identity: Identity = user
          ? {
              status:
                user.status === 'active' && user.email_verified
                  ? 'verified'
                  : 'pending',
              user,
            }
          : { status: 'anonymous', user: null }
        this.identityReceivedAt = Date.now()
        if (
          identity.user?.user_id !== this.state.user?.user_id ||
          identity.status !== this.state.status
        )
          this.retireTo(identity)
        else this.publish({ generation: this.state.generation, ...identity })
        return user
      })
      .catch((error: unknown) => {
        this.http.assertCurrent(lease)
        throw error
      })
    this.resolving = resolving
    const clear = () => {
      if (this.resolving === resolving) this.resolving = null
    }
    resolving.then(clear, clear)
    return resolving
  }
  async signIn(credentials: Credentials, signal?: AbortSignal) {
    const started = this.capture()
    await this.logout.then(
      () => {},
      () => {},
    )
    this.http.assertCurrent(started, signal)
    // A sign-in replaces a failed sign-out's retired Account.
    this.retireTo({ status: 'anonymous', user: null })
    const lease = this.capture()
    await this.http.request('/api/auth/login', loginSchema, lease, {
      method: 'POST',
      body: credentials,
      signal,
    })
    this.http.assertCurrent(lease, signal)
    this.retire()
    // A login body is not proof of the browser's current identity.
    const user = await this.resolveIdentity()
    if (signal?.aborted) throw new ApiError('cancelled')
    return user
  }
  // Repeated requests share the unsettled logout. A failure keeps the
  // Account retired and rejects so the caller can offer a retry.
  signOut(): Promise<void> {
    if (this.state.status === 'signing-out') return this.logout
    this.retireTo({ status: 'signing-out', user: null })
    const lease = this.capture()
    const settle = (status: 'signed-out' | 'sign-out-failed') => {
      if (this.state.status === 'signing-out')
        this.publish({ generation: this.state.generation, status, user: null })
    }
    this.logout = this.http
      .request('/api/auth/logout', noContentSchema, lease, { method: 'POST' })
      .then(
        () => settle('signed-out'),
        (error: unknown) => {
          settle('sign-out-failed')
          throw error
        },
      )
    return this.logout
  }
  async signOutEverywhere(signal?: AbortSignal) {
    const lease = this.capture()
    await this.http.request(
      '/api/me/sign-out-everywhere',
      noContentSchema,
      lease,
      { method: 'POST', personal: true, signal },
    )
    this.http.assertCurrent(lease, signal)
    this.retire('anonymous')
    clearPluginContexts()
  }
  // Public Account actions name an address or carry an emailed credential;
  // none of them authenticates the caller, so a refusal never retires the
  // Browser identity. The server answers every address alike.
  private act<T>(
    path: string,
    schema: z.ZodType<T>,
    body: unknown,
    signal?: AbortSignal,
  ) {
    return this.http.request(path, schema, this.capture(), {
      method: 'POST',
      body,
      signal,
    })
  }
  async register(registration: Registration, signal?: AbortSignal) {
    return (
      await this.act('/api/auth/register', messageSchema, registration, signal)
    ).message
  }
  async requestVerification(email: string, signal?: AbortSignal) {
    return (
      await this.act(
        '/api/auth/email/verification',
        messageSchema,
        { email },
        signal,
      )
    ).message
  }
  async requestPasswordReset(email: string, signal?: AbortSignal) {
    return (
      await this.act(
        '/api/auth/password/reset-request',
        messageSchema,
        { email },
        signal,
      )
    ).message
  }
  // Successful redemptions retire the Browser identity and require sign-in.
  private async redeem<T>(
    path: string,
    schema: z.ZodType<T>,
    body: unknown,
    signal?: AbortSignal,
  ) {
    const lease = this.capture()
    await this.http.request(path, schema, lease, {
      method: 'POST',
      body,
      signal,
    })
    this.http.assertCurrent(lease, signal)
    this.retire('anonymous')
  }
  // The server asks for a password only when signups compete for the address.
  verifyEmail(token: string, newPassword?: string, signal?: AbortSignal) {
    return this.redeem(
      '/api/auth/email/verify',
      messageSchema,
      newPassword === undefined
        ? { token }
        : { token, new_password: newPassword },
      signal,
    )
  }
  resetPassword(token: string, newPassword: string, signal?: AbortSignal) {
    return this.redeem(
      '/api/auth/password/reset',
      noContentSchema,
      { token, new_password: newPassword },
      signal,
    )
  }
  confirmEmailChange(token: string, signal?: AbortSignal) {
    return this.redeem(
      '/api/auth/email/change-confirm',
      noContentSchema,
      { token },
      signal,
    )
  }
  async updateDisplayName(displayName: string, signal?: AbortSignal) {
    const lease = this.capture()
    const updated = await this.http.request(
      '/api/me/profile',
      profileSchema,
      lease,
      {
        method: 'PUT',
        body: { display_name: displayName },
        personal: true,
        signal,
      },
    )
    this.http.assertCurrent(lease, signal)
    const state = this.state
    if (state.user !== null && state.user.user_id === updated.user.user_id)
      this.publish({ ...state, user: updated.user })
    return updated.user
  }
  async requestEmailChange(
    email: string,
    currentPassword: string,
    signal?: AbortSignal,
  ) {
    return (
      await this.http.request('/api/me/email', messageSchema, this.capture(), {
        method: 'POST',
        body: { new_email: email, current_password: currentPassword },
        personal: true,
        signal,
      })
    ).message
  }
  async changePassword(
    currentPassword: string,
    newPassword: string,
    signal?: AbortSignal,
  ) {
    await this.http.request(
      '/api/me/password',
      noContentSchema,
      this.capture(),
      {
        method: 'PUT',
        body: { current_password: currentPassword, new_password: newPassword },
        personal: true,
        signal,
      },
    )
    this.retire('anonymous')
  }
  // History stays cached until retirement so Back restores the loaded pages.
  // A new order keeps the previous snapshot as placeholder data only when it
  // answers the same Character and selection: its totals still hold, but the
  // page must not present its rows as the new order's, nor another
  // Character's totals as this one's.
  historyOptions(
    characterId: string,
    filters: HistoryFilters,
    { sort, direction }: HistoryOrder,
    enabled = true,
  ) {
    const generation = this.state.generation
    return queryOptions({
      enabled,
      queryKey: [
        'personal',
        generation,
        'history',
        characterId,
        ...historySelectionKey(filters),
        sort,
        direction,
      ],
      queryFn: async ({ signal, queryKey }) => {
        const lease = this.captureGeneration(generation)
        const snapshot = await this.read(
          historyPath(
            characterId,
            filters,
            { sort, direction },
            this.historyTimezone,
          ),
          historySchema,
          lease,
          signal,
        ).catch((error: unknown) => {
          // The Character is gone, so none of its cached History may stand
          // in for this read; this query keeps only the error.
          if (characterLost(error))
            this.queryClient.removeQueries({
              queryKey: ['personal', generation, 'history', characterId],
              predicate: (query) => query.queryHash !== hashKey(queryKey),
            })
          throw error
        })
        if (
          snapshot.character_id !== characterId ||
          !answersSelection(filters, snapshot)
        )
          throw new ApiError('malformed')
        return snapshot
      },
      placeholderData: (previous, previousQuery) =>
        previous &&
        previous.character_id === characterId &&
        answersSelection(filters, previous) &&
        !characterLost(previousQuery?.state.error)
          ? previous
          : undefined,
      staleTime: 0,
      gcTime: Infinity,
      retry: retryRead,
    })
  }
  historyPagesOptions(
    characterId: string,
    filters: HistoryFilters,
    snapshotId: string,
    { sort, direction }: HistoryOrder,
    firstCursor: string,
  ) {
    const generation = this.state.generation
    return infiniteQueryOptions({
      queryKey: [
        'personal',
        generation,
        'history',
        characterId,
        ...historySelectionKey(filters),
        'pages',
        snapshotId,
        sort,
        direction,
      ],
      initialPageParam: firstCursor,
      queryFn: async ({ pageParam, signal }) => {
        const lease = this.captureGeneration(generation)
        const page = await this.read(
          historyPath(
            characterId,
            filters,
            { sort, direction },
            this.historyTimezone,
            pageParam,
          ),
          historySchema,
          lease,
          signal,
        )
        if (
          page.character_id !== characterId ||
          page.snapshot_id !== snapshotId ||
          !answersSelection(filters, page) ||
          page.sort !== sort ||
          page.direction !== direction
        )
          throw new ApiError('invalid', 409, 'snapshot_invalidated')
        return page
      },
      getNextPageParam: (lastPage) => lastPage.next_cursor ?? undefined,
      enabled: false,
      staleTime: 0,
      gcTime: Infinity,
      retry: retryRead,
    })
  }
  async retireHistory(characterId: string) {
    const queryKey = ['personal', this.state.generation, 'history', characterId]
    await this.queryClient.cancelQueries({ queryKey })
    this.queryClient.removeQueries({ queryKey })
  }
  sessionsOptions() {
    const generation = this.state.generation
    return queryOptions({
      queryKey: ['personal', generation, 'sessions'],
      queryFn: ({ signal }) =>
        this.read(
          '/api/sessions',
          sessionsSchema,
          this.captureGeneration(generation),
          signal,
        ),
      staleTime: 0,
      retry: retryRead,
    })
  }
  devicesOptions() {
    const generation = this.state.generation
    return queryOptions({
      queryKey: ['personal', generation, 'devices'],
      queryFn: ({ signal }) =>
        this.read(
          '/api/devices',
          linkedDevicesSchema,
          this.captureGeneration(generation),
          signal,
        ),
      staleTime: 0,
      retry: retryRead,
    })
  }
  charactersOptions() {
    const generation = this.state.generation
    return queryOptions({
      queryKey: ['personal', generation, 'characters'],
      queryFn: ({ signal }) =>
        this.read(
          '/api/characters',
          charactersSchema,
          this.captureGeneration(generation),
          signal,
        ),
      staleTime: 0,
      retry: retryRead,
    })
  }
  // Uses change as the Plugin's evidence arrives, so every read is fresh.
  billingOptions() {
    const generation = this.state.generation
    return queryOptions({
      queryKey: ['personal', generation, 'billing'],
      queryFn: ({ signal }) =>
        this.read(
          '/api/billing',
          billingSchema,
          this.captureGeneration(generation),
          signal,
        ),
      staleTime: 0,
      retry: retryRead,
    })
  }
  async previewReduction(characters: number, keptCharacterIDs: string[]) {
    return this.http.request(
      '/api/billing/reductions/preview',
      reductionPreviewSchema,
      this.capture(),
      {
        method: 'POST',
        personal: true,
        body: { characters, kept_character_ids: keptCharacterIDs },
      },
    )
  }
  async setReduction(
    characters: number,
    keptCharacterIDs: string[],
    revision: number,
    mutationKey: string,
  ) {
    return this.http.request(
      '/api/billing/reductions',
      reductionPreviewSchema,
      this.capture(),
      {
        method: 'POST',
        personal: true,
        body: {
          characters,
          kept_character_ids: keptCharacterIDs,
          revision,
          mutation_key: mutationKey,
        },
      },
    )
  }
  async previewRenewal(renew: boolean) {
    return this.http.request(
      '/api/billing/renewal/preview',
      renewalPreviewSchema,
      this.capture(),
      { method: 'POST', personal: true, body: { renew } },
    )
  }
  async previewInterval(interval: BillingInterval) {
    return this.http.request(
      '/api/billing/renewal/preview',
      renewalPreviewSchema,
      this.capture(),
      { method: 'POST', personal: true, body: { interval } },
    )
  }
  async setInterval(
    interval: BillingInterval,
    revision: number,
    mutationKey: string,
  ) {
    return this.http.request(
      '/api/billing/renewal',
      renewalPreviewSchema,
      this.capture(),
      {
        method: 'POST',
        personal: true,
        body: { interval, revision, mutation_key: mutationKey },
      },
    )
  }
  async setRenewal(renew: boolean, revision: number, mutationKey: string) {
    return this.http.request(
      '/api/billing/renewal',
      renewalPreviewSchema,
      this.capture(),
      {
        method: 'POST',
        personal: true,
        body: { renew, revision, mutation_key: mutationKey },
      },
    )
  }
  billingPreviewOptions(characters: Capacity, interval: BillingInterval) {
    const generation = this.state.generation
    return queryOptions({
      enabled: this.state.status === 'verified',
      queryKey: ['billing-preview', generation, characters, interval],
      queryFn: ({ signal }) =>
        this.http.request(
          '/api/billing/preview',
          billingPreviewSchema,
          this.captureGeneration(generation),
          {
            method: 'POST',
            personal: true,
            body: { characters, interval },
            signal,
          },
        ),
      staleTime: 60_000,
      retry: retryRead,
    })
  }
  invalidateIncreasePreview(characters: Capacity) {
    return this.queryClient.invalidateQueries({
      queryKey: this.increasePreviewOptions(characters).queryKey,
    })
  }
  increasePreviewOptions(characters: Capacity) {
    const generation = this.state.generation
    return queryOptions({
      enabled: this.state.status === 'verified',
      queryKey: ['personal', generation, 'increase-preview', characters],
      queryFn: ({ signal }) =>
        this.http.request(
          '/api/billing/increases/preview',
          increasePreviewSchema,
          this.captureGeneration(generation),
          { method: 'POST', personal: true, body: { characters }, signal },
        ),
      staleTime: 0,
      retry: retryRead,
    })
  }
  async increaseCapacity(input: {
    characters: Capacity
    mutationKey: string
    prorationDate: number
    targetCharacterId?: string
  }) {
    return this.http.request(
      '/api/billing/increases',
      increaseSchema,
      this.capture(),
      {
        method: 'POST',
        personal: true,
        body: {
          characters: input.characters,
          mutation_key: input.mutationKey,
          proration_date: input.prorationDate,
          ...(input.targetCharacterId
            ? { target_character_id: input.targetCharacterId }
            : {}),
        },
      },
    )
  }
  async createBillingContext(
    characters: Capacity,
    interval: BillingInterval,
    targetCharacterId?: string,
  ) {
    const lease = this.capture()
    return this.http.request(
      '/api/billing/contexts',
      billingContextSchema,
      lease,
      {
        method: 'POST',
        body: {
          characters,
          interval,
          ...(targetCharacterId
            ? { target_character_id: targetCharacterId }
            : {}),
        },
      },
    )
  }
  billingContextOptions(handle: string) {
    const generation = this.state.generation
    return queryOptions({
      queryKey: ['personal', generation, 'billing-context', handle],
      queryFn: async ({ signal }) => {
        try {
          return await this.read(
            '/api/billing/contexts/' + encodeURIComponent(handle),
            billingContextSchema,
            this.captureGeneration(generation),
            signal,
          )
        } catch (error) {
          if (error instanceof ApiError && error.code === 'context_unavailable')
            forgetPluginContext(handle)
          throw error
        }
      },
      staleTime: 0,
      retry: retryRead,
    })
  }
  purchaseOptions(id: string) {
    const generation = this.state.generation
    return queryOptions({
      queryKey: ['personal', generation, 'billing-purchase', id],
      queryFn: ({ signal }) =>
        this.http.request(
          '/api/billing/purchases/' + encodeURIComponent(id) + '/reconcile',
          purchaseSchema,
          this.captureGeneration(generation),
          { method: 'POST', personal: true, signal },
        ),
      staleTime: 0,
      refetchInterval: (query) =>
        query.state.data?.status === 'pending' ? 3000 : false,
      retry: retryRead,
    })
  }
  async startCheckout(input: {
    characters?: Capacity
    interval?: BillingInterval
    context?: string
    targetCharacterId?: string
    mutationKey: string
  }) {
    const lease = this.capture()
    let checkout
    try {
      checkout = await this.http.request(
        '/api/billing/checkout',
        checkoutSchema,
        lease,
        {
          method: 'POST',
          personal: true,
          body: {
            mutation_key: input.mutationKey,
            ...(input.context
              ? { context: input.context }
              : {
                  characters: input.characters,
                  interval: input.interval,
                  ...(input.targetCharacterId
                    ? { target_character_id: input.targetCharacterId }
                    : {}),
                }),
          },
        },
      )
    } catch (error) {
      if (
        input.context &&
        error instanceof ApiError &&
        error.code === 'context_unavailable'
      )
        forgetPluginContext(input.context)
      throw error
    }
    this.http.assertCurrent(lease)
    if (input.context) forgetPluginContext(input.context)
    return checkout
  }
  async billingPortal() {
    const lease = this.capture()
    return this.http.request('/api/billing/portal', portalSchema, lease, {
      method: 'POST',
      personal: true,
    })
  }
  // A connection that is confirmed, conflicting or unavailable has nothing
  // left to resume, so it stops outranking ordinary sign-in destinations.
  characterConnectionOptions(handle: string) {
    const generation = this.state.generation
    return queryOptions({
      queryKey: ['personal', generation, 'character-connection', handle],
      queryFn: async ({ signal }) => {
        const lease = this.captureGeneration(generation)
        try {
          const connection = await this.read(
            connectionPath(handle),
            characterConnectionSchema,
            lease,
            signal,
          )
          if (connection.status === 'confirmed') forgetPluginContext(handle)
          return connection
        } catch (error) {
          if (isSettledConnection(error)) forgetPluginContext(handle)
          throw error
        }
      },
      staleTime: 0,
      retry: retryRead,
    })
  }
  // A replacement names the slot and previewed holder as preconditions.
  async confirmCharacterConnection(
    handle: string,
    signal?: AbortSignal,
    choice?: ReplacementChoice,
  ): Promise<CharacterConnection> {
    const lease = this.capture()
    let confirmed: CharacterConnection
    try {
      confirmed = await this.http.request(
        connectionPath(handle) + '/confirm',
        characterConnectionSchema,
        lease,
        {
          method: 'POST',
          body: choice,
          personal: true,
          signal,
        },
      )
    } catch (error) {
      if (isSettledConnection(error)) forgetPluginContext(handle)
      throw error
    }
    this.http.assertCurrent(lease, signal)
    forgetPluginContext(handle)
    this.queryClient.setQueryData(
      ['personal', lease.generation, 'character-connection', handle],
      confirmed,
    )
    await this.queryClient.invalidateQueries({
      queryKey: ['personal', lease.generation, 'characters'],
    })
    return confirmed
  }
  async assignCharacter(
    characterId: string,
    choice: AssignmentChoice,
    signal?: AbortSignal,
  ) {
    return this.changeCharacters(
      characterAssignmentPath(characterId),
      characterAssignmentSchema,
      { method: 'PUT', body: choice },
      signal,
    )
  }
  async releaseCharacter(characterId: string, signal?: AbortSignal) {
    return this.changeCharacters(
      characterAssignmentPath(characterId),
      characterAssignmentSchema,
      { method: 'DELETE' },
      signal,
    )
  }
  // Only the Characters list changes: an open History view keeps the
  // Character it shows.
  async choosePrimaryCharacter(characterId: string, signal?: AbortSignal) {
    return this.changeCharacters(
      '/api/me/primary-character',
      primaryCharacterSchema,
      { method: 'PUT', body: { character_id: characterId } },
      signal,
    )
  }
  // Every Character change answers the request it was made for, then
  // refreshes the Characters list for that Account generation. A refusal
  // refreshes it too: the server answered from state another tab may have
  // changed, and the next choice is offered from this list.
  private async changeCharacters<T>(
    path: string,
    schema: z.ZodType<T>,
    request: { method: 'PUT' | 'DELETE'; body?: unknown },
    signal?: AbortSignal,
  ): Promise<T> {
    const lease = this.capture()
    let changed: T
    try {
      changed = await this.http.request(path, schema, lease, {
        ...request,
        personal: true,
        signal,
      })
    } catch (error) {
      if (
        error instanceof ApiError &&
        error.status > 0 &&
        this.isCurrent(lease)
      )
        await this.queryClient.invalidateQueries({
          queryKey: ['personal', lease.generation, 'characters'],
        })
      throw error
    }
    this.http.assertCurrent(lease, signal)
    await this.queryClient.invalidateQueries({
      queryKey: ['personal', lease.generation, 'characters'],
    })
    return changed
  }
  async revokeSession(id: string, current: boolean, signal?: AbortSignal) {
    const lease = this.capture()
    await this.http.request(
      '/api/sessions/' + encodeURIComponent(id),
      noContentSchema,
      lease,
      { method: 'DELETE', personal: true, signal },
    )
    this.http.assertCurrent(lease, signal)
    if (current) {
      this.retire('anonymous')
      return
    }
    await this.queryClient.invalidateQueries({
      queryKey: ['personal', lease.generation, 'sessions'],
    })
  }
  async revokeDevice(id: string, signal?: AbortSignal) {
    const lease = this.capture()
    await this.http.request(
      '/api/devices/' + encodeURIComponent(id),
      noContentSchema,
      lease,
      { method: 'DELETE', personal: true, signal },
    )
    this.http.assertCurrent(lease, signal)
    await Promise.all([
      this.queryClient.invalidateQueries({
        queryKey: ['personal', lease.generation, 'devices'],
      }),
      this.queryClient.invalidateQueries({
        queryKey: ['personal', lease.generation, 'sessions'],
      }),
    ])
  }
  read<T>(
    path: string,
    schema: z.ZodType<T>,
    lease = this.capture(),
    signal?: AbortSignal,
  ) {
    if (!this.state.user) return Promise.reject(new ApiError('unauthorized'))
    return this.http.request(path, schema, lease, { personal: true, signal })
  }
  private captureGeneration(generation: number) {
    if (this.state.generation !== generation) throw new ApiError('cancelled')
    return this.capture()
  }
  authorizationOptions(handle: string) {
    const generation = this.state.generation
    return queryOptions({
      queryKey: ['personal', generation, 'authorization', handle],
      queryFn: async ({ signal }) => {
        const lease = this.captureGeneration(generation)
        const preview = await this.read(
          '/api/auth/authorize/preview?request_id=' +
            encodeURIComponent(handle),
          authorizationSchema,
          lease,
          signal,
        ).catch((error: unknown) => {
          // An expired or decided request must not keep outranking History.
          if (
            error instanceof ApiError &&
            error.code === 'authorization_unavailable'
          )
            forgetPluginContext(handle)
          throw error
        })
        await this.http.token(lease, signal)
        this.http.assertCurrent(lease, signal)
        return preview
      },
      staleTime: 0,
    })
  }
  authorizationToken() {
    return this.http.currentToken(this.capture())
  }

  async destinationAfterSignIn(returnTo: string | undefined) {
    const destination = signInDestination(returnTo)
    if (
      this.state.status !== 'verified' ||
      !destination.startsWith('/authorize?')
    )
      return destination
    const handle = new URLSearchParams(
      destination.slice('/authorize?'.length),
    ).get('request_id')
    if (!handle) return destination
    try {
      await this.queryClient.fetchQuery(this.authorizationOptions(handle))
    } catch (error) {
      if (
        error instanceof ApiError &&
        error.code === 'authorization_unavailable'
      ) {
        const ordinary = safeReturnPath(returnTo)
        return signInDestination(
          ordinary?.startsWith('/authorize?') ? undefined : ordinary,
        )
      }
    }
    return destination
  }
}
// A free replacement names the Character previewed on the free slot; the
// server refuses it if another holds the slot by then.
export type FreeReplacement = { choice: 'free_replace'; replaces: string }
export type PaidReassignment = {
  choice: 'reassign'
  slot_id: string
  replaces?: string
}
export type ReplacementChoice = FreeReplacement | PaidReassignment
export type AssignmentChoice = { choice: 'assign' } | ReplacementChoice

export function createSession(options: { fetcher?: typeof fetch } = {}) {
  return new Session(options.fetcher ?? browserFetch())
}

export type AccountSession = Pick<
  Session,
  | 'getSnapshot'
  | 'capture'
  | 'isCurrent'
  | 'subscribe'
  | 'signIn'
  | 'signOut'
  | 'signOutEverywhere'
  | 'authorizationOptions'
  | 'authorizationToken'
  | 'register'
  | 'requestVerification'
  | 'requestPasswordReset'
  | 'verifyEmail'
  | 'resetPassword'
  | 'confirmEmailChange'
  | 'updateDisplayName'
  | 'requestEmailChange'
  | 'changePassword'
  | 'historyOptions'
  | 'historyPagesOptions'
  | 'retireHistory'
  | 'sessionsOptions'
  | 'devicesOptions'
  | 'charactersOptions'
  | 'billingOptions'
  | 'previewReduction'
  | 'setReduction'
  | 'previewRenewal'
  | 'setRenewal'
  | 'previewInterval'
  | 'setInterval'
  | 'billingPreviewOptions'
  | 'invalidateIncreasePreview'
  | 'increasePreviewOptions'
  | 'increaseCapacity'
  | 'createBillingContext'
  | 'billingContextOptions'
  | 'purchaseOptions'
  | 'startCheckout'
  | 'billingPortal'
  | 'characterConnectionOptions'
  | 'confirmCharacterConnection'
  | 'assignCharacter'
  | 'releaseCharacter'
  | 'choosePrimaryCharacter'
  | 'revokeSession'
  | 'revokeDevice'
>
