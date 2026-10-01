# Shared service implementation sequence

Status: IN PROGRESS. GitHub Issues are the authoritative task surface (see
`docs/agents/issue-tracker.md`); this file and `contracts/` are reference.

## Target architecture

The existing application is a proof of concept, not a compatibility contract. Build one target architecture and port the CLI, React app, RuneLite plugin, tests, and docs to it together. Do not keep old endpoints, payload aliases, optional-auth modes, single-user runtime paths, or old scoring code for old callers. Browser cookies and Plugin bearer credentials are the two authenticated transports.

Carry valuable operator data over with explicit one-time conversion, not by keeping its old runtime representation. Old readers live only in conversion tooling; fresh installs create the target schema directly. Unknown historical facts stay unknown.

- One shared `journal.db` with enforced Account ownership; `market.db` stays global and rebuildable.
- Ownership, CSRF, rate limits, and cross-Account tests ship with the first feature that needs them. Nothing is exposed publicly until step 13 passes.
- Runs have database-generated integer IDs and explicit millisecond timestamps; nothing treats an ID as a time.
- Scoring keeps its bounded global horizon-tier cache. Personal budgets, recent buys, members filtering, blacklist, and floors apply per request from cached measurements. An empty shortlist is valid; there is no excluded-item fallback.
- Quotes take explicit personal allocation inputs and use a bounded on-demand evaluation cache; recommendations use scheduler results only.
- Plugin authorization is Authorization Code + S256 PKCE with an ephemeral numeric-loopback callback. It issues one non-refreshable 12-hour access credential held only in Plugin memory; reconnecting goes through the browser again and reuses the Linked device by hint.
- Each Account has one Portfolio: one RuneScape character, with at most one active game session. Linked devices may observe it in turn and deliver late. An Offer only moves forward, so its current state is an order-independent monotonic merge of all evidence from any device; late evidence is applied, not fenced off.
- Departure from a slot is a permanent fact separate from the outcome, and Slot occupancy is derived from it. An Offer first found mid-life at login is `adopted` and is paired with late posted evidence for the same order, so it is never counted twice.
- Global scoring saves CPU and API work; it does not reserve liquidity across users.

## Sequence

A row may be split into smaller issues; follow the selected issue's scope and acceptance criteria. Do not implement a later feature to make an earlier one's tests pass.

| Step | Testable feature | Depends on |
| --- | --- | --- |
| 01 | Account identity and controlled bootstrap | none |
| 02 | Owned journal migration and scoped repositories | 01 |
| 03 | Browser login and protected personal APIs | 02 |
| 04 | Registration, verification, password/email recovery | 03 |
| 05 | Loopback PKCE Plugin authorization and Linked devices | 04 |
| 06 | Order-independent, idempotent Offer ingestion | 05 |
| 07 | Stored user preferences | 03 |
| 08 | Shared scoring and personal recommendation journal | 06, 07 |
| 09 | Authenticated React dashboard and account pages | 04, 05, 07, 08 |
| 10 | RuneLite browser login, partitioned outbox, slot reconciliation | 05, 06, 08, 09 |
| 11 | Account export, deactivation, and deletion | 09, 10 |
| 12 | Administrator controls and security events | 11 |
| 13 | Backup/restore, health, and shared-service release | 12 |

## Dependencies

Reuse `database/sql`, `modernc.org/sqlite`, Cobra, swaggo, React/Vite, RuneLite's OkHttp/Gson, and existing test infrastructure. Pin versions and lockfiles, check licenses and runtimes, and run vulnerability checks; no floating `@latest`.

- Passwords: [`golang.org/x/crypto/argon2`](https://pkg.go.dev/golang.org/x/crypto/argon2) Argon2id in a versioned encoded hash.
- Browser sessions: [`github.com/alexedwards/scs/v2`](https://github.com/alexedwards/scs) with a SQLite store on the journal pool.
- CSRF: [`github.com/gorilla/csrf`](https://github.com/gorilla/csrf) plus same-origin checks.
- Rate limiting: [`golang.org/x/time/rate`](https://pkg.go.dev/golang.org/x/time/rate) with bounded, expiring registries.
- Email: [`github.com/wneessen/go-mail`](https://github.com/wneessen/go-mail) behind a transport interface with a hermetic test sink.
- Plugin authorization: a small in-repo PKCE implementation; no OAuth server library, refresh tokens, or OS keyring.
- Browser tests: Playwright against the real Go server and React app.

## Shared acceptance rules

HTTP features update Swagger annotations, concrete DTOs, the generated spec (`go generate ./cmd/flip`), and `e2e/` in the same change. Storage changes test fresh and upgraded journals, `ErrSchemaTooNew`, foreign keys across physical connections, rollback, and foreign-Account lookups, on temporary databases only.

Run affected Go tests and `go vet ./...`; storage, auth, and scoring changes run `go test ./internal/...` and `(cd e2e && go test ./...)`. UI work runs `npm run build`, `npm run lint`, and browser tests. Plugin work runs `./gradlew test build --no-daemon`. Report checks that could not run as limitations. `git diff --check` always applies.

No plan deploys, deletes real Accounts, sends real email, or migrates the live journal. Operational activation is a separate operator action.
