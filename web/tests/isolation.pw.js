import { alpha, bravo, fixtures, isVerifiedOnly, marks, mockServer, pending, rendered, signIn } from './accounts.js'
import { expect, paths, test } from './support.js'

// Issue #194: the finished app keeps Accounts apart and keeps secrets out of
// the browser. Every answer is a live server response for Account A, B or a
// pending Account (accounts.js); what only the server can show -- real
// cookies, redirects and headers -- is pinned by
// e2e/cli_web_account_isolation_test.go.

const origin = 'http://127.0.0.1:5174'
const header = page => page.locator('header.masthead')
const body = page => page.locator('.shell-body')
const nav = (page, name) => header(page).getByRole('link', { name, exact: true })
const settled = page => expect(body(page).getByRole('heading', { name: 'Loading', exact: true })).toHaveCount(0)

// expectNone fails if anything of an Account's marks is anywhere in the
// document, or if its theme is still applied.
async function expectNone(page, account) {
  const html = await rendered(page)
  for (const mark of marks[account === alpha ? 'alpha' : 'bravo']) expect(html, `the page still shows ${mark}`).not.toContain(mark)
  const theme = account.reads['/api/preferences'].body.display.theme
  expect(await page.evaluate(() => document.documentElement.dataset.theme ?? null)).not.toBe(theme)
}

// views are every personal page, how to open it from the header, and what
// shows that it holds a given Account's data.
const views = [
  { name: 'workspace', path: '/', open: page => nav(page, 'Workspace').click(),
    ready: (page, account) => expect(body(page).getByText(`Preferences version ${account.reads['/api/preferences'].body.version}`)).toBeVisible() },
  { name: 'history', path: '/history', open: page => nav(page, 'History').click(),
    ready: async (page, account) => {
      await expect(body(page).getByText(account.reads['/api/offers'].body[0].uuid, { exact: true })).toBeVisible()
      await expect(body(page).locator('.refresh-status')).toHaveText('All views refreshed.')
    } },
  { name: 'settings', path: '/settings', open: page => nav(page, 'Settings').click(),
    ready: (page, account) => expect(page.locator('#settings-timezone')).toHaveValue(account.reads['/api/preferences'].body.display.timezone) },
  { name: 'account', path: '/account', open: page => nav(page, 'Account').click(),
    ready: (page, account) => expect(body(page).locator('.account-facts')).toContainText(account.user.email) },
  { name: 'profile', path: '/account/profile', open: async page => { await nav(page, 'Account').click(); await body(page).getByRole('link', { name: 'Display name' }).click() },
    ready: (page, account) => expect(body(page).getByLabel('Display name')).toHaveValue(account.user.display_name) },
  { name: 'sessions', path: '/account/sessions', open: page => nav(page, 'Sessions').click(),
    ready: (page, account) => expect(body(page).getByRole('heading', { name: account.reads['/api/devices'].body.devices[0].name })).toBeVisible() },
  { name: 'devices', path: '/account/devices', open: page => nav(page, 'Devices').click(),
    ready: (page, account) => expect(body(page).getByRole('heading', { name: account.reads['/api/devices'].body.devices[0].name })).toBeVisible() },
]

async function runRecommendation(page) {
  const form = page.getByRole('form', { name: 'Request Recommendations' })
  await form.getByLabel('Spendable gold').fill('10000000')
  await form.getByLabel('Active Offers').fill('[]')
  await form.getByLabel('Free Slots').fill('8')
  await form.getByRole('button', { name: 'Get Recommendations' }).click()
}

async function lookUpQuote(page) {
  const form = page.getByRole('form', { name: 'Look up a Quote' })
  await form.getByLabel('Quote item id').fill('557')
  await form.getByLabel('Quote gold').fill('10000000')
  await form.getByLabel('Quote live Offers').fill('[]')
  await form.getByLabel('Quote Slots').fill('8')
  await form.getByRole('button', { name: 'Look up Quote' }).click()
}

async function logOut(page) {
  await header(page).getByRole('button', { name: 'Log out' }).click()
  await expect(page).toHaveURL(`${origin}/login`)
}

test('after A logs out and B signs in, every view is B\'s, and back and forward never restore A', async ({ page }) => {
  mockServer(page)
  await page.goto('/login')
  await signIn(page, alpha)
  for (const view of views) {
    await view.open(page)
    await expect(page).toHaveURL(`${origin}${view.path}`)
    await view.ready(page, alpha)
    if (view.name === 'workspace') {
      await runRecommendation(page)
      await expect(body(page).getByRole('heading', { name: marks.alpha[4] })).toBeVisible()
      await lookUpQuote(page)
      await expect(body(page).locator('.quote-result h3')).toContainText('Earth rune')
    }
    if (view.name === 'history') {
      await body(page).getByRole('button', { name: '7 days' }).click()
      await body(page).getByLabel(/^Item/).fill('Water rune')
      await body(page).getByRole('button', { name: 'Apply item' }).click()
      await view.ready(page, alpha)
    }
  }
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark')

  await logOut(page)
  await expectNone(page, alpha)
  await signIn(page, bravo)
  await expect(header(page)).toContainText(bravo.user.email)
  for (const view of views) {
    await view.open(page)
    await view.ready(page, bravo)
    await expectNone(page, alpha)
  }
  // A's history filters stayed with A.
  await nav(page, 'History').click()
  await expect(body(page).getByRole('button', { name: 'All', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await expect(body(page).getByLabel(/^Item/)).toHaveValue('')

  // Every history entry, A's included, now renders only B -- or sign-in.
  const entries = await page.evaluate(() => history.length)
  for (let step = 1; step < entries; step++) {
    await page.goBack()
    await settled(page)
    await expectNone(page, alpha)
  }
  for (let step = 1; step < entries; step++) {
    await page.goForward()
    await settled(page)
    await expectNone(page, alpha)
  }
  await expect(header(page)).toContainText(bravo.user.email)
})

test('a page put into the back/forward cache keeps nothing of its Account', async ({ page }) => {
  const server = mockServer(page, { signedIn: alpha })
  await page.goto('/account/devices')
  await views[6].ready(page, alpha)
  await page.evaluate(() => dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })))
  await expectNone(page, alpha)

  server.signedIn = bravo
  await page.evaluate(() => dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })))
  await views[6].ready(page, bravo)
  await expectNone(page, alpha)
})

// Each case holds A's answers for one personal view at the browser boundary,
// then logs out, signs B in, and releases them.
const delayed = [
  { name: 'preferences', holds: path => path === '/api/preferences', start: () => {} },
  { name: 'history', holds: path => ['/api/offers', '/api/flips', '/api/timeseries', '/api/top-items'].includes(path),
    start: page => nav(page, 'History').click() },
  { name: 'settings preferences', holds: path => path === '/api/preferences', start: page => nav(page, 'Settings').click() },
  { name: 'Recommendation and Quote', holds: path => path === '/api/recommendations' || path.startsWith('/api/quote/'),
    start: async page => { await views[0].ready(page, alpha); await runRecommendation(page); await lookUpQuote(page) } },
  { name: 'sessions', holds: path => path === '/api/sessions', start: page => nav(page, 'Sessions').click() },
  { name: 'devices', holds: path => path === '/api/devices' || path === '/api/sessions', start: page => nav(page, 'Devices').click() },
]

for (const kind of delayed) {
  test(`A's delayed ${kind.name} responses cannot reach B`, async ({ page }) => {
    const server = mockServer(page)
    const failed = []
    page.on('requestfailed', request => failed.push(request))
    server.hold = (request, who) => who === alpha && kind.holds(new URL(request.url()).pathname)
    await page.goto('/login')
    await signIn(page, alpha)
    await expect(header(page)).toContainText(alpha.user.email)
    await kind.start(page)
    await expect.poll(() => server.held.length).toBeGreaterThan(0)

    await logOut(page)
    await signIn(page, bravo)
    await views[0].ready(page, bravo)
    const released = await server.release()
    expect(released.every(({ who }) => who === alpha)).toBe(true)
    // A's requests were cancelled when A's generation ended.
    expect(released.every(({ request }) => failed.includes(request))).toBe(true)
    await page.evaluate(() => new Promise(resolve => setTimeout(resolve, 250)))

    await expectNone(page, alpha)
    await expect(body(page).getByRole('alert')).toHaveCount(0)
    await expect(body(page).getByText(/cancelled/i)).toHaveCount(0)
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
    for (const view of views) {
      await view.open(page)
      await view.ready(page, bravo)
      await expectNone(page, alpha)
    }
  })
}

test('on the history page, the first 401 clears it, cancels the other reads, and no later success renders', async ({ page }) => {
  const server = mockServer(page)
  await page.goto('/login')
  await signIn(page, alpha)
  await nav(page, 'History').click()
  await views[1].ready(page, alpha)
  const failed = []
  page.on('requestfailed', request => failed.push(request))

  server.hold = (request, who) => who === alpha && ['/api/offers', '/api/flips', '/api/timeseries', '/api/top-items'].includes(new URL(request.url()).pathname)
  await body(page).getByRole('button', { name: 'Refresh', exact: true }).click()
  await expect.poll(() => server.held.length).toBe(4)
  const [first, ...rest] = server.held.splice(0)
  await first.reply(fixtures.me_anonymous)

  await expect(page).toHaveURL(`${origin}/login?return_to=${encodeURIComponent('/history')}`)
  await expectNone(page, alpha)
  await expect.poll(() => rest.every(({ request }) => failed.includes(request))).toBe(true)
  for (const held of rest) await held.reply()
  await page.evaluate(() => new Promise(resolve => setTimeout(resolve, 250)))
  await expect(page).toHaveURL(`${origin}/login?return_to=${encodeURIComponent('/history')}`)
  await expectNone(page, alpha)
})

test('on the trading page, the first 401 clears it, cancels the other requests, and no later success renders', async ({ page }) => {
  const server = mockServer(page)
  await page.goto('/login')
  await signIn(page, alpha)
  await views[0].ready(page, alpha)
  const failed = []
  page.on('requestfailed', request => failed.push(request))

  server.hold = (request, who) => who === alpha && (new URL(request.url()).pathname === '/api/recommendations' || new URL(request.url()).pathname.startsWith('/api/quote/'))
  await runRecommendation(page)
  await lookUpQuote(page)
  await expect.poll(() => server.held.length).toBe(2)
  const [run, quote] = server.held.splice(0)
  server.hold = () => false
  await quote.reply(fixtures.me_anonymous)

  await expect(page).toHaveURL(`${origin}/login?return_to=${encodeURIComponent('/')}`)
  await expectNone(page, alpha)
  await expect.poll(() => failed.includes(run.request)).toBe(true)

  // Even the same Account, signed in again, is a new generation: the old
  // run's success never renders in it.
  await signIn(page, alpha)
  await views[0].ready(page, alpha)
  await run.reply()
  await page.evaluate(() => new Promise(resolve => setTimeout(resolve, 250)))
  await expect(body(page).getByRole('heading', { name: marks.alpha[4] })).toHaveCount(0)
  await expect(body(page).getByRole('form', { name: 'Request Recommendations' }).getByLabel('Spendable gold')).toHaveValue('')
})

test('a pending Account manages itself, sees verification guidance elsewhere, and asks for nothing it would be denied', async ({ page, apiRequests }) => {
  const server = mockServer(page)
  const denied = []
  page.on('response', response => { if (response.status() === 403) denied.push(response.url()) })
  await page.goto('/login')
  await signIn(page, pending)
  await expect(header(page)).toContainText(pending.user.email)

  // Dashboard data, preferences, Recommendations, Quotes and device approval.
  for (const path of ['/', '/history', '/settings']) {
    await page.goto(path)
    await expect(body(page).getByRole('heading', { name: 'Verify your email' })).toBeVisible()
    await expect(body(page).getByText(pending.user.email)).toBeVisible()
    await expect(body(page).getByRole('link', { name: 'Enter a verification link' })).toBeVisible()
  }
  await page.goto('/authorize?request_id=opaque-request-handle')
  await expect(body(page).getByRole('heading', { name: 'Verify your email' })).toBeVisible()
  await expect(body(page).getByRole('button', { name: 'Approve connection' })).toHaveCount(0)

  // Identity and resend.
  await page.goto('/')
  await expect(header(page)).toContainText(pending.user.email)
  await body(page).getByRole('button', { name: 'Resend verification email' }).click()
  await expect(body(page).getByText(fixtures.resend_pending.body.message)).toBeVisible()

  // Profile, email, sessions and devices.
  await nav(page, 'Account').click()
  await expect(body(page).getByText('Pending verification')).toBeVisible()
  await body(page).getByRole('link', { name: 'Display name' }).click()
  await body(page).getByLabel('Display name').fill(fixtures.profile_pending.body.user.display_name)
  await body(page).getByRole('button', { name: 'Save display name' }).click()
  await expect(body(page).getByText('Your display name was updated.')).toBeVisible()
  await expect(header(page)).toContainText(fixtures.profile_pending.body.user.display_name)

  await page.goto('/account/email')
  await body(page).getByLabel('New email address').fill('pending-194-new@example.com')
  await body(page).getByLabel('Current password').fill('a long enough password 194')
  await body(page).getByRole('button', { name: 'Send confirmation link' }).click()
  await expect(body(page).getByText(fixtures.email_pending.body.message)).toBeVisible()

  await nav(page, 'Sessions').click()
  await expect(body(page).getByRole('list', { name: 'Active sessions' }).getByRole('listitem')).toHaveCount(1)
  await nav(page, 'Devices').click()
  await expect(body(page).getByText('No Linked devices.')).toBeVisible()

  // Password, which signs every session out, then sign-in and logout.
  await page.goto('/account/password')
  await body(page).getByLabel('Current password').fill('a long enough password 194')
  await body(page).getByLabel('New password').fill('a different long password 194')
  await body(page).getByRole('button', { name: 'Change password' }).click()
  await expect(page).toHaveURL(`${origin}/login`)
  expect(server.signedIn).toBe(null)
  await signIn(page, pending, 'a different long password 194')
  await expect(header(page)).toContainText(pending.user.email)
  await logOut(page)
  await expect(header(page).getByText(pending.user.email)).toHaveCount(0)
  // Logout's request is best effort, sent after the page has signed out.
  await expect.poll(() => paths(apiRequests)).toContain('/api/auth/logout')

  const asked = paths(apiRequests)
  expect(asked.filter(isVerifiedOnly), 'denied fallback calls').toEqual([])
  expect(denied).toEqual([])
  for (const path of ['/api/auth/email/verification', '/api/me/profile', '/api/me/email', '/api/me/password', '/api/sessions', '/api/devices', '/api/auth/logout']) {
    expect(asked, path).toContain(path)
  }
})

test('nothing secret, personal or identifying reaches storage, URLs, the referrer, the console or request headers', async ({ page, context, apiRequests }) => {
  const password = 'alpha secret passphrase 194'
  const handle = 'opaque-request-handle-194'
  const forbidden = [password, fixtures.csrf.body.csrf_token, alpha.user.user_id, bravo.user.user_id, alpha.user.email,
    alpha.user.display_name, 'alpha-water-buy', alpha.reads['/api/devices'].body.devices[0].name]
  const consoleLines = []
  page.on('console', message => consoleLines.push(message.text()))
  page.on('pageerror', error => consoleLines.push(String(error)))
  const visited = []
  page.on('framenavigated', frame => { if (frame === page.mainFrame()) visited.push(frame.url()) })
  // Each request with the document that sent it, for the referrer check.
  const requests = []
  const sentFrom = new Map()
  page.on('request', request => { requests.push(request); sentFrom.set(request, request.frame().url()) })

  // inspect returns everything a script or a later visitor could find.
  const inspect = () => page.evaluate(async () => {
    const dump = storage => Object.fromEntries(Array.from({ length: storage.length }, (_, i) => [storage.key(i), storage.getItem(storage.key(i))]))
    return {
      local: dump(localStorage), session: dump(sessionStorage), cookie: document.cookie,
      databases: (await indexedDB.databases()).map(db => db.name),
      caches: await caches.keys(),
      workers: (await navigator.serviceWorker.getRegistrations()).length,
      href: location.href, referrer: document.referrer,
    }
  })
  const expectClean = async () => {
    const found = await inspect()
    expect(found.session).toEqual({})
    expect(found.cookie).toBe('')
    expect(found.databases).toEqual([])
    expect(found.caches).toEqual([])
    expect(found.workers).toBe(0)
    expect(found.referrer).toBe('')
    // The only exception: #98's opaque authorization handles.
    expect(Object.keys(found.local).filter(key => key !== 'flip.authorizationRequests')).toEqual([])
    for (const entry of JSON.parse(found.local['flip.authorizationRequests'] ?? '[]')) {
      expect(Object.keys(entry).sort()).toEqual(['handle', 'started'])
      expect(entry.handle).toBe(handle)
    }
    const text = JSON.stringify(found)
    for (const secret of forbidden) expect(text, `storage or the address bar holds ${secret}`).not.toContain(secret)
  }

  mockServer(page)
  await page.goto(`/login?return_to=${encodeURIComponent(`/authorize?request_id=${handle}`)}`)
  await signIn(page, alpha, password)
  await expect(body(page).getByRole('heading', { name: /Request unavailable|Unable to load request/ })).toBeVisible()
  await expectClean()
  for (const view of views) {
    await view.open(page)
    await view.ready(page, alpha)
    if (view.name === 'workspace') {
      await runRecommendation(page)
      await expect(body(page).getByRole('heading', { name: marks.alpha[4] })).toBeVisible()
      await lookUpQuote(page)
      await expect(body(page).locator('.quote-result h3')).toContainText('Earth rune')
    }
    if (view.name === 'history') {
      await body(page).getByLabel(/^Item/).fill('Water rune')
      await body(page).getByRole('button', { name: 'Apply item' }).click()
      await view.ready(page, alpha)
    }
    await expectClean()
  }
  await logOut(page)
  await expectClean()
  expect((await context.cookies()).map(cookie => cookie.name)).toEqual([])

  for (const url of [...visited, ...requests.map(request => request.url())]) {
    for (const secret of forbidden) expect(url, `a URL carries ${secret}`).not.toContain(secret)
  }
  for (const request of requests) {
    expect(new URL(request.url()).origin, 'a third-party request').toBe(origin)
    const headers = await request.allHeaders()
    // Chromium may list an empty Referer for an intercepted request; it
    // carries nothing. Only the /authorize document is same-origin (its
    // decision forms need their Origin): its own same-origin subresource and
    // API requests may name it, and nothing else -- not even the navigation
    // that leaves it -- carries a referrer.
    const from = sentFrom.get(request)
    const allowed = new URL(from).pathname === '/authorize' && !request.isNavigationRequest() ? ['', from] : ['']
    expect(allowed, `${request.url()} sends a referrer`).toContain(headers.referer ?? '')
    expect(headers.authorization).toBeUndefined()
    for (const [name, value] of Object.entries(headers)) {
      for (const secret of forbidden) {
        if (name === 'x-csrf-token' && secret === fixtures.csrf.body.csrf_token) continue
        expect(value, `request header ${name} carries ${secret}`).not.toContain(secret)
      }
    }
  }
  expect(apiRequests.length).toBeGreaterThan(0)
  for (const line of consoleLines) {
    for (const secret of forbidden) expect(line, 'console output').not.toContain(secret)
  }
})

// Each emailed link carries its single-use token in the fragment.
const links = [
  { path: '/verify-email', heading: 'Verify your email', submit: page => body(page).getByRole('button', { name: 'Verify email' }).click() },
  { path: '/reset-password', heading: 'Choose a new password', submit: async page => {
    await body(page).getByLabel('New password').fill('a new long enough password 194')
    await body(page).getByRole('button', { name: 'Reset password' }).click()
  } },
  { path: '/change-email/confirm', heading: 'Confirm your new email', submit: () => {} },
]

for (const link of links) {
  test(`${link.path}'s token leaves the address bar and history before the first request, and no request leaves the site`, async ({ page }) => {
    const token = 'emailed-action-token-194'
    const requests = []
    page.on('request', request => requests.push(request))
    // Record the address synchronously as each fetch is made; a route handler
    // runs after the request has left, when every effect has already run.
    await page.addInitScript(() => {
      window.__hrefAtFetch = []
      const original = window.fetch
      window.fetch = function (...args) {
        window.__hrefAtFetch.push(location.href)
        return original.apply(this, args)
      }
    })
    await page.route('**/api/**', route => route.abort())
    await page.goto('/login')
    await page.goto(`${link.path}#${token}`)
    await expect(body(page).getByRole('heading', { name: link.heading })).toBeVisible()
    expect(page.url()).toBe(`${origin}${link.path}`)
    await link.submit(page)
    await expect.poll(() => page.evaluate(() => window.__hrefAtFetch.length)).toBeGreaterThan(0)
    const atRequest = await page.evaluate(() => window.__hrefAtFetch)
    expect(atRequest.length).toBeGreaterThan(0)
    for (const href of atRequest) expect(href).not.toContain(token)

    await page.goBack()
    await expect(page).toHaveURL(`${origin}/login`)
    await page.goForward()
    await expect(page).toHaveURL(`${origin}${link.path}`)
    expect(await page.evaluate(() => location.hash)).toBe('')
    for (const request of requests) {
      expect(new URL(request.url()).origin, 'a third-party request').toBe(origin)
      expect(request.url()).not.toContain(token)
    }
  })
}

test('the public credential pages make no third-party request', async ({ page }) => {
  const requests = []
  page.on('request', request => requests.push(request.url()))
  mockServer(page)
  for (const path of ['/login', '/register', '/forgot-password', '/verify-email', '/reset-password', '/reactivate', '/authorize?request_id=x']) {
    await page.goto(path)
    await expect(body(page).getByRole('heading').first()).toBeVisible()
  }
  expect(requests.length).toBeGreaterThan(0)
  for (const url of requests) expect(new URL(url).origin, url).toBe(origin)
})
