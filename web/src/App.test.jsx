// @vitest-environment jsdom
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import App from './App.jsx'

const handle = 'opaque-request-90'
const preview = {
  account: { display_name: 'Operator One', email: 'one@example.com' },
  device_name: '<img src=x onerror=alert(1)>',
  scopes: ['offers:read', 'profile:read'],
  expires_at_ms: 1800000000000,
  device_hint: 'reauthorization',
}
function navigate(path) { history.replaceState(null, '', path) }
function response(body, status = 200, headers = {}) {
  return { ok: status >= 200 && status < 300, status, headers: { get: key => headers[key] || null }, json: async () => body }
}
beforeEach(() => { const values = new Map(); vi.stubGlobal('localStorage', { getItem: key => values.get(key) ?? null, setItem: (key, value) => values.set(key, value), clear: () => values.clear() }); vi.stubGlobal('fetch', vi.fn()); navigate('/') })
afterEach(() => { cleanup(); vi.unstubAllGlobals() })

test('signed-in browser shows preview and explicit decision forms', async () => {
  navigate(`/authorize?request_id=${handle}`)
  fetch.mockImplementation(async path => response(path === '/api/auth/csrf' ? { csrf_token: 'csrf' } : preview))
  const { container } = render(<App />)
  expect(await screen.findByText('Operator One')).toBeTruthy()
  expect(screen.getByText('one@example.com')).toBeTruthy()
  expect(screen.getByText(preview.device_name)).toBeTruthy()
  expect(container.querySelector('img')).toBeNull()
  expect(screen.getByText('offers:read')).toBeTruthy()
  expect(screen.getByText(/reconnect a device/)).toBeTruthy()
  expect(screen.getByText(/No access has been granted yet/)).toBeTruthy()
  await waitFor(() => expect(screen.getByRole('button', { name: 'Approve connection' }).disabled).toBe(false))
  expect(screen.getByRole('button', { name: 'Deny connection' })).toBeTruthy()
  expect([...container.querySelectorAll('.decision-actions form')].map(form => form.getAttribute('action'))).toEqual(['/api/auth/authorize/approve', '/api/auth/authorize/deny'])
  expect([...container.querySelectorAll('input[name="request_id"]')].map(input => input.value)).toEqual([handle, handle])
  expect(fetch).toHaveBeenCalledWith(`/api/auth/authorize/preview?request_id=${handle}`, expect.any(Object))
  expect(JSON.parse(localStorage.getItem('flip.authorizationRequests'))[0].handle).toBe(handle)
})

test('cold login keeps only the request handle through registration', () => {
  navigate(`/login?return_to=${encodeURIComponent(`/authorize?request_id=${handle}`)}`)
  render(<App />)
  expect(screen.getByRole('link', { name: 'Create an Account' }).getAttribute('href')).toBe(`/register?request_id=${handle}`)
  expect(JSON.parse(localStorage.getItem('flip.authorizationRequests'))[0].handle).toBe(handle)
})

test('registration and email verification return to the same request', async () => {
  navigate(`/register?request_id=${handle}`)
  fetch.mockImplementation(async path => response(path === '/api/auth/csrf' ? { csrf_token: 'csrf' } : { message: 'Sent' }, path === '/api/auth/register' ? 202 : 200))
  const { unmount } = render(<App />)
  fireEvent.change(screen.getByLabelText('Display name'), { target: { value: 'New Operator' } })
  fireEvent.change(screen.getByLabelText('Email address'), { target: { value: 'new@example.com' } })
  fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'long-enough-password' } })
  fireEvent.submit(screen.getByRole('button', { name: 'Create Account' }).closest('form'))
  expect(await screen.findByText(/verification link has been sent/)).toBeTruthy()
  expect(fetch).toHaveBeenCalledWith('/api/auth/register', expect.objectContaining({ body: JSON.stringify({ display_name: 'New Operator', email: 'new@example.com', password: 'long-enough-password' }) }))
  unmount()
  navigate('/verify-email#mailbox-token')
  render(<App />)
  await waitFor(() => expect(location.hash).toBe(''))
  expect(screen.getByLabelText('Verification token').value).toBe('mailbox-token')
  fireEvent.submit(screen.getByRole('button', { name: 'Verify email' }).closest('form'))
  expect(await screen.findByText(/Your email is verified/)).toBeTruthy()
  expect(screen.getByRole('link', { name: 'Continue to sign in' }).getAttribute('href')).toBe(`/login?return_to=${encodeURIComponent(`/authorize?request_id=${handle}`)}`)
})

test('unavailable and rate limited requests have useful, safe states', async () => {
  navigate(`/authorize?request_id=${handle}`)
  fetch.mockResolvedValueOnce(response({ code: 'authorization_unavailable', detail: 'unavailable' }, 404))
  const first = render(<App />)
  expect(await screen.findByText('Request unavailable')).toBeTruthy()
  expect(screen.queryByText('Operator One')).toBeNull()
  first.unmount()
  fetch.mockResolvedValueOnce(response({ code: 'rate_limited', detail: 'limited' }, 429, { 'Retry-After': '42' }))
  render(<App />)
  expect(await screen.findByText(/Try again in 42 seconds/)).toBeTruthy()
})

test('pending verification keeps the handle and gives a verification route', async () => {
  navigate(`/authorize?request_id=${handle}`)
  fetch.mockImplementation(async path => response(path === '/api/me' ? { user: { email: 'pending@example.com' } } : { code: 'email_verification_required' }, path === '/api/me' ? 200 : 403))
  render(<App />)
  expect(await screen.findByText('Verify your email')).toBeTruthy()
  expect(screen.getByText('pending@example.com')).toBeTruthy()
  expect(screen.getByRole('link', { name: 'Enter a verification link' }).getAttribute('href')).toBe('/verify-email')
  expect(JSON.parse(localStorage.getItem('flip.authorizationRequests'))[0].handle).toBe(handle)
})

test('concurrent Plugin requests stay distinct after email verification', async () => {
  fetch.mockImplementation(async path => response(path === '/api/auth/csrf' ? { csrf_token: 'csrf' } : { code: 'authorization_unavailable' }, path.startsWith('/api/auth/authorize/preview?') ? 404 : 200))
  navigate('/authorize?request_id=first-handle')
  const first = render(<App />)
  expect(await screen.findByText('Request unavailable')).toBeTruthy()
  first.unmount()
  navigate('/authorize?request_id=second-handle')
  const second = render(<App />)
  expect(await screen.findByText('Request unavailable')).toBeTruthy()
  second.unmount()
  navigate('/verify-email#mail-token')
  render(<App />)
  fireEvent.submit(screen.getByRole('button', { name: 'Verify email' }).closest('form'))
  expect(await screen.findByText(/Choose the Plugin request/)).toBeTruthy()
  const links = screen.getAllByRole('link', { name: /Request [12]/ })
  expect(links.map(link => link.getAttribute('href'))).toEqual([
    `/login?return_to=${encodeURIComponent('/authorize?request_id=first-handle')}`,
    `/login?return_to=${encodeURIComponent('/authorize?request_id=second-handle')}`,
  ])
})
