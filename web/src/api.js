import { capture, expire, isCurrent, sessionState, signedIn } from './session.js'
import { currentLocation } from './router.js'

// api.js is the app's one client for its own server. Every request it sends
// is same-origin with the browser's cookies, and it never sets an
// Authorization header: a bearer credential belongs to the Plugin, never to
// a page. Callers cannot pass headers at all.
//
// A request belongs to the Account generation it started in (session.js):
// it is aborted when that generation ends, and its response -- success or
// failure -- commits only while the generation and user id still match.
//
// scope says who a request is for:
//   account  -- personal data. Refused, unsent, until /api/me has resolved a
//               signed-in Account; a 401 signs the browser out (expire),
//               except invalid_credentials, which is a wrong password
//               submitted by a still-valid session and goes to the caller.
//   session  -- GET /api/me itself; a 401 signs the browser out.
//   public   -- sign-in, registration, verification. A 401 (wrong password)
//               is returned to the caller.
//   detached -- logout's best-effort request, which outlives the generation
//               it ends.
//
// Every mutation carries X-CSRF-Token. A 403 csrf_invalid is retried once,
// with a fresh token, while the request's identity is still current: the
// server rejected it before doing anything, so repeating it is safe.
//
// A keyed mutation (POST /api/recommendations) passes its own idempotencyKey
// and its already serialized bodyText, so a caller retrying one logical
// request can resend exactly the bytes and key it sent before; the CSRF
// retry above resends them too.
//
// Failures are ApiErrors with a kind:
//   network, parse, shape     -- no usable response (never an empty success);
//   aborted                   -- the generation (or the caller) moved on;
//   no_session                -- an account request before /api/me resolved;
//   unauthorized              -- 401;
//   verification_required, csrf, forbidden -- 403, by code;
//   not_found                 -- 404, which says nothing about ownership;
//   conflict, invalid         -- 409, 422, for the caller to present;
//   rate_limited              -- 429, with retryAfter in seconds when sent;
//   unavailable               -- 503;
//   server                    -- anything else.
// error.message is always safe to show.

export class ApiError extends Error {
  constructor(kind, { status = 0, code = '', detail = '', retryAfter = null } = {}) {
    super(messageFor(kind, detail, retryAfter))
    this.name = 'ApiError'
    Object.assign(this, { kind, status, code, detail, retryAfter })
  }
}

function messageFor(kind, detail, retryAfter) {
  switch (kind) {
    case 'network': return 'Flip could not be reached. Check your connection and try again.'
    case 'parse':
    case 'shape': return 'Flip sent a response this page could not read. Try again.'
    case 'aborted':
    case 'no_session': return 'The request was cancelled.'
    case 'verification_required': return 'Verify your email address to continue.'
    case 'csrf': return 'Your browser session could not be confirmed. Reload the page and try again.'
    case 'not_found': return 'Not found.'
    case 'rate_limited': return `Too many attempts. Try again${retryAfter ? ` in ${retryAfter} seconds` : ' later'}.`
    case 'unavailable': return 'The service is temporarily unavailable. Try again later.'
    case 'server': return 'Something went wrong. Try again.'
    default: return detail || 'The request could not be completed.'
  }
}

const statusKinds = { 401: 'unauthorized', 404: 'not_found', 409: 'conflict', 422: 'invalid', 429: 'rate_limited', 503: 'unavailable' }
const forbiddenKinds = { email_verification_required: 'verification_required', csrf_invalid: 'csrf' }

function failure(response, payload) {
  const body = isObject(payload) ? payload : {}
  const code = typeof body.code === 'string' ? body.code : ''
  const detail = typeof body.detail === 'string' ? body.detail : ''
  const kind = response.status === 403 ? forbiddenKinds[code] || 'forbidden' : statusKinds[response.status] || 'server'
  const seconds = Number.parseInt(response.headers.get('Retry-After') ?? '', 10)
  return new ApiError(kind, { status: response.status, code, detail, retryAfter: seconds > 0 ? seconds : null })
}

// -- response shapes ---------------------------------------------------------

const isObject = value => value !== null && typeof value === 'object' && !Array.isArray(value)
const isString = value => typeof value === 'string'
const isUser = value => isObject(value) && isString(value.user_id) && value.user_id !== '' &&
  isString(value.email) && isString(value.display_name) && typeof value.email_verified === 'boolean' &&
  isString(value.status) && isString(value.role)

// shapes are the success bodies the app reads. A response that does not
// match is a 'shape' failure, never data.
export const shapes = {
  me: value => isObject(value) && value.auth_kind === 'browser' && isUser(value.user),
  login: value => isObject(value) && isUser(value.user),
  message: value => isObject(value) && isString(value.message),
  csrf: value => isObject(value) && isString(value.csrf_token) && value.csrf_token !== '',
  noContent: value => value === undefined,
  preview: value => isObject(value) && isObject(value.account) && isString(value.account.display_name) &&
    isString(value.account.email) && isString(value.device_name) && Array.isArray(value.scopes) &&
    value.scopes.every(isString) && Number.isSafeInteger(value.expires_at_ms) && isString(value.device_hint),
  preferences: value => isObject(value) && Number.isSafeInteger(value.default_horizon_minutes) &&
    Number.isSafeInteger(value.version) && Array.isArray(value.available_horizons) &&
    value.available_horizons.every(isPositiveInteger) && typeof value.members === 'boolean' &&
    Array.isArray(value.blacklist_ids) && value.blacklist_ids.every(isPositiveInteger) &&
    Number.isSafeInteger(value.min_profit_per_slot) && isNumber(value.min_net_margin) &&
    Number.isSafeInteger(value.updated_at_ms) &&
    isObject(value.display) && isString(value.display.theme) && isString(value.display.timezone) &&
    isObject(value.notifications) && typeof value.notifications.fills === 'boolean' && typeof value.notifications.sound === 'boolean',
  sessions: value => isObject(value) && Array.isArray(value.sessions) && value.sessions.every(isAccessSession),
  devices: value => isObject(value) && Array.isArray(value.devices) && value.devices.every(isLinkedDevice),
  decision: value => isObject(value) && typeof value.recorded === 'boolean',
  quote: value => isObject(value) && isString(value.name) && isPositiveInteger(value.item_id) &&
    ['score_generated_at_ms', 'remaining_gold', 'remaining_slots', 'open_offers', 'remaining_buy_limit'].every(key => Number.isSafeInteger(value[key])) &&
    ['buy', 'sell', 'qty', 'full_qty', 'insta_buy', 'insta_sell', 'last_buy_price', 'last_sell_price'].every(key => isNullableInteger(value[key])) &&
    ['net_unit', 'e_profit', 'score'].every(key => value[key] === null || isNumber(value[key])) &&
    typeof value.live_capped === 'boolean' && (value.rejected === null || isString(value.rejected)),
  offers: value => Array.isArray(value) && value.every(isOffer),
  override: value => isObject(value) && isString(value.uuid) && isOverride(value.override),
  flips: value => isObject(value) && Array.isArray(value.items) && value.items.every(isFlipItem) && isTotals(value.totals),
  timeseries: value => isObject(value) && Array.isArray(value.days) && value.days.every(isDay) &&
    ['unrecognized_income', 'unrecognized_spend'].every(key => Number.isSafeInteger(value[key])),
  topItems: value => isObject(value) && Array.isArray(value.items) && value.items.every(isTopItem),
  recommendation: value => isObject(value) && isString(value.user_id) &&
    ['recommendation_id', 'score_generated_at_ms', 'requested_at_ms', 'horizon_minutes', 'preferences_version',
      'remaining_gold', 'remaining_slots', 'open_offers'].every(key => Number.isSafeInteger(value[key])) &&
    Array.isArray(value.items) && value.items.every(isSuggestion),
}

const isPositiveInteger = value => Number.isSafeInteger(value) && value > 0
const isNumber = value => typeof value === 'number' && Number.isFinite(value)
const isNullableInteger = value => value === null || Number.isSafeInteger(value)
const isAccessSession = value => isObject(value) && isString(value.id) && value.id !== '' &&
  (value.kind === 'browser' || value.kind === 'plugin') && isString(value.label) && typeof value.current === 'boolean' &&
  (value.device_id === null || isString(value.device_id)) &&
  Number.isSafeInteger(value.created_at_ms) && isNullableInteger(value.last_seen_at_ms) && Number.isSafeInteger(value.expires_at_ms)
const isLinkedDevice = value => isObject(value) && isString(value.id) && value.id !== '' && isString(value.name) &&
  Number.isSafeInteger(value.created_at_ms) && isNullableInteger(value.last_seen_at_ms) && isNullableInteger(value.revoked_at_ms)
const isOverride = value => value === null || value === 'not_flip' || value === 'force_flip'
const isOffer = value => isObject(value) && isString(value.uuid) && value.uuid !== '' && isString(value.item_name) &&
  typeof value.is_buy === 'boolean' && isString(value.state) && isOverride(value.override) &&
  ['item_id', 'price', 'qty_filled', 'qty_total', 'imported_at_ms'].every(key => Number.isSafeInteger(value[key])) &&
  ['slot', 'completed_at_ms', 'posted_at_ms', 'spent'].every(key => isNullableInteger(value[key]))
const isTotals = value => isObject(value) && ['qty', 'profit', 'buy_cost', 'tax', 'lot_count'].every(key => Number.isSafeInteger(value[key]))
const isLot = value => isObject(value) && isString(value.item_name) && isString(value.buy_uuid) && isString(value.sell_uuid) &&
  ['item_id', 'qty', 'buy_price', 'sell_price', 'sell_completed_at_ms', 'buy_cost', 'tax', 'sell_revenue_net', 'profit'].every(key => Number.isSafeInteger(value[key])) &&
  ['buy_posted_at_ms', 'buy_completed_at_ms', 'standing_ms'].every(key => isNullableInteger(value[key]))
const isFlipItem = value => isTotals(value) && Number.isSafeInteger(value.item_id) && isString(value.item_name) &&
  Array.isArray(value.lots) && value.lots.every(isLot)
const isDay = value => isObject(value) && isString(value.date) && /^\d{4}-\d{2}-\d{2}$/.test(value.date) &&
  ['flip_profit', 'non_flip_income', 'non_flip_spend'].every(key => Number.isSafeInteger(value[key]))
const isTopItem = value => isTotals(value) && Number.isSafeInteger(value.item_id) && isString(value.item_name) &&
  ['roi', 'profit_per_unit'].every(key => value[key] === null || isNumber(value[key]))
const isSuggestion = value => isObject(value) && isPositiveInteger(value.item_id) && isString(value.name) &&
  ['buy', 'sell', 'qty', 'full_qty', 'remaining_buy_limit'].every(key => Number.isSafeInteger(value[key])) &&
  ['net_unit', 'e_profit', 'score'].every(key => isNumber(value[key])) &&
  ['insta_buy', 'insta_sell', 'last_buy_price', 'last_sell_price'].every(key => isNullableInteger(value[key]))

// -- transport ---------------------------------------------------------------

let csrf = null

async function csrfToken(captured, fresh) {
  if (!fresh && csrf && csrf.generation === sessionState().generation) return csrf.token
  const generation = sessionState().generation
  const { csrf_token } = await send('/api/auth/csrf', { expect: shapes.csrf, signal: captured?.signal }, captured)
  if (generation === sessionState().generation) csrf = { generation, token: csrf_token }
  return csrf_token
}

function abortedOrCurrent(captured, signal) {
  if (signal?.aborted || (captured && !isCurrent(captured))) throw new ApiError('aborted')
}

async function send(path, { method = 'GET', body, bodyText, idempotencyKey, expect, signal, csrfRequired = false, retried = false }, captured) {
  const headers = { Accept: 'application/json' }
  if (bodyText === undefined && body !== undefined) bodyText = JSON.stringify(body)
  if (bodyText !== undefined) headers['Content-Type'] = 'application/json'
  if (idempotencyKey !== undefined) headers['Idempotency-Key'] = idempotencyKey
  if (csrfRequired) headers['X-CSRF-Token'] = await csrfToken(captured, retried)
  abortedOrCurrent(captured, signal)

  let response, text
  try {
    response = await fetch(path, {
      method, headers, signal, body: bodyText,
      credentials: 'same-origin', cache: 'no-store',
    })
    text = await response.text()
  } catch {
    abortedOrCurrent(captured, signal)
    throw new ApiError('network')
  }
  abortedOrCurrent(captured, signal)

  let payload
  if (text !== '') {
    try { payload = JSON.parse(text) } catch {
      if (response.status === 401) throw failure(response)
      throw new ApiError('parse', { status: response.status })
    }
  } else if (!response.ok) {
    if (response.status === 401) throw failure(response)
    throw new ApiError('parse', { status: response.status })
  }
  if (response.ok) {
    if (!expect(payload)) throw new ApiError('shape', { status: response.status })
    return payload
  }
  if (!isObject(payload) || !isString(payload.code) || !isString(payload.detail)) throw new ApiError('shape', { status: response.status })
  throw failure(response, payload)
}

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

// request sends one API request; see the file comment for its options.
export async function request(path, { method = 'GET', body, bodyText, idempotencyKey, expect, scope = 'account', signal } = {}) {
  if (typeof expect !== 'function') throw new TypeError(`request ${path}: expect is required`)
  if (bodyText !== undefined && (typeof bodyText !== 'string' || body !== undefined)) throw new TypeError(`request ${path}: bodyText is a string, and replaces body`)
  if (idempotencyKey !== undefined && !uuid.test(idempotencyKey)) throw new TypeError(`request ${path}: idempotencyKey must be a UUID`)
  if (typeof path !== 'string' || !path.startsWith('/api/') || new URL(path, location.origin).origin !== location.origin) {
    throw new TypeError('API requests must use a same-origin /api/ path')
  }
  if (scope === 'account' && (!signedIn() || sessionState().error || sessionState().checkedKey !== currentLocation().key)) throw new ApiError('no_session')
  const captured = scope === 'detached' ? null : capture()
  const signals = [captured?.signal, signal].filter(Boolean)
  const options = {
    method, body, bodyText, idempotencyKey, expect,
    signal: signals.length > 1 ? AbortSignal.any(signals) : signals[0],
    csrfRequired: method !== 'GET' && method !== 'HEAD',
  }
  try {
    try {
      return await send(path, options, captured)
    } catch (error) {
      if (error.kind !== 'csrf' || !options.csrfRequired || (captured && !isCurrent(captured))) throw error
      return await send(path, { ...options, retried: true }, captured)
    }
  } catch (error) {
    if (error.kind === 'unauthorized' && error.code !== 'invalid_credentials' && (scope === 'account' || scope === 'session')) expire()
    throw error
  }
}

export const api = {
  get: (path, expect, options) => request(path, { ...options, expect }),
  post: (path, body, expect, options) => request(path, { ...options, method: 'POST', body, expect }),
  put: (path, body, expect, options) => request(path, { ...options, method: 'PUT', body, expect }),
  delete: (path, expect, options) => request(path, { ...options, method: 'DELETE', expect }),
}

// formCsrfToken is the current token for a native form post the client does
// not send itself (the Plugin authorization decision forms).
export function formCsrfToken() {
  return csrfToken(capture(), false)
}
