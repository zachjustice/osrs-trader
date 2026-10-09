import { createServer } from 'node:http'
import { expect, fulfill, loadFixtures, paths, test } from './support.js'

// Every /api/** response below is a live server response, recorded by the Go
// e2e journey (e2e/cli_web_authorize_cold_start_test.go) and held to the
// server by that same test. Regenerate it there with -update; never edit it
// by hand.
const fixtures = loadFixtures('authorize-responses')
const logoutResponse = loadFixtures('session-responses').logout
const expiredResponse = loadFixtures('session-responses').me_anonymous
const data = fixtures.preview.body
const account = fixtures.login.body.user
const pending = fixtures.me_pending.body.user

// The page body, apart from the header that names the signed-in Account.
const body = page => page.locator('.shell-body')

const handle = 'opaque-browser-90'
const path = `/authorize?request_id=${handle}`
const origin = 'http://127.0.0.1:5174'

function api(page, { preview = 'preview', me = 'me' } = {}) {
  return page.route('**/api/**', route => {
    const url = new URL(route.request().url())
    if (url.pathname === '/api/auth/authorize/preview') return fulfill(route, fixtures[preview])
    if (url.pathname === '/api/auth/csrf') return fulfill(route, fixtures.csrf)
    if (url.pathname === '/api/me') return fulfill(route, fixtures[me])
    if (url.pathname === '/api/auth/register') return fulfill(route, fixtures.register)
    if (url.pathname === '/api/auth/email/verify') return fulfill(route, fixtures.verify)
    if (url.pathname === '/api/auth/login') return fulfill(route, fixtures.login)
    return route.abort()
  })
}

test('signed-in preview displays the Account and explicit decisions', async ({ page }) => {
  await api(page)
  await page.goto(path)
  await expect(page.getByRole('heading', { name: 'Review this connection' })).toBeVisible()
  await expect(body(page).getByText(data.account.display_name)).toBeVisible()
  await expect(page.getByText(data.device_name)).toBeVisible()
  await expect(page.locator('img')).toHaveCount(0)
  for (const scope of data.scopes) await expect(page.getByText(scope, { exact: true })).toBeVisible()
  await expect(page.getByText(/No access has been granted yet/)).toBeVisible()
  await expect(page.getByRole('button', { name: 'Approve connection' })).toBeEnabled()
  await expect(page.getByRole('button', { name: 'Deny connection' })).toBeEnabled()
  const hasOverflow = await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)
  expect(hasOverflow).toBe(false)
})

test('cold login and registration keep the request through email verification', async ({ page }) => {
  await api(page)
  await page.goto(`/login?return_to=${encodeURIComponent(path)}`)
  await page.getByRole('link', { name: 'Create an Account' }).click()
  await expect(page).toHaveURL(new RegExp(`/register\\?request_id=${handle}$`))
  await page.getByLabel('Display name').fill(account.display_name)
  await page.getByLabel('Email address').fill(account.email)
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Create Account' }).click()
  await expect(page.getByText(/verification link has been sent/)).toBeVisible()
  await page.goto('/verify-email#mail-token')
  await expect(page.getByLabel('Verification token')).toHaveValue('mail-token')
  await expect(page).toHaveURL('http://127.0.0.1:5174/verify-email')
  await page.getByRole('button', { name: 'Verify email' }).click()
  await page.getByRole('link', { name: 'Continue to sign in' }).click()
  await expect(page).toHaveURL(new RegExp('/login\\?return_to='))
  await page.getByLabel('Email address').fill(account.email)
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).toHaveURL(new RegExp(`/authorize\\?request_id=${handle}$`))
  await expect(body(page).getByText(data.account.display_name)).toBeVisible()
})

test('ordinary sign-in returns to the protected account page', async ({ page }) => {
  await api(page)
  await page.goto('/login?return_to=%2Faccount%2Fsessions%3Ftab%3Dcurrent')
  await page.getByLabel('Email address').fill(account.email)
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).toHaveURL('http://127.0.0.1:5174/account/sessions?tab=current')
  await expect(page.getByRole('heading', { name: 'Session security' })).toBeVisible()
})

test('sign-in ignores an unsafe return destination', async ({ page }) => {
  await api(page)
  await page.goto('/login?return_to=https%3A%2F%2Fattacker.example%2Fsteal')
  await page.getByLabel('Email address').fill(account.email)
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page).toHaveURL('http://127.0.0.1:5174/')
})

test('unavailable and pending requests show safe guidance', async ({ page }) => {
  await api(page, { preview: 'preview_unavailable' })
  await page.goto(path)
  await expect(page.getByRole('heading', { name: 'Request unavailable' })).toBeVisible()
  await expect(body(page).getByText(data.account.display_name)).toHaveCount(0)
})

test('pending verification keeps a way back to the request', async ({ page, apiRequests }) => {
  await api(page, { me: 'me_pending' })
  await page.goto(path)
  await expect(page.getByRole('heading', { name: 'Verify your email' })).toBeVisible()
  await expect(body(page).getByText(pending.email)).toBeVisible()
  expect(await page.evaluate(() => JSON.parse(localStorage.getItem('flip.authorizationRequests'))[0].handle)).toBe(handle)
  await expect(page.getByRole('link', { name: 'Enter a verification link' })).toHaveAttribute('href', '/verify-email')
  expect(paths(apiRequests)).not.toContain('/api/auth/authorize/preview')
})

test('a preview that still requires verification shows the same guidance', async ({ page }) => {
  await api(page, { preview: 'preview_pending' })
  await page.goto(path)
  await expect(page.getByRole('heading', { name: 'Verify your email' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Review this connection' })).toHaveCount(0)
})

test('concurrent Plugin requests stay distinct after email verification', async ({ page }) => {
  await api(page, { preview: 'preview_unavailable' })
  for (const request of ['first-handle', 'second-handle']) {
    await page.goto(`/authorize?request_id=${request}`)
    await expect(page.getByRole('heading', { name: 'Request unavailable' })).toBeVisible()
  }
  await page.goto('/verify-email#mail-token')
  await page.getByRole('button', { name: 'Verify email' }).click()
  await expect(page.getByText(/Choose the Plugin request/)).toBeVisible()
  const links = page.getByRole('link', { name: /Request [12]/ })
  await expect(links).toHaveCount(2)
  expect(await links.evaluateAll(anchors => anchors.map(anchor => anchor.getAttribute('href')))).toEqual([
    `/login?return_to=${encodeURIComponent('/authorize?request_id=first-handle')}`,
    `/login?return_to=${encodeURIComponent('/authorize?request_id=second-handle')}`,
  ])
})

// -- the referrer-policy boundary (issue #238) ---------------------------------
// /authorize is the one page served under same-origin, so its native Approve
// and Deny posts carry the browser's real Origin, which the server's CSRF
// check requires; every other page is no-referrer. Crossing that boundary
// loads a document, since a document's policy is the one its shell stated.

const policy = page => page.locator('meta[name="referrer"]').getAttribute('content')
// mark tags the current document; it survives only client-side navigation.
const mark = page => page.evaluate(() => { window.sameDocument = true })
const sameDocument = page => page.evaluate(() => window.sameDocument === true)

// decisions answers each form post with its recorded 303 and keeps both it
// and the request the browser then makes to the Plugin's loopback listener.
// The listener is real: the browser follows a fulfilled redirect without
// routing it. The recorded Location names a placeholder port, so each
// redirect is sent to this listener's port instead.
async function decisions(page) {
  const seen = { posts: [], callbacks: [] }
  const listener = createServer((request, response) => {
    seen.callbacks.push({ url: request.url, headers: request.headers })
    response.end('captured')
  })
  await new Promise(resolve => listener.listen(0, '127.0.0.1', resolve))
  page.on('close', () => listener.close())
  const loopback = `http://127.0.0.1:${listener.address().port}`
  seen.location = decision => fixtures[decision].headers.Location.replace(new URL(fixtures[decision].headers.Location).origin, loopback)
  await page.route('**/api/auth/authorize/*', route => {
    const decision = new URL(route.request().url()).pathname.split('/').pop()
    if (decision !== 'approve' && decision !== 'deny') return route.fallback()
    seen.posts.push(route.request())
    const { status, headers } = fixtures[decision]
    return fulfill(route, { status, headers: { ...headers, Location: seen.location(decision) }, body: null })
  })
  return seen
}

const buttons = { approve: 'Approve connection', deny: 'Deny connection' }

// decide submits one decision and holds both requests to the policy: the
// post, same-origin, carries the browser's own Origin and the page as its
// referrer; the redirect to the Plugin's listener discloses no referrer.
async function decide(page, seen, decision) {
  const stated = await policy(page)
  await expect(page.getByRole('button', { name: buttons[decision] })).toBeEnabled()
  await page.getByRole('button', { name: buttons[decision] }).click()
  await expect(page).toHaveURL(seen.location(decision))
  expect(seen.posts).toHaveLength(1)
  const post = seen.posts[0]
  expect(post.method()).toBe('POST')
  expect(new URL(post.url()).pathname).toBe(`/api/auth/authorize/${decision}`)
  const headers = await post.allHeaders()
  expect(headers.origin, 'the decision post carries the page origin').toBe(origin)
  expect(headers.referer).toBe(`${origin}${path}`)
  expect(stated).toBe('same-origin')
  expect(new URLSearchParams(post.postData())).toEqual(new URLSearchParams({
    request_id: handle, 'gorilla.csrf.Token': fixtures.csrf.body.csrf_token,
  }))
  expect(seen.callbacks).toHaveLength(1)
  expect(seen.callbacks[0].headers.referer, 'the loopback redirect sends a referrer').toBeUndefined()
}

async function signIn(page) {
  await page.getByLabel('Email address').fill(account.email)
  await page.getByLabel('Password').fill('long-enough-password')
  await page.getByRole('button', { name: 'Sign in' }).click()
}

for (const decision of ['approve', 'deny']) {
  test(`a directly opened request can be ${decision === 'approve' ? 'approved' : 'denied'} with the browser's own Origin`, async ({ page }) => {
    await api(page)
    const seen = await decisions(page)
    await page.goto(path)
    await expect(page.getByRole('heading', { name: 'Review this connection' })).toBeVisible()
    await decide(page, seen, decision)
  })

  test(`a request opened signed out can be ${decision === 'approve' ? 'approved' : 'denied'} after sign-in`, async ({ page }) => {
    await api(page)
    const seen = await decisions(page)
    await page.goto(`/login?return_to=${encodeURIComponent(path)}`)
    expect(await policy(page)).toBe('no-referrer')
    await mark(page)
    await signIn(page)
    await expect(page).toHaveURL(`${origin}${path}`)
    await expect(page.getByRole('heading', { name: 'Review this connection' })).toBeVisible()
    const loaded = await sameDocument(page) === false
    const referrer = await page.evaluate(() => document.referrer)
    await decide(page, seen, decision)
    expect(loaded, 'sign-in completion loads the authorization document').toBe(true)
    expect(referrer).toBe('')
    // Back crosses each document under its own policy.
    await page.goBack()
    await expect(page).toHaveURL(`${origin}${path}`)
    expect(await policy(page)).toBe('same-origin')
    await page.goBack()
    await expect(page).toHaveURL(`${origin}/login?return_to=${encodeURIComponent(path)}`)
    expect(await policy(page)).toBe('no-referrer')
  })
}

test('leaving authorization restores no-referrer, and back restores same-origin', async ({ page }) => {
  await api(page)
  const seen = await decisions(page)
  await page.goto(path)
  await expect(page.getByRole('heading', { name: 'Review this connection' })).toBeVisible()
  await mark(page)
  const requests = []
  page.on('request', request => requests.push(request))
  await page.getByRole('navigation', { name: 'Account pages' }).getByRole('link', { name: 'Account' }).click()
  await expect(page).toHaveURL(`${origin}/account`)
  await expect(page.getByRole('heading', { name: 'Account settings' })).toBeVisible()
  expect(await sameDocument(page), 'leaving authorization loads a document').toBe(false)
  expect(await policy(page)).toBe('no-referrer')
  expect(await page.evaluate(() => document.referrer), 'the next document learns where it came from').toBe('')
  expect(requests.length).toBeGreaterThan(0)
  for (const request of requests) {
    expect((await request.allHeaders()).referer ?? '', `${request.url()} sends a referrer`).toBe('')
  }

  // Within one policy, navigation stays in the document.
  await mark(page)
  await page.getByRole('navigation', { name: 'Account pages' }).getByRole('link', { name: 'Devices' }).click()
  await expect(page).toHaveURL(`${origin}/account/devices`)
  expect(await sameDocument(page)).toBe(true)

  await page.goBack()
  await expect(page).toHaveURL(`${origin}/account`)
  expect(await sameDocument(page)).toBe(true)
  await page.goBack()
  await expect(page).toHaveURL(`${origin}${path}`)
  await expect(page.getByRole('heading', { name: 'Review this connection' })).toBeVisible()
  await decide(page, seen, 'approve')
})

test('logging out of authorization ends the session, then loads sign-in under no-referrer', async ({ page, apiRequests }) => {
  await api(page)
  await page.route('**/api/auth/logout', route => fulfill(route, logoutResponse))
  await page.goto(path)
  await expect(page.getByRole('heading', { name: 'Review this connection' })).toBeVisible()
  await mark(page)
  await page.getByRole('button', { name: 'Log out' }).click()
  await expect(page).toHaveURL(`${origin}/login`)
  await expect(page.getByRole('button', { name: 'Sign in' })).toBeVisible()
  expect(await sameDocument(page)).toBe(false)
  expect(await policy(page)).toBe('no-referrer')
  const logout = apiRequests.find(request => new URL(request.url()).pathname === '/api/auth/logout')
  expect(logout, 'the logout request is sent').toBeTruthy()
  expect(logout.failure(), 'the logout request completes before the document changes').toBe(null)
  expect((await logout.response()).status()).toBe(logoutResponse.status)
})

test('an expired session on authorization replaces it with sign-in', async ({ page }) => {
  await api(page)
  await page.route('**/api/me', route => fulfill(route, expiredResponse))
  await page.goto('/forgot-password')
  await page.goto(path)
  await expect(page).toHaveURL(`${origin}/login?return_to=${encodeURIComponent(path)}`)
  await expect(page.getByRole('button', { name: 'Sign in' })).toBeVisible()
  expect(await policy(page)).toBe('no-referrer')
  await page.goBack()
  await expect(page).toHaveURL(`${origin}/forgot-password`)
})
