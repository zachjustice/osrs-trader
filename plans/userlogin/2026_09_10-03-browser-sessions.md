# Browser login and protected personal APIs

Status: NOT STARTED
Dependencies: 02
Model: `gpt-6-astra`
Reasoning effort: `xhigh`
Estimated scope: L (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-03-browser-sessions.md --tool codex --model gpt-6-astra --effort xhigh
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. The selected effort reflects cross-cutting correctness and security invariants.

## Outcome

Deliver browser authentication as a complete HTTP feature with repository ownership enforcement. Verified test fixtures can access their own history; users awaiting step 04 verification can inspect only account/auth state.

## Implementation

- Integrate SCS with the SQLite adapter and browser_sessions schema. Implement session fixation prevention, idle/absolute expiry, immediate revocation, and bounded active sessions.
- Add the six auth/session endpoints in API step 03 and GET /api/auth/csrf. Auth-required JSON routes return 401 instead of redirecting.
- Valid credentials for a pending account create a restricted browser session for account management. Trading/preferences/device approval/admin actions return 403 until verification; absent, wrong-password, disabled and deactivated logins share a generic failure.
- Build route-level public/browser/plugin policy registration with default denial. Plugin verification remains unavailable until step 05. Protect every existing personal handler, including last-buy, overrides, and all history derivatives.
- Bind repositories to middleware Principal; handlers never read a user_id for authorization. Verify ownership before parsing or exposing an offer's details.
- For target POST recommendations, quote, offers POST and observations POST, return 503 after authentication until their safe implementations arrive. Delete GET recommendations and /api/import registrations; do not retain compatibility handlers.
- Remove startup file import from the application. Use public page shells for login and protected-navigation redirects; React forms arrive later. There is no supported single-user HTTP mode.
- Add gorilla/csrf to cookie mutations and login; secure session cookies, same-origin policy, safe redirect validation, no-store responses, safe JSON errors, and production-origin validation.
- Add x/time/rate limits now: login 5 attempts/min per IP and normalized-email hash (burst 5), global hash-work concurrency 4; account/session mutations 30/min per user. Bound limiter entries and expire idle entries. Trusted proxy parsing accepts only explicitly configured proxy peers.
- Protect Swagger with admin sessions. Specify Cookie and future Bearer security definitions accurately, documenting CSRF headers separately.

## HTTP contract

Implement `contracts/api.md` step 03 exactly: csrf GET; login/logout POST; me/sessions GET; sessions/{id} DELETE. Port GET offers/flips/timeseries/top-items/last-buy and PUT overrides to the target types, millisecond timestamps/range parameters, ownership rules and status codes. Port consumers/tests in the same feature; do not accept old aliases. Development-only unavailable target endpoints are documented as 503.

## Schema contract

Add browser_sessions, hashed cookie keys and revoke tombstones per schema step 03. No market or personal trade columns change.

## Acceptance

- Real HTTP login/cookie jar test: correct credentials rotate session, absent/wrong/disabled accounts give indistinguishable login failures.
- Pending-account login can read /api/me and manage account settings, cannot read trade data or approve a plugin, and gains verified access after email verification without stale session-role caching.
- Missing/expired/revoked cookies get 401 on every private API. Revocation survives process restart and cannot be undone by an in-flight session save.
- Cross-origin login/logout/overrides/session deletion are refused; legitimate same-origin CSRF flow succeeds.
- A and B have different offers, flips, last-buy prices and overrides. A cannot target B's session or offer UUID; foreign and missing objects return the same 404.
- Protected page navigation redirects safely, APIs do not redirect, and account data is absent from public assets.
- Rate limits and trusted-proxy spoof resistance are deterministic tests.
- Update e2e and Swagger in this change; full Go checks pass.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
