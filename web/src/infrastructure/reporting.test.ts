import { expect, it, vi } from 'vitest'
import { ApiError, sendClientError } from './http'
import { createReporter, installGlobalReporting } from './reporting'

const origin = 'https://flip.example'
const canaries = [
  'canary-password-282',
  'canary@example.com',
  'canary-request-handle',
  'canary-csrf-token',
  'canary-history-item',
]
function failure(name = 'TypeError', stack?: string) {
  const error = new Error(
    'Cannot read ' + canaries.join(' ') + ' while rendering',
  )
  error.name = name
  error.stack =
    stack ??
    [
      name + ': ' + error.message,
      `    at render (${origin}/assets/index-Bx1_a.js:1:2048)`,
      `    at ${origin}/assets/vendor-9.js:3:7`,
      '    at chrome-extension://abc/canary-password-282.js:1:1',
      `    at https://elsewhere.example/assets/evil.js:1:1`,
      `    at ${origin}/src/features/sign-in/SignIn.tsx:10:4`,
    ].join('\n')
  return error
}
function harness(route = '/login') {
  const sent: string[] = []
  const send = vi.fn((body: string) => {
    sent.push(body)
    return Promise.resolve()
  })
  const reporter = createReporter({ origin, route: () => route, send })
  return { reporter, sent, send }
}

it('sends only the failure kind, a known error type, the route identifier and application frames', () => {
  const { reporter, sent } = harness('/authorize')
  reporter.report('render', failure())
  expect(sent).toHaveLength(1)
  expect(JSON.parse(sent[0] ?? '')).toEqual({
    kind: 'render',
    route: '/authorize',
    type: 'TypeError',
    frames: [
      { file: 'index-Bx1_a.js', line: 1, column: 2048 },
      { file: 'vendor-9.js', line: 3, column: 7 },
    ],
  })
  for (const canary of canaries) expect(sent[0]).not.toContain(canary)
})

it('reads Firefox and Safari stacks', () => {
  const { reporter, sent } = harness()
  reporter.report(
    'uncaught',
    failure(
      'RangeError',
      [
        `render@${origin}/assets/index-Bx1_a.js:1:2048`,
        `@${origin}/assets/vendor-9.js:3:7`,
        `canary-password-282@${origin}/assets/../../secret.js:1:1`,
      ].join('\n'),
    ),
  )
  expect(JSON.parse(sent[0] ?? '')).toMatchObject({
    type: 'RangeError',
    frames: [
      { file: 'index-Bx1_a.js', line: 1, column: 2048 },
      { file: 'vendor-9.js', line: 3, column: 7 },
    ],
  })
})

it('reduces names and values outside the shared grammar', () => {
  const { reporter, sent } = harness('/history?item=canary-history-item')
  reporter.report('render', failure('canary-password-282'))
  reporter.report('unhandled-rejection', { password: 'canary-password-282' })
  reporter.report('unhandled-rejection', 'canary-csrf-token')
  expect(sent.map((body): unknown => JSON.parse(body))).toMatchObject([
    { kind: 'render', route: 'unmatched', type: 'Error' },
    {
      kind: 'unhandled-rejection',
      route: 'unmatched',
      type: 'NonError',
      frames: [],
    },
  ])
  for (const canary of canaries) expect(sent.join('\n')).not.toContain(canary)
})

it('skips cancellations, repeats and runaway failures', () => {
  const { reporter, sent } = harness()
  reporter.report('unhandled-rejection', new ApiError('cancelled'))
  reporter.report('render', failure())
  reporter.report('render', failure())
  for (let line = 1; line <= 10; line++)
    reporter.report(
      'uncaught',
      failure('Error', `x@${origin}/assets/index.js:${line}:1`),
    )
  expect(sent).toHaveLength(5)
})

it('never throws when the route, the error or the transport fails', async () => {
  const send = vi.fn(() => Promise.reject(new Error('provider down')))
  const reporter = createReporter({
    origin,
    route: () => {
      throw new Error('router unavailable')
    },
    send,
  })
  const hostile = new Proxy(
    {},
    {
      getPrototypeOf() {
        throw new Error('hostile')
      },
    },
  )
  expect(() => {
    reporter.report('render', hostile)
    reporter.report('render', failure())
  }).not.toThrow()
  await Promise.resolve()
  expect(send).toHaveBeenCalled()
})

it('reports uncaught errors and unhandled rejections from the document', () => {
  const report = vi.fn()
  const document = new EventTarget()
  const uninstall = installGlobalReporting(document, { report })
  const error = failure()
  document.dispatchEvent(new ErrorEvent('error', { error }))
  document.dispatchEvent(new ErrorEvent('error', { message: 'Script error.' }))
  const rejection = new Event('unhandledrejection')
  Object.defineProperty(rejection, 'reason', { value: 'canary-csrf-token' })
  document.dispatchEvent(rejection)
  uninstall()
  document.dispatchEvent(new ErrorEvent('error', { error }))
  expect(report.mock.calls).toEqual([
    ['uncaught', error],
    ['unhandled-rejection', 'canary-csrf-token'],
  ])
})

it('sends without credentials or referrer and absorbs transport failures', async () => {
  const fetcher = vi
    .spyOn(globalThis, 'fetch')
    .mockRejectedValueOnce(new TypeError('Failed to fetch'))
  await expect(sendClientError('{"kind":"render"}')).resolves.toBeUndefined()
  const [path, init] = fetcher.mock.calls[0] ?? []
  expect(path).toBe('/api/client-errors')
  expect(init).toMatchObject({
    method: 'POST',
    credentials: 'omit',
    referrerPolicy: 'no-referrer',
    cache: 'no-store',
    keepalive: true,
    headers: { 'Content-Type': 'application/json' },
  })
})
