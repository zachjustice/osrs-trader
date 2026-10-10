# Architecture

How the packages fit together and the cross-cutting rules no single package owns.

## Layers

```
cmd/flip ── composes everything; owns the wiki fetch pipeline (fetchStage, marketScorer)
   │
   ├─ internal/tradelog/web ─ HTTP: route policy, Principals, handlers
   │     takes a Market value from cmd/flip, so it never imports the fetch pipeline
   │
   ├─ market side                       personal side
   │  wiki → series → estimators        journal  (every journal.db query)
   │  → evaluate → snapshot             grade, backtest, tradelog/matching
   │  store (every market.db query)
   │
   └─ primitives, no database handle:
      auth, accounts, preferences, mail, taxes, config, ratelimit, tradelog/flipcopilot
```

- `snapshot` never imports `journal` or `preferences`, so a Market Snapshot
  cannot hold Account data: it has no way to reach any.
- `mail` never imports `tradelog/web`. A primitive below the HTTP layer
  duplicates small policies (canonical-origin validation) rather than import
  upward.
- Primitives hold no `*sql.DB`, so their rules are testable without a database;
  `journal` writes what they validate or hash.
- `dbboundary` has no production caller on purpose: its reflection tests prove
  no database handle escapes `journal` or `store`.

## Two databases

`market.db` is a cache anyone can rebuild; `journal.db` is the irreplaceable,
shared, multi-Account record. The boundary is the database, not the table: the
owning package (`store`, `journal`) composes every query against it, so owner
scoping is checkable in one package. `cmd/misses` and `cmd/profile` open
`market.db` directly; that is debt, not a pattern to extend.

### One invariant, one transaction

A repository method is a transaction, and a write spanning tables is one method
on the repository that owns the invariant. Callers never begin or commit one,
so no caller can leave half an invariant behind.

- **Account actions** name the change they authorize from a closed set
  (`ActivateVerifiedAccount`, `ReplacePasswordHash`, ...) rather than taking a
  callback with a `*sql.Tx`, which would let handler code write `users` again.
- **Credential changes revoke in the same transaction.** Password reset,
  password change and email change wrap themselves in
  `RevokingEveryCredential`, so there is no instant where the new password is
  live and an old session still is. The registry in `revocation.go` includes
  approved-but-unredeemed PKCE codes: they hold no session yet, but can mint
  one, so leaving them out would undo the reset.
- **Offer uploads** merge, pair duplicates and link accepted Decisions under one
  `BEGIN IMMEDIATE`, so a concurrent upload from another device cannot
  interleave.

Slow work runs before the transaction: Argon2id would hold SQLite's write lock
for tens of milliseconds. The write is then conditional on what was proven (for
example `PasswordChange.ExpectedHash`), so a concurrent change makes it match
no row instead of being overwritten.

## Serving requests

`SecureHandler()` and `Handler()` wrap one mux. Tests of handler correctness
use `Handler()`; tests of who may reach a handler use `SecureHandler()`. Keeping
the two separate lets each be tested without the other's setup.

Every route names a `RoutePolicy` (`policy.go`). Browser policies admit pending
Accounts so someone can fix a wrong email or a compromised password before
verifying; personal data needs `VerifiedBrowser`.

- **Current state, every request.** Principals are reloaded from the journal
  on each request, so a revocation or status change applies on the next call.
  Nothing is trusted from a session or token's contents.
- **Owner from the Principal.** Personal handlers reach rows only through
  `journalForPrincipal`. An owned row is not an authorized request, so no path,
  query, header, body field or config key names an owner.
- **Authenticate, then parse.** A target is resolved inside the caller's
  Portfolio before the body is decoded, so another Account's id and a missing
  id get byte-identical responses.
- **Uniform failure.** Any outcome a caller could use to probe Account state
  collapses into one answer and costs the same rate-limit budget: one 422 for
  every unusable action token, one `invalid_grant`, one 401, and the same 202
  whether an email is registered or not.
- **Commit, then mail.** An emailed action commits before `Transport.Send`,
  because a sent message cannot be recalled. A failed advisory after a
  committed change is reported, never rolled back.
- **No referrer, except to decide.** Page shells are `no-referrer` in header
  and meta; `/authorize` alone is `same-origin` so its native decision posts
  keep their Origin for the CSRF check. The client crosses that boundary only
  by loading a document ([`web/README.md`](../web/README.md#referrer-policy)).
- **The caller never sizes a transaction.** A route that writes without a
  credential validates first, spends a per-address budget, and cleans up in
  bounded batches.

## Market path

```
tick (no owner, no journal)
  fetch once → score each tier under snapshot.MarketConfig (Account values cleared)
  → snapshot.Store publishes all tiers as one generation

request (no fetch, no model pass)
  Store.Lookup(tier) → deep copy → Snapshot.Recommend(preferences, Portfolio)
  → saved Recommendation and response bytes, one transaction
```

The market is scored once per tick for everyone; a request only filters and
allocates, and because the Snapshot is scored with every Account value
cleared, no Account can remove another's candidates. A tier whose latest score is more than twice
`LiveShortlistIntervalSeconds` old answers 503 rather than serve stale prices.

On-demand Quotes for items outside the Snapshot share one cache keyed by
(generation, tier, item), never by Account. Personal checks run afterwards on a
copy, so one Account's warm entry answers another with that Account's own
values. The cache never evicts on another Account's traffic.

Repeated polls of one Snapshot are graded as one Exposure: they are copies of
one test of the strategy, not independent samples.

## Offer evidence

Devices report out of order and with their own clocks. Merging is therefore
monotonic, server receipt time never stands in for a client time, and timing
reads `Offers.TimingObservations`, which drops spans that cross devices or go
back in time. Duplicate pairing is permanent because unpairing would move
Decisions and overrides between Offers; `offer_pairing.go` lists the limits
this accepts.

The server reads no local file and has no import route. Flip Copilot history
enters only through the run-once `cmd/import-offer-history`.

## Deployment configuration

- **`FLIP_WEB_*` fails closed before any side effect**: no journal opens and no
  listener binds on a missing or malformed setting. Loopback relaxes nothing, so
  there is no development mode to leave on by accident. Forwarded headers are
  read only from a trusted immediate peer.
- **`FLIP_MAIL_*` is optional at startup, mandatory per route.** With none set,
  the server runs and mail-dependent routes answer 503; a partial setting
  fails startup like a malformed one. Nothing skips certificate
  verification; `FLIP_MAIL_SMTP_CA_FILE` adds roots instead.
- **`FLIP_WEB_REFRESH_RECOVERY_KEY_FILE` is the Plugin refresh recovery key**
  (ADR 0012, issue #233): a private file of `<version> <64 hex>` lines that
  encrypts each refresh rotation's result for its 24-hour recovery window. It
  must live outside the journal directory and its backups (`flip web` refuses
  otherwise) and is reread on every refresh. The highest version seals; retain
  an older version for 24 hours after adding a newer one. A missing, removed or
  replaced version is a retryable 503, never `invalid_grant`. Deployment and
  rotation steps are in [`local-https-runelite.md`](local-https-runelite.md#3-configure-and-start-flip-web).
- **Plugin access compatibility is selected at Browser approval.** Installed
  clients using `flip-runelite` retain 12-hour access, including when a newer
  Plugin refreshes their saved family. New connections from the persistent
  Plugin use `flip-runelite-persistent` and one-hour access. A reconnect
  creates a new 30-day idle, 90-day absolute family; a normal refresh moves
  only the idle deadline. An interrupted committed refresh can recover for
  at most 24 hours. Neither retry nor recovery moves a deadline. Existing
  pre-refresh sessions receive no refresh credential by migration and end at
  their original expiry. Keep the legacy client ID available during rollout;
  removing it requires a separate supported-upgrade decision.
- **Local HTTPS for RuneLite** is documented in [`local-https-runelite.md`](local-https-runelite.md).
- **`FLIP_WEB_LOCAL_USER_ID` is temporary.** It serves the shipped Plugin over
  plain loopback HTTP with frozen route copies (`insecure_local_*.go`) and
  bypasses `SecureHandler` entirely. Delete it once the Plugin uses bearer
  credentials.

## Testing strategy

- **Race checks run separately in CI.** The `go-race` job in
  [PR CI](../.github/workflows/pr-ci.yml) runs the full `internal` and `cmd`
  suites on Go changes, in parallel with `go`, and uploads `race.json` on
  success or failure. Agents run `go test -race -short <touched packages>` to
  stay within their 10-minute command limit; CI runs without `-short`. CI also
  passes `-gcflags=all=-d=checkptr=0`: `checkptr` is race mode's default
  instrumentation of `unsafe` conversions, it roughly doubles the cost of
  modernc's transpiled SQLite, and this repo has no `unsafe` code for it to
  check. The race detector itself stays on.
- **Real SQLite, not fakes.** Owner scoping rests on composite foreign keys, the
  per-connection `_foreign_keys` pragma and owner-scoped conflict targets; a
  fake would pass while scoping was broken. A test that seeds rows itself opens
  its connection with `_foreign_keys=on`, since the pragma defaults off. Tests
  that need only an empty journal take it from `journaltest.Fresh`, which
  copies a template file instead of running the schema DDL again; a parity
  test pins the copy to what `Open` creates, and tests about creating or
  upgrading a journal still call `Open` on a path of their own.
- **Consumers declare narrow interfaces.** `journal` and `store` export
  concrete types; a consumer that needs a seam declares its own.
- **Source guards, not review.** `consumers_test.go` fails on personal-table SQL
  outside `internal/journal` and on legacy second-precision columns. It reads
  string literals, not comments, so discussing an old name stays allowed.
- **Contracts span process boundaries.** e2e builds journals from the schema
  golden, and the Plugin DTO goldens bind server responses to the Java DTOs, so
  either side changing alone fails a test.
- **Hermetic seams** (`FLIP_API_BASE`, `FLIP_NOW`, `FLIP_MARKET_TICK_SECONDS`)
  are for tests, not configuration. e2e points `flip web` at a closed port
  unless a test supplies a fake market API, so no test reaches the real wiki.
