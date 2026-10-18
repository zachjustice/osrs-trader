# Architecture

How the packages fit together and the cross-cutting rules no single package owns.

Frontend boundaries and verification: [web/AGENTS.md](../web/AGENTS.md), with
consequential choices in [ADR 0013](adr/0013-account-scoped-typescript-frontend.md).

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
      auth, accounts, access, preferences, mail, errorreport, taxes, config,
      ratelimit, tradelog/flipcopilot
```

- `snapshot` never imports `journal` or `preferences`, so a Market Snapshot
  cannot hold Account data: it has no way to reach any.
- `mail` never imports `tradelog/web`. A primitive below the HTTP layer
  duplicates small policies (canonical-origin validation) rather than import
  upward.
- `access` decides one owned Character's advice from journal facts the caller
  reads first. Every advice route, the Character DTO and detection share it,
  and the HTTP API alone applies it: CLI research is unmetered.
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

Opening an older journal normally upgrades it after a checked backup. Version
22 is the exception when pre-Character trading records exist: an ordinary open
refuses because the journal cannot identify their Character. Stop long-lived
`flip` processes, find the Character's decimal RuneLite account hash in the
Plugin's local binding, then run
`flip journal upgrade --user <account id> --account-hash <hash> --display-name <name>`.
The command attributes those records to that Character and takes the usual
checked backup. Rebuild and restart the long-lived processes afterward. An
older journal without trading records needs no mapping and upgrades on open.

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
- **Offer uploads** merge, pair duplicates, link accepted Decisions and
  allocate newly received counted buys to Free tier ideas under one
  `BEGIN IMMEDIATE`, so a concurrent upload from another device cannot
  interleave or count a buy twice.
- **Free tier advice** reads the Account's use count, decides exhaustion, opens
  the Usage window and records its ideas under one `BEGIN IMMEDIATE`; a trigger
  refuses overlapping windows, so racing first requests share one window, and
  no use can land between the access decision and the advice it shapes.
- **The first Character link** creates the link, makes it the Primary character
  and assigns the free slot under one `BEGIN IMMEDIATE`, so two RuneLite windows
  detecting different Characters at once connect exactly one; the other needs
  confirmation.
- **Confirming a Character** links the identity its pending connection names
  and reads capacity inside the same `BEGIN IMMEDIATE`, so two confirmations
  racing for the last slot assign exactly one, and a retried confirmation finds
  its recorded outcome instead of linking again.
- **Assigning, free-replacing and releasing** a Character each read capacity
  and write under one `BEGIN IMMEDIATE`; the partial unique indexes on
  `character_assignments` hold one effective assignment per Character and per
  slot. Release only ends the assignment row, so the slot keeps its last
  holder, and detection never writes assignments, so a release sticks.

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
- **Owner from the Principal.** Personal handlers reach an Account only through
  `journalForPrincipal`. Portfolio handlers resolve the path's Character inside
  that Account before opening its Portfolio. A body, query, header or config key
  cannot choose an Account or Character.
- **Authenticate, then parse.** After credential policy checks, resolve the
  Character inside the caller's Account and any path-addressed record inside
  its Portfolio before decoding the body. Unknown and foreign Characters get
  byte-identical 404 responses; owned records follow the same rule.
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
`MarketSnapshotIntervalSeconds` old answers 503 rather than serve stale prices.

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
- **Plugin access lasts one hour and renews by refresh.** The Plugin is the one
  public client `flip-runelite`. A reconnect creates a new 30-day idle, 90-day
  absolute family; a normal refresh moves only the idle deadline. An
  interrupted committed refresh can recover for at most 24 hours. Neither
  retry nor recovery moves a deadline. The Plugin is upgraded together with
  the server; older builds get no compatibility path and reconnect instead.
- **`FLIP_ERROR_REPORTING_*` is optional at startup** like `FLIP_MAIL_*`:
  none set discards browser failure reports, and a partial setting fails
  closed. The server, not the page, holds the DSN and relays a closed report
  grammar to Sentry's EU region ([ADR 0014](adr/0014-relay-browser-failures-to-sentry-eu.md),
  [operator checklist](browser-error-reporting.md)). Tests and `tools/qa`
  clear these variables so they never report to a real project.
- **Local HTTPS for RuneLite** is documented in [`local-https-runelite.md`](local-https-runelite.md).
- **There is no unauthenticated mode.** The loopback local mode and its
  `FLIP_WEB_LOCAL_USER_ID` switch are gone: `flip web` serves only
  `SecureHandler`, `LoadSecurityConfig` refuses the old variable at startup
  (it names it and says it was removed), and the Plugin has one server
  setting, the origin. With none set the Sidebar shows the disconnected state.

## Testing strategy

- **Real SQLite, not fakes.** Owner scoping rests on composite foreign keys, the
  per-connection `_foreign_keys` pragma and owner-scoped conflict targets; a
  fake would pass while scoping was broken. A test that seeds rows itself opens
  its connection with `_foreign_keys=on`, since the pragma defaults off.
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
