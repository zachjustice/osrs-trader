# Frontend agent guide

Read [the frontend ADR](../docs/adr/0013-account-scoped-typescript-frontend.md)
before changing dependencies, data lifetime, routing or import boundaries.
[Issue #230](https://github.com/zachjustice/quality-flipping-algorithm/issues/230) is the
product and reference authority; the feature ticket sets delivery scope.

## Implementing a slice

1. Find the owning feature under `src/features`; extend `src/ui` primitives
   before inventing a button, field or notice convention.
2. Read the API's Swagger and handler. Add a Zod response schema at the
   infrastructure boundary and infer types from it. Decode JSON as `unknown`
   and validate errors as well as successes; a cast never validates.
3. Write a failing observable test at the ticket's seam: transport/session
   for lifetime and wire failures, the rendered form for submission, the
   router for access and navigation.
4. Finish with `npm run check` and `npm run test:browser`, plus the Go/e2e
   checks when serving or API behavior changes. Warnings fail; fix causes
   rather than suppress.

## Boundaries and state

`app → features → ui`; app and features consume public infrastructure
interfaces. Infrastructure imports none of app, features or UI; UI imports
only UI, React and React Aria; features import neither each other nor app.
ESLint enforces this.

- `AccountSession` is the feature-facing Account interface; the concrete
  Session belongs to app composition. `infrastructure/api.ts` exports safe
  error handling; `navigation.ts` owns safe return paths and opaque Plugin
  context. Features never import the HTTP implementation or raw wire schemas.
- `HttpClient` is the only network boundary: same-origin cookies, CSRF, and
  one retry after an explicit CSRF rejection. Pages never receive Plugin
  bearers or arbitrary auth headers. The only other request,
  `sendClientError`, posts failure reports without credentials.
- `infrastructure/reporting.ts` is the only path to hosted error reporting.
  Its grammar (kind, error type, route definition, asset frames) is closed on
  the server too: add no messages, URLs, identifiers or state, and no
  provider SDK (ADR 0014). `main.tsx` wires it to both React roots and the
  document's error events.
- Query owns server data. Route loading returns no personal records to the
  router cache. Personal query keys include the Account generation: capture
  its lease, honor Query's cancellation signal and check the lease before
  committing any async result, failures included
  (`Session.authorizationOptions` is the example).
- Retirement aborts requests, clears Query and mutation caches, then
  publishes the next generation; protected UI is keyed by generation.
  Identity comes from `/api/me`, resolved on navigation and when the document
  goes stale (tab return, reconnect). Pending Accounts can use Account;
  History and Plugin decisions need verification.
- Reads set freshness and retry explicitly. No polling; retry only transient
  reads. On refresh failure keep a same-input result, labelled stale with its
  browser receipt time, and offer Retry; never show earlier inputs as
  matching new ones. Authorization disables decisions after a failed refresh.
- Local interactions use React state/reducers. The History tickets will add
  one Account-scoped investigation owner (survives in-document navigation,
  resets on load/retirement, never in URLs, history or storage); don't build
  it early.
- Credentials live only in local form state and explicit submissions, never
  in Query/mutation caches, offline queues or replays. Credentials, personal
  view state, API bodies and raw exceptions stay out of logs, diagnostics and
  browser storage.
- Browser storage holds only opaque Plugin handles and their expiry context.
  Validate destinations against the allowlist; pending Plugin context beats
  ordinary sign-in returns. Crossing `/authorize` loads a document so its
  native forms keep the server's Origin/CSRF contract.

## Effects and promises

Keep render pure: derive in render, update in event handlers, load through
Query/router, focus via callback refs, subscribe via `useSyncExternalStore`
(examples: `SignIn`, `Notice`, `useIdentity`). `VerifyEmail` alone sends a
write from a callback ref (ADR 0013); do not copy it.

Effects (including aliases, namespace/default access, destructuring) are
allowed only in `infrastructure/BrowserLifecycle.tsx`, which syncs
visibility, network, focus and page-cache events and removes every
subscription. A new adapter needs a concrete external sync requirement,
lifecycle coverage and an explicit lint allowlist change; a hooks-directory
exemption or effect wrapper defeats the boundary.

Timed UI uses the CSS animation as its clock: Home's rotation advances on the
progress bar's `animationend`, pauses only pause the animation, and reduced
motion renders no clock (the global rule would end it instantly).
`BrowserLifecycle` resets scroll and focuses main only on a path change when
the new page has not focused its own content.

Handle every rejected promise explicitly (`void promise` is not enough):
present a safe failure or deliberately handle cancellation. Type/lint
directives and unchecked casts are rejected.

## Controls, forms and styling

Use semantic native controls; wrap React Aria Components in `ui`, with the
same tokens, only for a concrete requirement. No speculative component
catalog or form/state library. `SignIn` is the form reference: visible
labels, autocomplete, Zod validation, associated help/errors, a focused
announced error summary, pending feedback, a synchronous duplicate-submit
guard, clearing the password but keeping the email. Keep user-correctable
failures in the form.

Landing C at `babf90e3fd07e2b57362e469712826a4ea461fe0` governs the visual
system; Horizon at `95f79dc84367382b72fafa6fe7e628609813ecbe` informs History
controls. Inspect them in separate checkouts; production contains only the
chosen design.

`styles.css` owns the Tailwind semantic tokens (fixed dark theme; navy, gold,
teal; typography, tabular numbers, spacing, focus, motion). Fonts are
self-hosted with licenses. Custom CSS is for browser semantics, media
behavior or what Tailwind cannot express clearly; repeated values become
tokens or components. Retire superseded styling when replacing a convention.

Phone, tablet and desktop are equal targets: readable text, 200% scaling,
touch targets, keyboard focus, announcements, WCAG 2.2 AA contrast, reduced
motion, no horizontal overflow, stable loading layout, and distinct
loading/empty/error/stale states. axe complements inspection; it does not
prove compliance.

A runtime dependency needs a demonstrated requirement and PR rationale; a
boundary change belongs in the ADR. Ordinary component extensions need no
approval.

## Verification

From `web/`: `npm ci`, then `npm run check` (format, type-aware lint, tsc,
unit/DOM and lint-policy tests, production build; CI runs the same). Focus a
unit test with `npm test -- <file>`. Browser journeys (all on Chromium,
critical ones on Firefox, WebKit and mobile WebKit) need
`npx playwright install --with-deps chromium firefox webkit` once, then
`npm run test:browser` (focus: `-- --project=webkit -g 'sign-in resolves'`).

After Go serving changes, run the root Go and e2e commands from the root
`AGENTS.md` plus `go test ./cmd/...`.

For inspection, `cd e2e && go run ./tools/qa` runs the production deployment
on disposable data with real HTTPS, cookies, CSRF and SMTP. Check 390, 768
and 1440px, keyboard, scaling, motion, and pending/failure/recovery. Neither
frontend nor backend gets a test mode.

Tests use server-produced `tests/fixtures` and their Go producers; derive
malformed variants from them. Preserve backend/API journeys and Plugin DTO
goldens. Assert behavior and failures, not CSS classes, snapshots or
implementation.
