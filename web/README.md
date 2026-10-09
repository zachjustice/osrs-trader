# flip web client

This Vite app builds the pages served by `flip web` at its explicitly
registered routes. `/login` and `/register` submit to the Account API;
`/verify-email` redeems the emailed token and can resend it;
`/forgot-password` and `/reset-password` recover a password; `/reactivate` is a
static notice that nothing links to. `/authorize` shows a pending
RuneLite Plugin connection to a signed-in, verified Account, with native
Approve and Deny forms (see Referrer policy). `/` is the recommendation
workspace. `/history` is the Account's history: the daily profit and
cashflow graph, Top Earners and the Flip Log under range and item filters
(`src/historyFilters.js`, millisecond half-open `start_ms`/`end_ms`, kept in
memory for the signed-in Account, never in browser storage), and the Offer
ledger with per-Offer overrides. One Refresh re-reads only the Account's own
history APIs, all four together, through the shared refresh round in
`src/refresh.js`.
`/settings` edits Personal preferences and applies the Account's theme and
timezone app-wide. `/account` is the Account overview with `/account/profile`,
`/account/password` and `/account/email` forms behind it, and
`/change-email/confirm` redeems the emailed email-change link (it strips the
fragment token before its first request). `/account/sessions` and
`/account/devices` list and revoke Browser sessions and Linked devices.

## Referrer policy

Every page is served under `Referrer-Policy: no-referrer`, stated by the
response header and by the shell's `<meta name="referrer">`, which comes before
anything the shell loads. `/authorize` is the one exception: its Approve and
Deny forms are native posts, and under no-referrer a browser sends them with
`Origin: null`, which the server's CSRF check refuses. `flip web` serves it
under `same-origin` in both places, rewriting the built shell's one
no-referrer meta tag; a shell it cannot rewrite exactly (missing, repeated, or
after a resource) is a 500, never a page whose header and meta disagree. The
loopback redirect after a decision sets its own no-referrer.

`src/referrerPolicy.js` is the client's copy of that route policy. A
document's policy is fixed when it loads, so `src/router.js` loads a new
document for any navigation that crosses the boundary -- sign-in completing
into `/authorize`, logout, an expired session, or any link out of it --
keeping push or replace, and stays client-side otherwise. Every history entry
of a document therefore shares its policy. A load out of `/authorize` first
switches the page to no-referrer, so the next document never learns the
request handle. `vite.config.js` applies the same policy to the dev server
that the browser tests run against.

## Checks

Run these commands from `web/`:

```sh
npm ci
npm run check
npm run test:browser
```

`npm run check` runs lint, DOM tests, and the production build. `npm test`
runs the DOM tests on its own. `npm run test:browser` starts Vite and runs
Playwright in desktop and mobile Chromium with mocked API responses. The
mocks are not hand-written: each file under `tests/fixtures/` holds live
server responses recorded by a Go e2e journey -- `authorize-responses.json` by
`e2e/cli_web_authorize_cold_start_test.go`, `session-responses.json` by
`e2e/cli_web_session_shell_test.go`, `recovery-responses.json` and
`resend-responses.json` by `e2e/cli_web_recovery_pages_test.go`, `workspace-responses.json` by
`e2e/cli_web_workspace_recommendations_test.go`, `ledger-responses.json` by
`e2e/cli_web_ledger_test.go`, `history-responses.json` by
`e2e/cli_web_history_views_test.go`, `preferences-responses.json` by
`e2e/cli_web_settings_preferences_test.go`, `account-responses.json` by
`e2e/cli_web_account_management_test.go`, `isolation-responses.json` (two
Accounts and a pending one) by `e2e/cli_web_account_isolation_test.go` --
which also fails when the
server stops answering exactly those bodies. After a deliberate server change,
regenerate the file with that journey's `-update` (for example
`cd e2e && go test . -run TestWebAuthorizeColdStart -update`) rather than
editing it. `tests/isolation.pw.js` proves Accounts stay apart across a
switch, delayed responses and a mid-use 401, and that nothing secret reaches
browser storage, URLs, the console or request headers; `tests/accessibility.pw.js`
runs pinned axe checks and keyboard-only flows. Set
`FLIP_TEST_CHROME` to the path of an installed Chrome executable to use it
instead of Playwright's downloaded Chromium.

In a restricted environment, point npm's cache at a writable directory before
`npm ci` (for example, `npm_config_cache=/tmp/flip-npm-cache npm ci`). Browser
tests also need permission to launch Chrome and bind Vite's loopback port. If
the sandbox denies either operation, run `npm run test:browser` in an
environment with those permissions; this does not require a different server
mode.

The generated `dist/` directory is gitignored. Build it before running the
compiled-server page-navigation e2e tests. `flip web` locates it beside
`bin/flip` and serves only its registered page routes, `/assets/*`, and the
favicon; it does not mount `dist/` as a catch-all filesystem.

## Manual Account QA

For a real HTTPS server, disposable journal, and SMTP capture service, run
`cd e2e && go run ./tools/qa` from the repository root. The launcher prints a
valid Plugin URL and each captured email link. See [e2e/README.md](../e2e/README.md)
for the full procedure.

Open a verification link in the **same browser profile** that started
registration. A different profile loses the saved return context, although
the pending Plugin request remains available in the original tab.
