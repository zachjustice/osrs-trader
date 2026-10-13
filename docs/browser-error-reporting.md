# Browser error reporting

Operator steps for the hosted reporting that
[ADR 0014](adr/0014-relay-browser-failures-to-sentry-eu.md) chose. Pages post
failures to `POST /api/client-errors`, and `flip web` relays them to Sentry.
The browser never contacts Sentry.

## Configure

| Variable | Value |
|---|---|
| `FLIP_ERROR_REPORTING_DSN` | The project's DSN: `https://<public key>@<ingest host>/<project id>`. A DSN with a secret key is refused. |
| `FLIP_ERROR_REPORTING_ENVIRONMENT` | `production`, or the deployment's own lowercase name. |
| `FLIP_ERROR_REPORTING_CA_FILE` | Optional. Extra PEM roots for a provider behind a private CA. |

Set none of them to run without reporting. `flip web` then prints `Browser error
reporting is not configured` and discards valid reports. Setting only some of
them fails startup, as a partial `FLIP_MAIL_*` setting does.

The release is the commit `flip web` already stamps on Recommendations: `git
rev-parse HEAD` run beside the binary. Build the binary and `web/dist` from the
same checkout.

## Upload source maps for each release

`npm run build` writes `web/dist/assets/*.js.map` without a reference from the
bundles. `flip web` never serves them. Upload them from the deploy checkout
with an auth token that never reaches the server:

```sh
SENTRY_AUTH_TOKEN=... npx @sentry/cli sourcemaps upload \
  --url https://de.sentry.io --org <org> --project <project> \
  --release "$(git rev-parse HEAD)" --url-prefix '~/assets' web/dist/assets
```

Frames arrive as `<FLIP_WEB_ORIGIN>/assets/<bundle>.js`, and `~/assets` matches
them on any origin.

## Verification checklist

Run it when setting up a project and after any change to reporting code or
provider settings.

1. **Region.** Create the organization in the EU region (`de.sentry.io`). The
   region cannot change later; moving it means creating a new organization.
2. **Separation.** Use one project per deployment, each with its own
   `FLIP_ERROR_REPORTING_ENVIRONMENT`. Never reuse the production DSN for QA or
   staging. `tools/qa` and the e2e harness clear these variables.
3. **Access.** Keep a single member with two-factor authentication required,
   and email alerts only. Add no integrations that forward events.
4. **Retention.** Keep the plan's 30-day lookback; do not buy longer
   retention for these projects.
5. **Privacy settings.** In each project, enable Data Scrubbing with its
   default rules and Prevent Storing of IP Addresses. These are a second
   defence; the relay never sends a person's IP or any request data.
6. **Startup.** Deploy with the variables set. Confirm the startup output no
   longer says reporting is not configured.
7. **Delivery.** Open the production site, run
   `Promise.reject(new Error('reporting check'))` in the browser console, and
   find the event within a minute. Then inspect its JSON:
   - The title is "A promise rejection was not handled". The message
     `reporting check` must be absent.
   - The only tags are `route` (a route path such as `/login`) and `failure`.
     `environment` and `release` are set.
   - There is no `user`, `request`, breadcrumb or IP address, and no URL other
     than frames under `/assets/`.
8. **Symbolication.** After a real failure, confirm the stack shows source
   files. If it does not, run `npx @sentry/cli sourcemaps explain <event id>`.
9. **Maps stay private.** `curl -sI <origin>/assets/<bundle>.js.map` answers
   404.
10. **Outage.** In a non-production deployment, point the DSN at an
    unreachable host. Pages, sign-in and the recovery view's Try again and
    Reload page keep working. The server log reports `error report not
    delivered`.

Automated coverage of the same contract:

- `web/tests/reporting.pw.ts`: canaries in forms, URL, cookies, storage,
  history state and console stay out of reports; relay failures leave the page
  usable.
- `internal/tradelog/web/client_errors_api_test.go` and
  `internal/errorreport`: closed grammar, credential refusal, outgoing event
  shape and provider failures.
- `e2e/cli_web_client_errors_test.go`: the compiled server delivering to a
  fake provider.
