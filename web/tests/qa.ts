import { createHash, randomBytes } from 'node:crypto'
import { readFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { expect } from '@playwright/test'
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
export async function mailedLink(to: string, subject: string) {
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
            parsed.data.links[0]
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
