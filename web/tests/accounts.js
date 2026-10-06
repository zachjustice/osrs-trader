import { fulfill, loadFixtures } from './support.js'

// accounts.js is issue #194's stand-in for the server across Account
// changes: every answer is a live response recorded for Account A, Account B
// or a pending Account by e2e/cli_web_account_isolation_test.go
// (isolation-responses.json). Like the real server, it answers each request
// for whoever is signed in when the request is SENT, so a response held back
// and released after a change of Account still carries the old Account's
// data -- exactly what the client must refuse to render.

export const fixtures = loadFixtures('isolation-responses')

function account(suffix, extra = {}) {
  const me = fixtures[`me${suffix}`]
  return {
    me, user: me.body.user, login: fixtures[`login${suffix}`],
    reads: {
      '/api/preferences': fixtures[`preferences${suffix}`], '/api/offers': fixtures[`offers${suffix}`],
      '/api/flips': fixtures[`flips${suffix}`], '/api/timeseries': fixtures[`timeseries${suffix}`],
      '/api/top-items': fixtures[`top_items${suffix}`], '/api/sessions': fixtures[`sessions${suffix}`],
      '/api/devices': fixtures[`devices${suffix}`],
    },
    recommendation: fixtures[`recommendation${suffix}`], quote: fixtures[`quote${suffix}`],
    ...extra,
  }
}

export const alpha = account('_a')
export const bravo = account('_b')
export const pending = {
  me: fixtures.me_pending, user: fixtures.me_pending.body.user, login: fixtures.login_pending,
  reads: { '/api/sessions': fixtures.sessions_pending, '/api/devices': fixtures.devices_pending },
}

// marks are text only that Account's views show, wherever it renders.
export const marks = {
  alpha: [alpha.user.email, alpha.user.display_name, alpha.reads['/api/devices'].body.devices[0].name, 'alpha-water-buy',
    `Recommendation ${alpha.recommendation.body.recommendation_id}`, `Preferences version ${alpha.reads['/api/preferences'].body.version}`],
  bravo: [bravo.user.email, bravo.user.display_name, bravo.reads['/api/devices'].body.devices[0].name, 'bravo-blood-buy',
    `Recommendation ${bravo.recommendation.body.recommendation_id}`, `Preferences version ${bravo.reads['/api/preferences'].body.version}`],
}

// verifiedOnly are the reads a pending Account is refused (403
// email_verification_required): a client asking for one is making a denied
// fallback call.
export const verifiedOnly = ['/api/preferences', '/api/offers', '/api/flips', '/api/timeseries', '/api/top-items',
  '/api/recommendations', '/api/decisions', '/api/auth/authorize/preview', '/api/overrides']
export const isVerifiedOnly = path => verifiedOnly.some(prefix => path === prefix || path.startsWith(`${prefix}/`)) || path.startsWith('/api/quote/')

const byEmail = { [alpha.user.email]: alpha, [bravo.user.email]: bravo, [pending.user.email]: pending }

// mockServer routes every /api/** request of page. signedIn is the Account
// the browser's (imaginary) session cookie belongs to; hold(request,
// account) returning true keeps that request's answer back until
// release(). Released answers whose request the page has already abandoned
// are dropped, as a real network would drop them.
export function mockServer(page, { signedIn = null } = {}) {
  const server = { signedIn, hold: () => false, held: [], answered: [] }

  function answer(request) {
    const url = new URL(request.url())
    const path = url.pathname
    const method = request.method()
    const who = server.signedIn
    if (path === '/api/auth/csrf') return fixtures.csrf
    if (path === '/api/auth/login' && method === 'POST') {
      const next = byEmail[request.postDataJSON().email]
      server.signedIn = next ?? null
      return next ? next.login : fixtures.me_anonymous
    }
    if (path === '/api/auth/email/verification' && method === 'POST') return fixtures.resend_pending
    if (path === '/api/auth/logout' && method === 'POST') {
      server.signedIn = null
      return fixtures.logout
    }
    if (!who) return fixtures.me_anonymous
    if (path === '/api/me') return who.me
    if (who === pending) {
      if (isVerifiedOnly(path)) return fixtures.denied_pending
      if (path === '/api/me/profile' && method === 'PUT') return fixtures.profile_pending
      if (path === '/api/me/email' && method === 'POST') return fixtures.email_pending
      if (path === '/api/me/password' && method === 'PUT') {
        server.signedIn = null
        return fixtures.password_pending
      }
    }
    if (method === 'GET' && who.reads[path]) return who.reads[path]
    if (method === 'POST' && path === '/api/recommendations') return who.recommendation
    if (method === 'GET' && path.startsWith('/api/quote/')) return who.quote
    return null
  }

  page.route('**/api/**', async route => {
    const request = route.request()
    const who = server.signedIn
    const response = answer(request)
    if (!response) return route.abort()
    // reply answers with the recorded response, or with another one (a
    // test may answer a held request with a 401 instead).
    const reply = async (answer = response) => {
      try {
        await fulfill(route, answer)
        server.answered.push({ request, who, response: answer })
      } catch { /* The page abandoned the request. */ }
    }
    if (server.hold(request, who)) {
      server.held.push({ request, who, reply })
      return
    }
    return reply()
  })

  // release answers every held request, in the order they arrived.
  server.release = async () => {
    const held = server.held.splice(0)
    for (const { reply } of held) await reply()
    return held
  }
  return server
}

// signIn completes the sign-in form as account, with the keyboard.
export async function signIn(page, account, password = 'a long enough password 194') {
  await page.getByLabel('Email address').fill(account.user.email)
  await page.getByLabel('Password').fill(password)
  await page.getByLabel('Password').press('Enter')
}

// rendered is everything a person or a script could read from the page: the
// whole document's markup, including attributes and form values.
export function rendered(page) {
  return page.evaluate(() => {
    const values = [...document.querySelectorAll('input, select, textarea')].map(field => field.value)
    return `${document.documentElement.outerHTML}\n${values.join('\n')}`
  })
}
