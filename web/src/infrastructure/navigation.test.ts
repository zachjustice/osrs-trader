import { expect, it } from 'vitest'
import { signInDestination, rememberAuthorization } from './navigation'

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
