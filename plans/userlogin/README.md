# Shared service implementation sequence

Status: NOT STARTED. Execute the numbered feature plans below.

## Target architecture

The existing application is a proof of concept, not a compatibility contract. Build one target architecture and port the CLI, React app, RuneLite plugin, tests, and documentation to it together. Breaking API/schema/config changes are expected. Do not retain old endpoints, payload aliases, optional-authentication compatibility modes, single-user runtime paths, or old scoring implementations just to keep old callers working. Browser cookies and plugin bearer tokens remain the two intentional authenticated transports.

Preserve valuable operator data through an explicit one-time conversion, not by preserving its old runtime representation. Conversion may rename columns, normalize units, remap IDs and references, and replace obsolete formats. Keep source backups and an external conversion report; do not add compatibility columns to the target schema merely to remember obsolete IDs. Historical prediction semantics remain provenance, not a requirement to run historical algorithms. Unknown historical facts stay unknown.

Old file/schema readers belong only in the migration tooling. Fresh installations create the target schema directly; normal runtime opens only the target schema and subsequent supported migrations. Port fixtures to the target contract; test the proof-of-concept conversion separately. There is no rolling upgrade or old-client grace period. Intermediate feature builds are development increments, not separately supported production modes.

- Keep one shared `journal.db`, with enforced account ownership. Multiple database files per user are not required. `market.db` remains global and rebuildable.
- Ownership, CSRF, rate limits, and cross-user tests ship with the first feature that needs them. They are not a late hardening phase. Do not expose an intermediate build publicly until all release criteria in step 13 pass.
- `run_id` currently doubles as a timestamp; the scheduler even offsets it by tier. Give all target runs database-generated integer identities and explicit millisecond timestamps; remap imported references during conversion. Update grading and all timestamp consumers in the same change. A composite user/timestamp key alone still collides within one user's requests.
- Scoring already supports horizon tiers. Preserve this bounded global cache, but remove personal budgets, recent buys, members filtering, blacklist, and personal floors from global admission. Keep sufficient cached measurements to apply personal gates without fetching history or rebuilding fill curves per request.
- `filterEvaluated` currently restores every item when exclusions empty the pool. Remove that fallback for personal exclusions. An empty shortlist is valid.
- `/api/quote/{item_id}` currently evaluates on demand and uses a global budget. Give it explicit personal allocation inputs and a bounded shared on-demand evaluation cache; recommendations must continue to use scheduler results only.
- Use standard device token polling via POST. GET status is a browser-only approval preview; it never returns tokens.
- Each account has one trading portfolio, corresponding to one RuneScape character and its single active game session. On an A → B game login, B may claim capture immediately, increment the server's capture version, and reattach existing offers by UUID. Active offers do not block takeover and A need not return or release capture.
- Uploads are fenced by both authenticated device and capture version. The durable outbox retains the origin, user, device and capture version assigned when observations were recorded. Old epochs cannot update current state. With valid credentials, their devices may submit historical evidence without relabeling; unknown or inconsistent offer identities remain unresolved and excluded from totals.
- Current slot occupancy is separate from historical offer outcome. Takeover includes terminal-but-uncollected occupants; an initialized full-slot snapshot may detach stale offers without inventing a completion. Associated observations are ordered by capture epoch and epoch-local sequence, with raw client timestamps preserved for clock-continuous timing analysis. Game logout immediately attempts a bounded outbox drain, but takeover never depends on successful delivery.
- Global scoring reduces CPU and API work; it does not reserve market liquidity across competing users. Predictions remain individual estimates, not a promise all users can achieve them concurrently.

## Execution and completion rules

Read `AGENTS.md`, `docs/model.md`, the relevant ADRs, this file,
`plans/userlogin/contracts/schema.md`, and the selected GitHub issue before
implementation. Read `contracts/api.md` for HTTP work. This README and the
contracts are reference material; GitHub Issues are the authoritative task and
feature-specification surface (see `docs/agents/issue-tracker.md`).

The sequence table below is an architecture map, not a list of local task
files. A row can be split into smaller independently reviewable issues; follow
the selected issue's stated scope, dependencies, and acceptance criteria rather
than implementing the whole row. Do not implement a later feature to make an
earlier feature's tests pass. Record durable dependency, security, and
performance evidence in the implementation or another repository artifact
named by the issue, and commit only after its acceptance checks pass.

Use `gpt-6-astra` for this security-sensitive migration, with `high` for integration work, `xhigh` for ownership/token/scoring/lifecycle changes, and `medium` for bounded preferences work. These are engineering recommendations. [Codex documents the model ID](https://learn.chatgpt.com/docs/models); [the model documentation lists supported effort values](https://developers.openai.com/api/docs/models/gpt-6-astra). Access depends on the executing account; if unavailable, record the failure rather than silently choosing another model.

| Step | Testable feature | Depends on | Effort | Relative size |
| --- | --- | --- | --- | --- |
| 01 | Account identity and controlled bootstrap | none | high | M |
| 02 | Owned journal migration and scoped repositories | 01 | xhigh | XL |
| 03 | Browser login and protected personal APIs | 02 | xhigh | L |
| 04 | Registration, verification, password/email recovery | 03 | high | L |
| 05 | Device authorization and revocable token families | 04 | xhigh | L |
| 06 | Single-writer capture and idempotent ingestion | 05 | high | L |
| 07 | Stored user preferences | 03 | medium | M |
| 08 | Shared scoring and personal recommendation journal | 06, 07 | xhigh | XL |
| 09 | Authenticated React dashboard and account pages | 04, 05, 07, 08 | high | L |
| 10 | RuneLite login, secure storage, owned outbox | 05, 06, 08, 09 | xhigh | XL |
| 11 | Account export, deactivation, and deletion | 09, 10 | xhigh | L |
| 12 | Administrator controls and security events | 11 | high | M |
| 13 | Backup/restore, health, and shared-service release | 12 | high | L |

Relative size includes meaningful tests and documentation; it is not a promise about unattended runtime. Large steps deliberately keep schema changes and every affected reader/writer together.

## Libraries and dependency policy

Reuse `database/sql`, `modernc.org/sqlite`, Cobra, swaggo, React/Vite, RuneLite's OkHttp/Gson, and existing test infrastructure. This feature justifies scoped authentication dependencies; it does not relax the ban on unnecessary numerical dependencies. Pin versions and lockfiles during each implementation, inspect supported runtimes/licenses, and run vulnerability checks. Do not use floating `@latest` in generated setup scripts.

- Password hashing: [`golang.org/x/crypto/argon2`](https://pkg.go.dev/golang.org/x/crypto/argon2), Argon2id; store algorithm, salt, and parameters in a versioned encoded hash. Reuse an established encoding helper if selected rather than implementing Argon2 itself.
- Browser sessions: [`github.com/alexedwards/scs/v2`](https://github.com/alexedwards/scs). Use its session lifecycle with a small SQLite store adapter on the existing journal pool; list/revoke metadata belongs in the schema contract.
- CSRF: [`github.com/gorilla/csrf`](https://github.com/gorilla/csrf), with same-origin checks and secure cookies. Do not implement a new token protocol.
- Rate limiting: [`golang.org/x/time/rate`](https://pkg.go.dev/golang.org/x/time/rate), with bounded per-principal/IP registries and cleanup.
- Email transport: [`github.com/wneessen/go-mail`](https://github.com/wneessen/go-mail), behind a transport interface and hermetic test sink.
- OAuth server: none. This originally selected [`ory/fosite`](https://github.com/ory/fosite) with a pinned release or reviewed revision supplying working RFC 8628 and refresh handlers, gated on step 05 verifying those handlers and a SQLite storage adapter with an integration test before any endpoint depended on them. That gate ran as issue #88 and **failed**: no tagged release implements RFC 8628, the only revision that does has no injectable clock and wants a transaction model the journal cannot supply, and it links `testing`, a mocking framework, gRPC and two tracing exporters into the `flip` binary. Step 05's device grant, token endpoints and refresh rotation are therefore hand-rolled directly over `internal/journal`'s step-05 repositories, per [`docs/contexts/accounts/adr/0001-hand-roll-the-device-grant.md`](../../docs/contexts/accounts/adr/0001-hand-roll-the-device-grant.md) with the evidence in [`docs/device-grant-library-review.md`](../../docs/device-grant-library-review.md). Do not reintroduce an OAuth server dependency without re-running that gate.
- Plugin credential storage: evaluate [`java-keyring`](https://github.com/javakeyring/java-keyring) through a small interface, verify Java 11 and RuneLite distribution compatibility. Test OS backends; if unavailable, use explicitly disclosed memory-only login, never plaintext disk fallback.
- Browser integration tests: use Playwright with the real Go server and existing React app. Do not replace the SPA framework to add authentication.

## Shared acceptance rules

Each HTTP feature updates annotations, concrete request/response types, generated Swagger, and `e2e/` in its own change. Run `go generate ./cmd/flip` with a pinned compatible swag CLI. Each storage change tests fresh and upgraded fixtures, `ErrSchemaTooNew`, foreign keys on multiple physical connections, rollback, and foreign-user lookups. Use temporary databases only; never rehearse on the operator's real journal.

Run affected Go tests and `go vet ./...`; use the full `go test ./internal/...` and `(cd e2e && go test ./...)` for storage/auth/scoring changes. UI work runs `npm run build`, `npm run lint`, and browser tests. Plugin work runs `./gradlew test --no-daemon` and `./gradlew build --no-daemon` from `runelite-plugin`. Record checks that could not run as limitations, not passes. `git diff --check` applies to every feature.

No plan executes deployment, deletes real accounts, sends real email, or migrates the live database during implementation. Build and test those capabilities using isolated fixtures. Final operational activation is a separate operator action.
