# flip web client

The Go-served React application has strict TypeScript foundations, sign-in and
a native Plugin decision bridge. Home is public. Supporting access and
Account/History content are staged in #274–#280; their routes currently
explain availability.
Backend recovery, verification, Account actions and Plugin contracts remain
covered by Go journeys. The retired JavaScript workspace, styling, preference
theme switching and its browser tests are removed. Server-produced fixtures
and all backend fixture producers remain.

Read [AGENTS.md](AGENTS.md) for implementation patterns and exact commands,
and [ADR 0013](../docs/adr/0013-account-scoped-typescript-frontend.md) for the
boundaries and dependency rationale.

## Verification

From this directory:

```sh
npm ci
npm run check
npx playwright install --with-deps chromium firefox webkit
npm run test:browser
```

CI runs these same commands. See the agent guide for focused checks and the
production QA path. Browser APIs use the recorded Go responses in
`tests/fixtures`; preserve their producers and regenerate intentional changes
with the owning Go journey's `-update`.

## Referrer policy

Ordinary page shells state no-referrer before resources in both header and
meta. Only `/authorize` uses same-origin, preserving Origin on native decision
posts for CSRF validation. Navigation across that boundary loads a document.
The Go server and Vite apply the same policy. Outgoing authorization navigation
sets no-referrer before leaving so the next document receives no handle.
The authorization callback response also uses no-referrer.

## Error reporting

Rendering failures and unhandled errors and rejections are reported through
`src/infrastructure/reporting.ts` to the server's `/api/client-errors` relay,
which forwards them to Sentry ([ADR 0014](../docs/adr/0014-relay-browser-failures-to-sentry-eu.md)).
A report is only the failure kind, a known error type, the matched route
definition and frames in this origin's bundles. The build emits hidden source
maps for upload; operator setup and verification are in
[`docs/browser-error-reporting.md`](../docs/browser-error-reporting.md).
