import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  emailedToken,
  forgetPluginContext,
  pendingPluginContext,
  rememberAuthorization,
  rememberConnection,
  rememberReturn,
  returnSearch,
  signInDestination,
  spendEmailedToken,
  takeEmailedToken,
} from './navigation'

it.each([
  'https://attacker.example',
  '//attacker.example',
  '/\\attacker.example',
  '/account/../login',
  '/account%2fsessions',
  '/account%252fsessions',
  '/account#private',
  '/history?item=private',
  '/login',
  '/authorize?request_id=valid&request_id=other',
  '/api/me',
])('rejects unsafe or non-application return destination %s', (value) => {
  window.localStorage.clear()
  expect(signInDestination(value)).toBe('/history')
})
it('prioritizes pending Plugin context, expires it and retains safe ordinary returns', () => {
  window.localStorage.clear()
  rememberAuthorization('opaque-281')
  expect(signInDestination('/account')).toBe('/authorize?request_id=opaque-281')
  window.localStorage.clear()
  window.localStorage.setItem(
    'flip.authorizationRequests',
    JSON.stringify([{ handle: 'expired', started: Date.now() - 31 * 60_000 }]),
  )
  expect(signInDestination('/account')).toBe('/account')
  window.localStorage.clear()
})
it('retains an allowlisted destination from a server return with a query', () => {
  window.localStorage.clear()
  expect(signInDestination('/account/sessions?tab=current')).toBe(
    '/account/sessions',
  )
  expect(signInDestination('/account?note=two%20words')).toBe('/account')
})
it('remembers the Plugin request a sign-in or registration return names and forgets it once decided', () => {
  window.localStorage.clear()
  rememberReturn('/authorize?request_id=opaque-274')
  expect(pendingPluginContext()).toBe('/authorize?request_id=opaque-274')
  expect(signInDestination(undefined)).toBe('/authorize?request_id=opaque-274')
  forgetPluginContext('opaque-274')
  expect(pendingPluginContext()).toBeNull()
  expect(signInDestination(undefined)).toBe('/history')
  rememberReturn('/authorize?request_id=opaque-274&redirect_uri=x')
  rememberReturn('/account')
  expect(pendingPluginContext()).toBeNull()
})
it('carries a Character connection like a Plugin request and keeps earlier stored requests', () => {
  window.localStorage.clear()
  const page = '/characters/confirm?connection=opaque-307'
  rememberReturn(page)
  expect(pendingPluginContext()).toBe(page)
  expect(signInDestination('/account')).toBe(page)
  expect(returnSearch(page)).toBe(
    '?return_to=%2Fcharacters%2Fconfirm%3Fconnection%3Dopaque-307',
  )
  forgetPluginContext('opaque-307')
  expect(signInDestination(undefined)).toBe('/history')
  for (const unsafe of [
    '/characters/confirm',
    '/characters/confirm?connection=a&connection=b',
    '/characters/confirm?connection=bad%20handle',
    '/characters/confirm?request_id=opaque-307',
    '/authorize?connection=opaque-307',
  ])
    expect(signInDestination(unsafe)).toBe('/history')
  rememberConnection('opaque-308')
  rememberAuthorization('opaque-274')
  expect(pendingPluginContext()).toBeNull()
  window.localStorage.setItem(
    'flip.authorizationRequests',
    JSON.stringify([{ handle: 'stored-274', started: Date.now() }]),
  )
  expect(pendingPluginContext()).toBe('/authorize?request_id=stored-274')
  window.localStorage.clear()
})
it('keeps an opaque purchase choice through signup and rejects altered return paths', () => {
  window.localStorage.clear()
  const page = '/billing?purchase_context=opaque-337'
  rememberReturn(page)
  expect(signInDestination(undefined)).toBe(page)
  expect(returnSearch(page)).toBe(
    '?return_to=%2Fbilling%3Fpurchase_context%3Dopaque-337',
  )
  forgetPluginContext('opaque-337')
  expect(signInDestination('/billing')).toBe('/billing')
  for (const unsafe of [
    '/billing?purchase_context=one&purchase_context=two',
    '/billing?purchase_context=bad%20handle',
    '/billing?purchase_context=one&user_id=another',
  ])
    expect(signInDestination(unsafe)).toBe('/billing')
})
it('does not guess between several pending Plugin requests', () => {
  window.localStorage.clear()
  rememberAuthorization('first-274')
  rememberAuthorization('second-274')
  expect(pendingPluginContext()).toBeNull()
  expect(signInDestination('/account')).toBe('/account')
  window.localStorage.clear()
})
it('keeps only a safe return destination in supporting journey links', () => {
  expect(returnSearch('/authorize?request_id=opaque-274')).toBe(
    '?return_to=%2Fauthorize%3Frequest_id%3Dopaque-274',
  )
  expect(returnSearch('/account/sessions?tab=current')).toBe(
    '?return_to=%2Faccount%2Fsessions',
  )
  for (const unsafe of ['//attacker.example', 'https://attacker.example', ''])
    expect(returnSearch(unsafe)).toBe('')
  expect(returnSearch(undefined)).toBe('')
})
describe('emailed action links', () => {
  const token = 'Zm9yLWFuLWVtYWlsZWQtbGluay0yNzQtdG9rZW4tdmFsdWU'
  it('takes the fragment token for its own page and removes it from the address', () => {
    window.history.replaceState(null, '', '/verify-email?from=mail#' + token)
    takeEmailedToken()
    expect(window.location.hash).toBe('')
    expect(window.location.pathname + window.location.search).toBe(
      '/verify-email?from=mail',
    )
    expect(emailedToken('/verify-email')).toBe(token)
    expect(emailedToken('/reset-password')).toBeNull()
    spendEmailedToken()
    expect(emailedToken('/verify-email')).toBeNull()
  })
  it('removes a malformed or retired credential without keeping it', () => {
    for (const [path, fragment] of [
      ['/reset-password', 'not a token'],
      ['/reactivate', token],
    ] as const) {
      window.history.replaceState(null, '', path + '#' + fragment)
      takeEmailedToken()
      expect(window.location.href).not.toContain('#')
      expect(emailedToken(path)).toBeNull()
    }
  })
  it('leaves fragments on ordinary pages alone', () => {
    window.history.replaceState(null, '', '/#pricing')
    takeEmailedToken()
    expect(window.location.hash).toBe('#pricing')
    expect(emailedToken('/')).toBeNull()
  })
})
describe('revisiting a remembered Plugin context', () => {
  const storageKey = 'flip.authorizationRequests'
  const at = (ms: number) => vi.spyOn(Date, 'now').mockReturnValue(ms)
  afterEach(() => {
    vi.restoreAllMocks()
    window.localStorage.clear()
  })

  it('keeps the original deadline when revisited near expiry', () => {
    window.localStorage.clear()
    const start = 1_000_000_000
    at(start)
    rememberAuthorization('opaque-716')
    at(start + 29 * 60_000)
    rememberReturn('/authorize?request_id=opaque-716')
    rememberAuthorization('opaque-716')
    expect(signInDestination('/account')).toBe(
      '/authorize?request_id=opaque-716',
    )
    at(start + 30 * 60_000)
    expect(pendingPluginContext()).toBeNull()
    expect(signInDestination('/account')).toBe('/account')
    rememberAuthorization('opaque-716')
    expect(signInDestination('/account')).toBe('/account')
    expect(signInDestination('/authorize?request_id=opaque-716')).toBe(
      '/history',
    )
  })

  it('keeps valid direct returns ahead of another pending context', () => {
    window.localStorage.clear()
    rememberAuthorization('first-716')
    expect(signInDestination('/authorize?request_id=direct-716')).toBe(
      '/authorize?request_id=direct-716',
    )
  })

  it('does not restart a context the server reported settled', () => {
    window.localStorage.clear()
    rememberConnection('opaque-716')
    forgetPluginContext('opaque-716')
    rememberReturn('/characters/confirm?connection=opaque-716')
    expect(signInDestination('/characters/confirm?connection=opaque-716')).toBe(
      '/history',
    )
    expect(signInDestination('/billing')).toBe('/billing')
    rememberAuthorization('fresh-716')
    expect(signInDestination('/billing')).toBe(
      '/authorize?request_id=fresh-716',
    )
  })

  it('evicts retired contexts before live ones', () => {
    window.localStorage.clear()
    window.localStorage.setItem(
      storageKey,
      JSON.stringify(
        ['a', 'b', 'c', 'd'].map((handle) => ({
          handle,
          started: Date.now() - 31 * 60_000,
        })),
      ),
    )
    rememberAuthorization('live-716')
    rememberAuthorization('other-716')
    forgetPluginContext('other-716')
    expect(pendingPluginContext()).toBe('/authorize?request_id=live-716')
    expect(
      JSON.parse(window.localStorage.getItem(storageKey) ?? '[]'),
    ).toHaveLength(5)
  })

  it('keeps a settled handle retired after its context slots fill', () => {
    const start = 1_000_000_000
    at(start)
    rememberAuthorization('settled-716')
    forgetPluginContext('settled-716')
    for (const handle of ['one', 'two', 'three', 'four', 'five'])
      rememberAuthorization(handle)
    expect(
      JSON.parse(window.localStorage.getItem(storageKey) ?? '[]'),
    ).toHaveLength(5)

    at(start + 31 * 60_000)
    rememberReturn('/authorize?request_id=settled-716')
    expect(pendingPluginContext()).toBeNull()
    expect(signInDestination('/account')).toBe('/account')
  })

  it('keeps an expired handle expired after its context slots fill', () => {
    const start = 1_000_000_000
    at(start)
    rememberAuthorization('expired-716')
    at(start + 31 * 60_000)
    for (const handle of ['one', 'two', 'three', 'four', 'five'])
      rememberAuthorization(handle)
    expect(
      JSON.parse(window.localStorage.getItem(storageKey) ?? '[]'),
    ).toHaveLength(5)

    at(start + 62 * 60_000)
    rememberReturn('/authorize?request_id=expired-716')
    expect(pendingPluginContext()).toBeNull()
    expect(signInDestination('/account')).toBe('/account')
  })
})
