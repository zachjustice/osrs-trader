import { ApiError, sendClientError } from './http'

// The closed report grammar the server relays to hosted error reporting
// (ADR 0014; internal/errorreport mirrors it). Exception messages, URLs,
// storage, console output and request data never enter a report: they are
// where Account records, credentials and History searches live.
export type FailureKind = 'render' | 'uncaught' | 'unhandled-rejection'
type Frame = { file: string; line: number; column: number }
export type Reporter = { report: (kind: FailureKind, error: unknown) => void }

const errorTypes = new Set([
  'Error',
  'TypeError',
  'RangeError',
  'ReferenceError',
  'SyntaxError',
  'URIError',
  'EvalError',
  'AggregateError',
  'ApiError',
  'ZodError',
  'AbortError',
  'TimeoutError',
  'NotFoundError',
  'SecurityError',
  'QuotaExceededError',
  'InvalidStateError',
  'DataCloneError',
])
const maxFrames = 30
const maxPosition = 50_000_000
// A rendering loop must not exhaust the provider's quota for one document.
const maxReports = 5
const frame =
  /(https?:\/\/[^/\s()@]+)\/assets\/([A-Za-z0-9_-][A-Za-z0-9_.-]{0,99}\.js):(\d+):(\d+)/

function frames(stack: unknown, origin: string): Frame[] {
  if (typeof stack !== 'string') return []
  const result: Frame[] = []
  for (const text of stack.split('\n')) {
    const match = frame.exec(text)
    if (!match || match[1] !== origin || match[2]?.includes('..')) continue
    const line = Number(match[3])
    const column = Number(match[4])
    if (line < 1 || line > maxPosition || column < 1 || column > maxPosition)
      continue
    result.push({ file: match[2] ?? '', line, column })
    if (result.length === maxFrames) break
  }
  return result
}

function routeOf(route: () => string) {
  try {
    const value = route()
    return /^\/[a-z0-9/-]*$/.test(value) ? value : 'unmatched'
  } catch {
    return 'unmatched'
  }
}

export function createReporter({
  origin,
  route,
  send = sendClientError,
}: {
  origin: string
  route: () => string
  send?: (body: string) => Promise<void>
}): Reporter {
  const seen = new Set<string>()
  return {
    report(kind, error) {
      try {
        if (error instanceof ApiError && error.kind === 'cancelled') return
        const failure =
          error instanceof Error
            ? {
                type: errorTypes.has(error.name) ? error.name : 'Error',
                frames: frames(error.stack, origin),
              }
            : { type: 'NonError', frames: [] }
        const signature = JSON.stringify([
          kind,
          failure.type,
          failure.frames[0],
        ])
        if (seen.has(signature) || seen.size >= maxReports) return
        seen.add(signature)
        send(JSON.stringify({ kind, route: routeOf(route), ...failure })).catch(
          () => {},
        )
      } catch {
        /* Reporting never adds a failure of its own. */
      }
    },
  }
}

// Asynchronous failures outside React reach the document. A cross-origin
// script error carries no error object and nothing to report.
export function installGlobalReporting(
  target: EventTarget,
  reporter: Reporter,
) {
  const uncaught = (event: Event) => {
    if (
      event instanceof ErrorEvent &&
      event.error !== null &&
      event.error !== undefined
    )
      reporter.report('uncaught', event.error)
  }
  const rejection = (event: Event) => {
    reporter.report(
      'unhandled-rejection',
      'reason' in event ? event.reason : undefined,
    )
  }
  target.addEventListener('error', uncaught)
  target.addEventListener('unhandledrejection', rejection)
  return () => {
    target.removeEventListener('error', uncaught)
    target.removeEventListener('unhandledrejection', rejection)
  }
}
