import { expect, fulfill, held, loadFixtures, paths, test } from './support.js'

// The routed, authenticated app shell (issue #184). Every /api/** response is
// a live server response recorded by e2e/cli_web_session_shell_test.go
// (session-responses.json) or e2e/cli_web_authorize_cold_start_test.go
// (authorize-responses.json); see support.js.
const fixtures = loadFixtures('session-responses')
const authorize = loadFixtures('authorize-responses')
const me = fixtures.me.body.user
const other = fixtures.me_other.body.user
const pending = fixtures.me_pending.body.user

const header = page => page.locator('header.masthead')
const body = page => page.locator('.shell-body')
const origin = 'http://127.0.0.1:5174'

// api answers each API path from the named fixtures; answers may be changed
// mid-test, and a function answers with its own route handling.
function api(page, answers = {}) {
  const current = { '/api/me': fixtures.me, '/api/auth/csrf': fixtures.csrf, '/api/auth/login': fixtures.login, '/api/auth/logout': fixtures.logout, ...answers }
  page.route('**/api/**', route => {
    const answer = current[new URL(route.request().url()).pathname]
    if (!answer) return route.abort()
    return typeof answer === 'function' ? answer(route) : fulfill(route, answer)
  })
  return current
}

async function signIn(page) {
  await page.getByLabel('Email address').fill(me.email)
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Sign in' }).click()
}

test('anonymous direct navigation to each protected page ends on sign-in with a safe return path', async ({ page, apiRequests }) => {
  api(page, { '/api/me': fixtures.me_anonymous })
  for (const [target, returnTo] of [['/', '/'], ['/account?tab=profile', '/account?tab=profile'], ['/account/sessions', '/account/sessions']]) {
    await page.goto(target)
    await expect(page).toHaveURL(`${origin}/login?return_to=${encodeURIComponent(returnTo)}`)
    await expect(page.getByRole('heading', { name: 'Sign in to continue' })).toBeVisible()
  }
  expect(paths(apiRequests).every(path => path === '/api/me')).toBe(true)
})

test('the header names the signed-in Account as text and links its pages', async ({ page }) => {
  api(page)
  await page.goto('/account')
  await expect(body(page).getByRole('heading', { name: 'Account settings' })).toBeVisible()
  await expect(header(page).getByText(me.display_name, { exact: true })).toBeVisible()
  await expect(header(page).getByText(me.email, { exact: true })).toBeVisible()
  await expect(header(page).locator('b[onmouseover]')).toHaveCount(0)
  await expect(header(page).getByRole('button', { name: 'Log out' })).toBeVisible()
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)
  expect(overflow).toBe(false)
})

test('client-side navigation re-resolves the Account before each protected page', async ({ page, apiRequests }) => {
  const answers = api(page)
  await page.goto('/account')
  await expect(body(page).getByRole('heading', { name: 'Account settings' })).toBeVisible()
  await page.evaluate(() => { window.sameDocument = true })

  await header(page).getByRole('link', { name: 'Sessions' }).click()
  await expect(page).toHaveURL(`${origin}/account/sessions`)
  await expect(body(page).getByRole('heading', { name: 'Session security' })).toBeVisible()
  expect(paths(apiRequests).filter(path => path === '/api/me')).toHaveLength(2)

  answers['/api/me'] = fixtures.me_anonymous
  await header(page).getByRole('link', { name: 'Workspace', exact: true }).click()
  await expect(page).toHaveURL(`${origin}/login?return_to=${encodeURIComponent('/')}`)
  await expect(header(page).getByText(me.email)).toHaveCount(0)
  expect(await page.evaluate(() => window.sameDocument)).toBe(true)

  await page.goBack()
  await expect(page).toHaveURL(`${origin}/account/sessions`)
  await expect(page).toHaveURL(/\/login\?return_to=%2Faccount%2Fsessions$/)
})

test('a previous page never exposes its Account while the next page checks sign-in', async ({ page }) => {
  const answers = api(page)
  await page.goto('/account')
  await expect(header(page).getByText(me.email)).toBeVisible()

  const nextIdentity = held(fixtures.me_other)
  answers['/api/me'] = nextIdentity.handle
  await header(page).getByRole('link', { name: 'Sessions' }).click()
  await nextIdentity.reached
  await expect(body(page).getByRole('heading', { name: 'Loading' })).toBeVisible()
  await expect(header(page).getByText(me.email)).toHaveCount(0)
  await expect(header(page).getByText(me.display_name)).toHaveCount(0)

  nextIdentity.release()
  await expect(header(page).getByText(other.email)).toBeVisible()
})

test('an older /api/me response cannot replace a newer navigation result', async ({ page }) => {
  const answers = api(page)
  await page.goto('/account')
  await expect(body(page).getByRole('heading', { name: 'Account settings' })).toBeVisible()

  const older = held(fixtures.me_other)
  const newer = held(fixtures.me)
  let requests = 0
  answers['/api/me'] = route => (++requests === 1 ? older.handle(route) : newer.handle(route))

  await header(page).getByRole('link', { name: 'Sessions' }).click()
  await older.reached
  await expect(body(page).getByRole('heading', { name: 'Loading' })).toBeVisible()

  await page.goBack()
  await newer.reached
  newer.release()
  await expect(page).toHaveURL(`${origin}/account`)
  await expect(body(page).getByRole('heading', { name: 'Account settings' })).toBeVisible()

  older.release()
  await expect(body(page).getByRole('heading', { name: 'Account settings' })).toBeVisible()
  await expect(header(page).getByText(me.email)).toBeVisible()
  await expect(header(page).getByText(other.email)).toHaveCount(0)
})

test('a pending Account reaches Account pages but not the verified workspace', async ({ page }) => {
  api(page, { '/api/me': fixtures.me_pending })
  await page.goto('/account')
  await expect(body(page).getByRole('heading', { name: 'Account settings' })).toBeVisible()
  await header(page).getByRole('link', { name: 'Workspace', exact: true }).click()
  await expect(page).toHaveURL(`${origin}/`)
  await expect(body(page).getByRole('heading', { name: 'Verify your email' })).toBeVisible()
  await expect(body(page).getByText(pending.email)).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Trading workspace' })).toHaveCount(0)

  await page.goto('/')
  await expect(body(page).getByRole('heading', { name: 'Verify your email' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Trading workspace' })).toHaveCount(0)
})

test('no personal request is sent before /api/me resolves', async ({ page, apiRequests }) => {
  const identity = held(authorize.me)
  api(page, {
    '/api/me': identity.handle,
    '/api/auth/authorize/preview': authorize.preview,
  })
  await page.goto('/authorize?request_id=opaque-session-184')
  await identity.reached
  await expect(body(page).getByRole('heading', { name: 'Loading' })).toBeVisible()
  expect(paths(apiRequests)).toEqual(['/api/me'])
  identity.release()
  await expect(body(page).getByRole('heading', { name: 'Review this connection' })).toBeVisible()
  expect(paths(apiRequests).slice(0, 2)).toEqual(['/api/me', '/api/auth/authorize/preview'])
})

test('logout clears the Account before the server replies and returns to sign-in without a return path', async ({ page, apiRequests }) => {
  const logout = held(fixtures.logout)
  api(page, { '/api/auth/logout': logout.handle })
  await page.goto('/account/sessions')
  await expect(header(page).getByText(me.email)).toBeVisible()

  await header(page).getByRole('button', { name: 'Log out' }).click()
  await logout.reached
  await expect(page).toHaveURL(`${origin}/login`)
  await expect(page.getByRole('heading', { name: 'Sign in to continue' })).toBeVisible()
  const text = await page.evaluate(() => document.body.innerText)
  expect(text).not.toContain(me.email)
  expect(text).not.toContain('Session security')
  await expect(page.getByRole('button', { name: 'Log out' })).toHaveCount(0)
  logout.release()

  const sent = apiRequests.find(request => new URL(request.url()).pathname === '/api/auth/logout')
  expect(sent.method()).toBe('POST')
  expect(await sent.headerValue('x-csrf-token')).toBe(fixtures.csrf.body.csrf_token)
})

test('logout works from the keyboard', async ({ page }) => {
  api(page)
  await page.goto('/account')
  await header(page).getByRole('button', { name: 'Log out' }).focus()
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL(`${origin}/login`)
  await expect(header(page).getByText(me.email)).toHaveCount(0)
})

test('a 401 from any request clears the Account and returns to sign-in with the current path', async ({ page }) => {
  api(page, { '/api/me': authorize.me, '/api/auth/authorize/preview': fixtures.me_anonymous })
  await page.goto('/authorize?request_id=expired-184')
  await expect(page).toHaveURL(`${origin}/login?return_to=${encodeURIComponent('/authorize?request_id=expired-184')}`)
  await expect(page.getByRole('heading', { name: 'Sign in to continue' })).toBeVisible()
  expect(await page.evaluate(() => document.body.innerText)).not.toContain(authorize.me.body.user.email)
})

test('a CSRF rejection is retried once with a fresh token', async ({ page, apiRequests }) => {
  let attempts = 0
  api(page, { '/api/auth/login': route => fulfill(route, ++attempts === 1 ? fixtures.csrf_rejected : fixtures.login) })
  await page.goto('/login?return_to=%2Faccount')
  await signIn(page)
  await expect(page).toHaveURL(`${origin}/account`)
  await expect(body(page).getByRole('heading', { name: 'Account settings' })).toBeVisible()
  expect(paths(apiRequests).filter(path => path === '/api/auth/csrf')).toHaveLength(2)
  expect(paths(apiRequests).filter(path => path === '/api/auth/login')).toHaveLength(2)
})

test('a second CSRF rejection is reported, not retried again', async ({ page, apiRequests }) => {
  api(page, { '/api/auth/login': fixtures.csrf_rejected })
  await page.goto('/login')
  await signIn(page)
  await expect(page.getByText(/could not be confirmed/)).toBeVisible()
  expect(paths(apiRequests).filter(path => path === '/api/auth/login')).toHaveLength(2)
  await expect(page).toHaveURL(`${origin}/login`)
})

test('a wrong password stays on sign-in with the server message', async ({ page }) => {
  api(page, { '/api/auth/login': fixtures.login_invalid })
  await page.goto('/login?return_to=%2Faccount')
  await signIn(page)
  await expect(page.getByText(fixtures.login_invalid.body.detail)).toBeVisible()
  await expect(page).toHaveURL(`${origin}/login?return_to=%2Faccount`)
})

test('a different Account replaces the previous one entirely', async ({ page }) => {
  const answers = api(page)
  await page.goto('/account')
  await expect(header(page).getByText(me.email)).toBeVisible()
  answers['/api/me'] = fixtures.me_other
  await header(page).getByRole('link', { name: 'Sessions' }).click()
  await expect(header(page).getByText(other.email)).toBeVisible()
  await expect(header(page).getByText(other.display_name)).toBeVisible()
  expect(await page.evaluate(() => document.body.innerText)).not.toContain(me.email)
})

test('an unreachable or unreadable /api/me is an error, not a sign-out', async ({ page }) => {
  const answers = api(page, { '/api/me': route => route.abort('internetdisconnected') })
  await page.goto('/account')
  await expect(body(page).getByRole('heading', { name: 'Unable to check your sign-in' })).toBeVisible()
  await expect(body(page).getByText(/could not be reached/)).toBeVisible()
  await expect(page).toHaveURL(`${origin}/account`)

  answers['/api/me'] = { status: 200, body: { ...fixtures.me.body, user: undefined } }
  await body(page).getByRole('button', { name: 'Try again' }).click()
  await expect(body(page).getByText(/could not read/)).toBeVisible()
  await expect(header(page).getByText(me.email)).toHaveCount(0)

  answers['/api/me'] = route => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(fixtures.me.body).slice(0, -1) })
  await body(page).getByRole('button', { name: 'Try again' }).click()
  await expect(body(page).getByText(/could not read/)).toBeVisible()
  await expect(page).toHaveURL(`${origin}/account`)

  answers['/api/me'] = fixtures.me
  await body(page).getByRole('button', { name: 'Try again' }).click()
  await expect(body(page).getByRole('heading', { name: 'Account settings' })).toBeVisible()

  answers['/api/me'] = route => route.abort('internetdisconnected')
  await header(page).getByRole('link', { name: 'Sessions' }).click()
  await expect(body(page).getByRole('heading', { name: 'Unable to check your sign-in' })).toBeVisible()
  await expect(header(page).getByText(me.email)).toHaveCount(0)
})

test('unknown page paths render the not-found view without asking who is signed in', async ({ page, apiRequests }) => {
  api(page)
  await page.goto('/no-such-page')
  await expect(page.getByRole('heading', { name: 'Page not found' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Log out' })).toHaveCount(0)
  expect(apiRequests).toHaveLength(0)

  await page.getByRole('link', { name: 'Go to the workspace' }).focus()
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL(`${origin}/`)
  await expect(body(page).getByRole('heading', { name: 'Trading workspace' })).toBeVisible()
})
