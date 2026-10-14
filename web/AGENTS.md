# Frontend agent guide

Read [the frontend ADR](../docs/adr/0013-account-scoped-typescript-frontend.md)
before changing dependencies, data lifetime, routing or import boundaries.
[Issue #230](https://github.com/zachjustice/osrs-trader/issues/230) defines the
product and reference authority; the feature ticket defines delivery scope.

## Implementing a slice

1. Find the owning feature under `src/features`. Extend the shared primitives
   in `src/ui` before starting a competing button, field or notice convention.
2. Read the API's Swagger and handler. Add a Zod response schema at the
   infrastructure boundary and infer types from it. Decode JSON as `unknown`;
   a cast never validates a response. Validate errors as well as successes.
3. Write a failing observable test at the ticket's agreed seam. Use the
   transport/session boundary for lifetime and wire failures; the rendered form
   for submission behavior; the router for access and navigation.
4. Run the focused checks below during implementation. Finish with both
   canonical verification commands and the Go/e2e checks when serving or API
   behavior changes. Warnings fail verification; fix causes instead of adding
   suppressions.

## Boundaries and state

`app → features → ui`; app and features consume the public infrastructure
interfaces. Infrastructure imports neither app, features nor UI. UI imports
only UI, React and React Aria. Features do not import one another or app.
ESLint enforces these directions.

- `AccountSession` is the feature-facing Account interface; the concrete Session
  belongs to app composition. `infrastructure/api.ts` exports safe error handling.
  `navigation.ts` owns safe return paths and opaque Plugin
  context. Features cannot import the HTTP implementation or raw wire schemas.
- `HttpClient` is the only network boundary. Cookies are same-origin; it owns
  CSRF and the one retry following an explicit CSRF rejection. Pages never
  receive Plugin bearer credentials or arbitrary authentication headers.
  The one other request, `sendClientError` beside it, posts failure reports
  without credentials.
- `infrastructure/reporting.ts` is the only path to hosted error reporting.
  Its grammar (kind, error type, route definition, asset frames) is closed on
  the server too; never add messages, URLs, identifiers or state, and never
  install a provider SDK (ADR 0014). `main.tsx` connects it to both React
  roots' error callbacks and the document's error events.
- Query owns server data. Route loading coordinates Query and returns no
  personal records to the router cache. Personal query keys include the Account
  generation; capture its lease, consume Query's cancellation signal and check
  the lease before committing every asynchronous result, including failures.
  `Session.authorizationOptions` is the delivered read example.
- Retirement aborts requests, clears Query and mutation caches, then publishes
  the next generation. Protected UI is keyed by generation. Identity comes
  from `/api/me`, resolved on navigation and when the document becomes stale
  on tab return or reconnect. Pending Accounts can use Account; History and
  Plugin decisions require verification.
- Reads explicitly set freshness and retry policy. No polling. Retry transient
  reads only. Keep a same-input successful result on refresh failure, label it
  stale with its browser receipt time, and offer Retry. Different input keys
  cannot display earlier inputs as matching. Authorization disables decisions
  after a failed refresh.
- Use React state/reducers for local interactions. The History tickets will
  implement one Account-scoped investigation owner: state survives navigation
  and Back in this document, resets on load/retirement, and never enters URLs,
  history payloads or persistent storage. Do not build it ahead of those tickets.
- Credentials stay in local form state and explicit event-driven submissions,
  outside Query and mutation caches. Never queue offline writes or replay
  credential changes. Do not put credentials, personal view state, API bodies
  or raw exceptions in logs, diagnostics or browser storage.
- Only opaque Plugin handles and their expiry context use browser storage,
  under the existing Account/Plugin contract. Validate destinations against
  the application's allowlist. Pending Plugin context takes priority over
  ordinary sign-in returns. Crossing `/authorize` loads a document; its native
  decision forms retain the server's Origin/CSRF contract.

## Effects and promises

Feature and UI code derive values during render, update state in event
handlers, load through Query/router, focus through callback refs and subscribe
through `useSyncExternalStore`. Keep render pure.

`SignIn` validates and submits in its form event; `Notice` focuses an error
through a callback ref; `useIdentity` subscribes to the Account lifetime.
These are the canonical alternatives to effects.

Direct effects, aliases, namespace/default access and destructuring are
forbidden outside `infrastructure/BrowserLifecycle.tsx`. That named adapter
exists to synchronize browser visibility, network, focus and page-cache
events, documents its reason, and removes every subscription. New adapters
need a concrete external synchronization requirement, lifecycle coverage and
an explicit lint allowlist change. A hooks-directory exemption or a wrapper
around an effect defeats this boundary.

Timed UI uses the CSS animation as the clock. Home's opportunity rotation
advances on the progress bar's `animationend`; each pause cause only pauses the
animation, and reduced motion renders no clock because the global reduced-motion
rule would otherwise end it instantly. Hash anchors rely on the browser's scroll:
`BrowserLifecycle` resets scroll and focuses the main landmark only when the
path changes and the new page has not focused its own content on mount.

Handle rejected promises explicitly. `void promise` is insufficient. An event
handler must present a safe failure or intentionally handle cancellation.
Type/lint directives and unchecked casts are rejected.

## Controls, forms and styling

Use semantic native buttons, links, fields and selects. When a native control
cannot meet a concrete requirement, wrap React Aria Components in `ui` with
the same tokens. No speculative component catalog or form/state library.

`SignIn` demonstrates visible labels, username/current-password autocomplete,
Zod validation, help/error associations, a focused announced error summary,
pending feedback, a synchronous duplicate-submit guard and explicit password
clearing while keeping the email. Keep user-correctable failures in the form.

Landing C at `babf90e3fd07e2b57362e469712826a4ea461fe0` governs the visual system.
Horizon at `95f79dc84367382b72fafa6fe7e628609813ecbe` informs History controls.
Inspect pinned references in separate checkouts. Production contains only
the chosen design and real application bootstrapping.

`styles.css` owns Tailwind semantic tokens for navy surfaces, gold accents,
teal contrast, typography, tabular numbers, spacing, borders, focus and motion.
The dark theme is fixed. Fonts are self-hosted with their licenses. Use tokens
and Tailwind utilities; custom CSS is appropriate for browser semantics,
media behavior or a control Tailwind cannot express clearly. A unique layout
value may be local; repetition becomes a shared token or component. Retire
superseded styling when replacing a convention.

Phone, tablet and desktop are equal targets. Check readable text, 200% text
scaling, touch targets, keyboard focus, announcements, WCAG 2.2 AA contrast,
reduced motion and horizontal overflow. Preserve stable loading layout and
distinguish loading, empty, error and stale states. Automated axe checks
complement inspection; they do not establish full accessibility compliance.

A runtime dependency needs a demonstrated requirement and written PR
rationale; an architectural boundary change belongs in the ADR. Ordinary
component extensions do not need approval.

## Verification

From `web/`:

```sh
npm ci
npm run typecheck
npm test -- src/infrastructure/session.test.ts
npm test -- src/features/sign-in/SignIn.test.tsx
npm test -- src/app/router.test.tsx
npm run lint
npm run format
npm run check
npx playwright install --with-deps chromium firefox webkit
npm run test:browser
```

`check` runs formatting, type-aware lint, TypeScript, unit/DOM and lint-policy
tests, then the production build. CI uses the same command. Browser verification
runs all delivered Chromium journeys and critical Firefox, WebKit and mobile
WebKit journeys. Focus one with
`npm run test:browser -- --project=webkit -g 'sign-in resolves'`.

From the repository root, after changes to Go serving:

```sh
go vet ./...
go build -o bin/flip ./cmd/flip
go test ./internal/... ./cmd/...
cd e2e && FLIP_BIN=$PWD/../bin/flip go test ./...
```

For inspection use `cd e2e && go run ./tools/qa`; it runs the production
deployment and disposable data with real HTTPS, cookies, CSRF and SMTP.
Inspect 390, 768 and 1440px layouts, keyboard, scaling, motion, pending/failure
and recovery. Keep both frontend and backend free of test modes.

Tests use server-produced `tests/fixtures` and their Go producers; derive
malformed variants for boundary tests. Preserve backend/API journeys and
Plugin DTO goldens. Assert user behavior and failures, not CSS classes,
component snapshots, SQL text or repeated implementation.
