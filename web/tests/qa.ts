import { createHash, randomBytes } from 'node:crypto'
import { readFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { expect } from '@playwright/test'
import type { APIRequestContext, Page } from '@playwright/test'
import { z } from 'zod'

// The e2e driver appends tools/qa's JSON events to FLIP_QA_EVENTS; a mail
// event carries every delivered link, already decoded.
const mailEvent = z.object({
  event: z.literal('mail'),
  n: z.number().int(),
  to: z.array(z.string()),
  subject: z.string(),
  links: z.array(z.string()),
})
export async function mailedLink(
  to: string,
  subject: string,
  previous?: string,
) {
  const events = process.env.FLIP_QA_EVENTS
  if (!events) throw new Error('FLIP_QA_EVENTS must name the QA event log')
  let link = ''
  await expect
    .poll(
      async () => {
        for (const line of (await readFile(events, 'utf8')).split('\n')) {
          const parsed = mailEvent.safeParse(
            line.startsWith('{"event":"mail"') ? JSON.parse(line) : null,
          )
          if (
            parsed.success &&
            parsed.data.to.includes(to) &&
            parsed.data.subject === subject &&
            parsed.data.links[0] &&
            parsed.data.links[0] !== previous
          )
            link = parsed.data.links[0]
        }
        return link
      },
      { timeout: 20_000 },
    )
    .not.toBe('')
  return link
}

// A loopback PKCE request exactly as the Plugin opens it, with a real
// listener on its callback so the decision's redirect can be observed.
export async function pluginRequest(deviceName: string) {
  const callbacks: URL[] = []
  const server = createServer((request, response) => {
    callbacks.push(new URL(request.url ?? '/', 'http://127.0.0.1'))
    response.writeHead(200, { 'Content-Type': 'text/plain' })
    response.end('RuneLite received the decision.')
  })
  await new Promise<void>((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', resolve)
  })
  const address = server.address()
  if (!address || typeof address === 'string')
    throw new Error('Missing loopback callback address.')
  const verifier = randomBytes(32).toString('base64url')
  const state = randomBytes(16).toString('base64url')
  const query = new URLSearchParams({
    response_type: 'code',
    client_id: 'flip-runelite',
    redirect_uri: `http://127.0.0.1:${address.port}/callback`,
    code_challenge: createHash('sha256').update(verifier).digest('base64url'),
    code_challenge_method: 'S256',
    state,
    device_name: deviceName,
  })
  return {
    entry: '/api/auth/authorize?' + query.toString(),
    verifier,
    redirectURI: `http://127.0.0.1:${address.port}/callback`,
    state,
    callbacks,
    close: () =>
      new Promise<void>((resolve, reject) => {
        server.close((error) => {
          if (error) reject(error)
          else resolve()
        })
      }),
  }
}

// Signed-in page approves the QA deployment's ready Plugin request and
// returns the Plugin's bearer credential.
export async function pluginBearer(page: Page, request: APIRequestContext) {
  const ready = z
    .object({
      event: z.literal('ready'),
      plugin: z.object({
        authorization_url: z.string(),
        client_id: z.string(),
        redirect_uri: z.string(),
        code_verifier: z.string(),
      }),
    })
    .parse(
      JSON.parse(
        (await readFile(process.env.FLIP_QA_EVENTS ?? '', 'utf8')).split(
          '\n',
        )[0] ?? '',
      ),
    )
  const authorization = await page.request.get(ready.plugin.authorization_url, {
    headers: { Accept: 'application/json' },
  })
  expect(authorization.status()).toBe(200)
  const { request_id } = z
    .object({ request_id: z.string() })
    .parse(await authorization.json())
  const csrf = z
    .object({ csrf_token: z.string() })
    .parse(await (await page.request.get('/api/auth/csrf')).json())
  const approved = await page.request.post('/api/auth/authorize/approve', {
    data: { request_id },
    headers: { 'X-CSRF-Token': csrf.csrf_token, Referer: page.url() },
    maxRedirects: 0,
  })
  expect(approved.status()).toBe(303)
  const code = new URL(approved.headers()['location'] ?? '').searchParams.get(
    'code',
  )
  expect(code).toBeTruthy()
  const exchanged = await request.post('/api/auth/token', {
    form: {
      grant_type: 'authorization_code',
      client_id: ready.plugin.client_id,
      code: code ?? '',
      redirect_uri: ready.plugin.redirect_uri,
      code_verifier: ready.plugin.code_verifier,
    },
  })
  expect(exchanged.status()).toBe(200)
  const { access_token } = z
    .object({ access_token: z.string() })
    .parse(await exchanged.json())
  return access_token
}

// pluginUploads returns a function that uploads Offers with the approved
// Plugin's bearer credential.
export async function pluginUploads(page: Page, request: APIRequestContext) {
  const access_token = await pluginBearer(page, request)
  await detectCharacter(request, access_token, {
    hash: BigInt('0x' + randomBytes(7).toString('hex')).toString(),
    name: 'History Operator',
    membership: 'f2p',
  })
  const character = await primaryCharacterPath(page, '')
  return async (offers: unknown[]) => {
    const upload = await request.post(character + '/offers', {
      headers: { Authorization: `Bearer ${access_token}` },
      data: { offers },
    })
    expect(upload.status(), await upload.text()).toBe(200)
    expect(
      z.object({ character_id: z.string() }).parse(await upload.json())
        .character_id,
    ).toBe(character.split('/')[3])
  }
}

export async function primaryCharacterPath(page: Page, suffix: string) {
  const listed = await page.request.get('/api/characters')
  expect(listed.status()).toBe(200)
  const { characters } = z
    .object({
      characters: z.array(
        z.object({ character_id: z.string(), is_primary: z.boolean() }),
      ),
    })
    .parse(await listed.json())
  const primary = characters.find((character) => character.is_primary)
  expect(primary).toBeDefined()
  return (
    '/api/characters/' +
    encodeURIComponent(primary?.character_id ?? '') +
    suffix
  )
}

// detectCharacter reports the logged-in ordinary-game Character the way the
// Plugin does, with the account hash in its canonical string spelling, and
// returns the website action the server answered with.
export async function detectCharacter(
  request: APIRequestContext,
  bearer: string,
  detection: { hash: string; name: string; membership: 'member' | 'f2p' },
) {
  const detected = await request.post('/api/character-detections', {
    headers: { Authorization: `Bearer ${bearer}` },
    data: {
      account_hash: detection.hash,
      profile_type: 'standard',
      display_name: detection.name,
      membership: detection.membership,
    },
  })
  expect(detected.status(), await detected.text()).toBe(200)
  return z
    .object({ outcome: z.string(), website_path: z.string().nullable() })
    .parse(await detected.json())
}

// completedOffer is one fully filled Offer in the Plugin's upload shape.
export function completedOffer(
  uuid: string,
  item: { id: number; name: string },
  buy: boolean,
  price: number,
  qty: number,
  completed: number,
) {
  return {
    uuid,
    origin: 'imported',
    item_id: item.id,
    item_name: item.name,
    is_buy: buy,
    price,
    qty_filled: qty,
    qty_total: qty,
    slot: null,
    state: buy ? 'BOUGHT' : 'SOLD',
    completed_at_ms: completed,
    posted_at_ms: completed - 60_000,
  }
}

export async function registerPending(
  page: Page,
  email: string,
  password: string,
  displayName: string,
) {
  await page.goto('/register')
  await page.getByLabel('Display name').fill(displayName)
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Create Account' }).click()
  await expect(
    page.getByRole('heading', { name: 'Check your email' }),
  ).toBeVisible()
}

// Opening the email never signs in, even in the pending browser. Finish
// with the password chosen at verification and follow the saved return.
export async function activateAndSignIn(
  page: Page,
  email: string,
  password: string,
  link?: string,
) {
  await page.goto(
    link ?? (await mailedLink(email, 'Verify your email address')),
  )
  await expect(page).toHaveURL(/\/verify-email$/)
  const chosen = page.getByLabel('New password', { exact: true })
  await expect(chosen).toBeEmpty()
  await chosen.fill(password)
  await page.getByRole('button', { name: 'Verify email' }).click()
  await expect(
    page.getByRole('heading', { name: 'Email verified' }),
  ).toBeVisible()
  await page.getByRole('link', { name: 'Continue to sign in' }).click()
  await page.getByLabel('Email address').fill(email)
  await page.getByLabel('Password', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
}

export async function registerVerified(
  page: Page,
  email: string,
  password: string,
  displayName = 'History Operator',
) {
  await registerPending(
    page,
    email,
    'temporary registration password',
    displayName,
  )
  await activateAndSignIn(page, email, password)
  await expect(
    page.getByRole('heading', { level: 1, name: 'Analytics' }),
  ).toBeVisible()
}
