# flip web client

This Vite app builds the pages served by `flip web` at its explicitly
registered routes. `/login` and `/register` submit to the Account API;
`/verify-email` redeems the emailed token. `/authorize` shows a read-only
preview of a pending RuneLite Plugin connection to a signed-in, verified
Account. It cannot approve or deny the request. The `/`, `/account`, and
`/account/sessions` pages are still placeholders.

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
mocks are not hand-written: `tests/fixtures/authorize-responses.json` holds
live server responses recorded by the Go e2e journey
`e2e/cli_web_authorize_cold_start_test.go`, which also fails when the server
stops answering exactly those bodies. After a deliberate server change,
regenerate the file with `cd e2e && go test . -run TestWebAuthorizeColdStart
-update` rather than editing it. Set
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
