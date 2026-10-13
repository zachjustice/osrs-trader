---
status: accepted
---

# Relay browser failures to Sentry's EU region through the Go server

The web client needs hosted reporting for rendering and asynchronous failures
before launch (#282). The pages handle passwords, emailed action tokens,
session cookies, CSRF values, opaque Plugin authorization handles, Account
records and History investigations. A failure report must not be able to carry
any of them, and a provider outage must not affect the page.

## Decision

**Sentry SaaS in its EU region (Frankfurt) is the provider. The browser never
contacts it.** The client posts a closed report to `POST /api/client-errors`.
The Go server validates it and builds Sentry's event from the decoded fields
alone. It adds release and environment, then forwards asynchronously
(`internal/errorreport`). No Sentry SDK is installed.

The report is `kind`, `route`, `type` and `frames`, and nothing else:

- `kind` is `render` (either React boundary), `uncaught` or
  `unhandled-rejection`.
- `route` is the matched route definition (`/authorize`, never its search),
  validated against the registered page shells, or `unmatched`.
- `type` comes from a fixed list of error names. Other names become `Error`;
  thrown non-Errors become `NonError`.
- `frames` are at most 30 positions in this origin's `/assets/*.js` bundles.
  Hidden source maps, uploaded per release, symbolicate them.

Exception messages are excluded. They routinely embed the values being
handled. The type, route, release and symbolicated stack identify the failing
code. Unknown members are refused on the server, so adding a field is a change
to both grammars and to this record.

### Why a relay, not the SDK

Sentry's browser SDK collects by default: console, fetch, XHR and navigation
breadcrumbs with URLs, the page URL and headers, and the user's IP. It also
supports session tracking and replay. Each would need to be proven off, kept off
across upgrades and redacted in `beforeSend`. A closed grammar excludes all of
these by construction. The relay also means:

- No third-party request from the page, so no Content Security Policy entry and
  no loss to blockers. The provider never sees a reader's IP or user agent.
- The DSN lives in server configuration, and the server checks Content-Type,
  credentials, size and a per-address budget before anything is forwarded.
- Rate limiting, timeouts and outage handling live in one Go sender with a
  bounded queue, not in every tab.

The relay speaks Sentry's documented envelope protocol. GlitchTip and
self-hosted Sentry accept the same protocol, so changing provider is a DSN
change.

### Provider comparison

| | Data location | Source maps | Fit for one operator |
|---|---|---|---|
| **Sentry** (chosen) | US or EU (Frankfurt), chosen once per organization | Release + URL prefix upload with `sentry-cli`; debug IDs with the SDK | Free Developer plan: 5,000 errors a month, one user, 30-day lookback (October 2026) |
| Honeybadger | US or EU (Frankfurt) | Upload API | Viable; smaller JavaScript ecosystem and no protocol other providers accept |
| Bugsnag | US; no self-serve EU region found | Upload API | Free tier with short retention |
| Rollbar | US only; EU customers through a processing agreement | Upload API with diagnostics | Comparable free tier |
| GlitchTip (hosted) | EU hosting available; self-hostable | Weaker: open source map defects | Small free tier; Sentry protocol, so it remains an exit |

Sentry has an EU region, documented ingestion and source-map matching that need
no SDK, and a free tier sized for pre-launch traffic.

## Consequences

**Ownership.** The repository owner operates the Sentry organization and its
projects. They hold the DSN in deployment configuration and the source map
upload token outside the server. They receive alert email. The code owners of
the grammar are `internal/errorreport` and
`web/src/infrastructure/reporting.ts`.

**Retention and access.** Events keep the plan's 30-day lookback; do not
extend it. The organization has a single member with two-factor
authentication. No integration may forward events to another service.
Events contain no personal data, so retention only sizes debugging history.

**Environment separation.** Each deployment sets
`FLIP_ERROR_REPORTING_ENVIRONMENT`, and production has its own project. The
e2e harness and `tools/qa` clear every `FLIP_ERROR_REPORTING_*` variable, so a
developer's exported production DSN never receives test failures. A
deployment without the variables validates reports and discards them.

**Consent.** The client stores and reads nothing on the device for reporting.
It sets no cookie, sends no identifier and contacts only the first party.
Events describe the application's failure, not the reader. This design
therefore needs no consent prompt. The privacy notice names Sentry in the EU
as the processor of diagnostic failure reports. Adding user identifiers,
session replay, the SDK or direct browser-to-provider transport requires a new
decision covering consent and a reviewed redaction contract.

**Failure isolation.** Reporting is best effort everywhere. The client sends
without credentials, keeps at most five distinct reports per document, and
swallows every send failure. The server answers 202 before delivery, drops
reports when its queue of 64 is full, gives each delivery 5 seconds, and pauses
for a provider's `Retry-After`. The recovery view's retry and reload never wait
on a report.

**Source maps** are built with `sourcemap: 'hidden'` and are never served.
`GET /assets/*.map` is 404. The operator uploads them per release, as described
in [`docs/browser-error-reporting.md`](../browser-error-reporting.md), which
also holds the verification checklist.
