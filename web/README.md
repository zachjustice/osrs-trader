# Quality Flipping Algorithm (QFA) web client

The Go-served React application has strict TypeScript foundations, sign-in,
Characters, Account and History pages, and a native Plugin decision bridge.
Home is public. Backend recovery, verification, Account actions and Plugin
contracts are covered by Go journeys, which also produce the server fixtures
the browser tests use.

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
