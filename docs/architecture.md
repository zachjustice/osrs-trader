# Architecture

How the packages fit together and the cross-cutting rules no single package owns.

Frontend boundaries and verification: [web/AGENTS.md](../web/AGENTS.md), with
consequential choices in [ADR 0013](adr/0013-account-scoped-typescript-frontend.md).

## Layers

```
cmd/flip ── composes everything; owns the wiki fetch pipeline (fetchStage, marketScorer)
   │         flip scorer runs the market cycle; flip web serves (two processes)
   │
   ├─ internal/tradelog/web ─ HTTP: route policy, Principals, handlers
   │     installs generation files from flip scorer; takes a one-item Market
   │     from cmd/flip for on-demand Quotes, so it never imports the pipeline
   │
   ├─ market side                       personal side
   │  wiki → series → estimators        journal  (every journal.db query)
   │  → evaluate → snapshot             grade, backtest, tradelog/matching
   │  store (every market.db query)
   │
   └─ primitives, no database handle:
      auth, accounts, access, mail, errorreport, taxes, config,
      ratelimit, deletionledger, tradelog/flipcopilot
```

- `snapshot` never imports `journal`, so a Market Snapshot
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

In production the boundary is also a Unix one
([ADR 0021](adr/0021-score-the-market-outside-flip-web.md)). `flip scorer` and
`flip collect` run as the `flip-market` user, which owns `market.db`, their
wiki cache and the generation directory, and cannot read `flip`'s state:
`journal.db`, its pre-upgrade copies and the Deletion receipt ledger. `flip
web` runs as `flip`, opens no `market.db`, and can read the generation
directory but not write it. The release declares the market user and its
directories in `deploy/sysusers.d` and `deploy/tmpfiles.d`
([deployment](deployment.md#host-setup)).

Opening an older journal upgrades it after a checked backup
([ADR 0011](adr/0011-upgrade-journal-on-open.md)). A pre-Character journal
holding trades refuses instead, and its error names the `flip journal upgrade`
command that attributes them to one Character.

`flip journal backup` takes the same checked `VACUUM INTO` copy of a live
journal (`journal.TakeSnapshot`), and `internal/journalbackup` encrypts it,
with the Deletion receipt ledger read after the snapshot, to public `age`
recipients only, so the host writes backups it cannot read
([runbook](journal-backup.md)). `--publish` hands the artifact to
`internal/artifactstore`, the off-host store seam, whose host-side half can
only create new objects in an S3-compatible bucket configured by
`FLIP_BACKUP_S3_*`; retention is the bucket's lifecycle and restore uses the
provider's tooling.

`flip journal export-research` reads the same snapshot into a new
journal-format file that agents may read: every Account's trading record under
ids drawn fresh for each export, with a manifest beside it. An allowlist in
`internal/journal` (`researchTables`) names every column that leaves; a test
fails on a schema column neither listed nor excluded, so a new column stays
out until someone decides. Personal commands run on the export with
`--user <pseudonym>`.

### One invariant, one transaction

A repository method is a transaction, and a write spanning tables is one method
on the repository that owns the invariant. Callers never begin or commit one,
so no caller can leave half an invariant behind.

- **Account actions** name the change they authorize from a closed set
  (`ActivateVerifiedAccount`, `ReplacePasswordHash`, ...) rather than taking a
  callback with a `*sql.Tx`, which would let handler code write `users` again.
- **Credential changes revoke in the same transaction.** Password reset and
  email change redeem their action under `RevokingEveryCredential`; password
  change proves the current password instead and calls the same revocation
  inside its own transaction. Either way there is no instant where the new
  password is live and an old session still is. The registry in `revocation.go` includes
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
- **Deleting a paying Account** writes a Cancellation obligation holding only
  the Stripe Customer and Subscription references, then removes the billing
  rows in the same transaction. Removing them removes the Customer mapping, so
  late reconciliations and signed events grant nothing. Stripe is called after
  the commit, and the billing sweep retries until Stripe confirms.
- **Erasing an Account** (`flip accounts delete`, `EraseAccount`) retains that
  obligation, deletes every owned row children-first, anonymizes Security
  events and refuses to commit if any new foreign-key violation appears. The
  Deletion receipt is written to its ledger (`internal/deletionledger`) before
  the transaction, so a committed erasure always has one, and every backup
  after it carries the receipt. `flip accounts restore-check` decrypts a
  backup in a private directory, reapplies the newest backup's receipts with
  the same erasure in one transaction that also ends every restored
  credential, checks the copy, and only then links it to a path that did not
  exist ([runbook](account-deletion.md)).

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
- **Never framed or sniffed.** Every response `SecureHandler()` writes, errors
  included, refuses framing and MIME sniffing, so no other site can overlay
  `/authorize` to steer an Approve. A non-loopback origin also gets HSTS, never
  with `includeSubDomains` or `preload`. flip sets these, not the proxy.
- **The caller never sizes a transaction.** A route that writes without a
  credential validates first, spends a per-address budget, and cleans up in
  bounded batches.
- **Bounded work in flight.** Below the origin check, `SecureHandler()` runs at
  most eight ordinary requests at once, with up to 64 more waiting at most five
  seconds each (`in_flight.go`). `/health` and static files use this bound too.
  A request beyond it is refused `503 server_busy` with `Retry-After` before
  any session, token or journal read. Recommendation authentication, Character
  resolution and replay/allowance checks run ahead of this queue, in their own
  lane of four running and 64 waiting, so an Account beyond its allowance gets
  429 promptly; an admitted new Recommendation leaves that lane, then waits for
  a work slot for scoring and commit. Work that holds a Snapshot copy or writes
  a Recommendation remains bounded.
  Caddy caps bodies at 2 MiB and buffers 2,097,153 bytes before proxying.
  Caddy proxies as soon as its buffer fills, even without EOF; the one-byte
  gap forces every allowed body to finish before it reaches a flip slot.
- **Answer before the proxy gives up.** A request `SecureHandler()` has not
  completed 20 seconds after it arrived, queue wait included, is
  answered `503 server_busy` with `Retry-After` and its context is canceled
  (`response_deadline.go`), so Caddy's 30-second `response_header_timeout`
  never turns slow work into a 504. Responses are buffered until the handler
  returns, so a timeout cannot expose a partial answer. The late handler
  keeps its in-flight slot until it returns; its writes are discarded.
- **Slow requests say where they waited.** A request `SecureHandler()` takes
  over 250 ms to answer logs one `slow request` line (`request_timing.go`):
  its route pattern, status, arrival, total, wait for a work slot, a
  Recommendation's preflight wait, and the running time left. It never names
  the path, so no Account, Character or query value reaches the log.

## Market path

```
flip scorer cycle (its own process; no owner, no journal)
  fetch once → score each tier under snapshot.MarketConfig (Account values cleared)
  → one snapshot.Generation: every tier's Snapshot and every listed item's
    Prefilter measurement → one file, FLIP_GENERATION_DIR/current

flip web loader (no fetch, no model pass, no market.db)
  at startup, then a poll a second → read the replaced file
  → snapshot.Store installs it whole, rotating the on-demand Quote cache

request (no fetch, no model pass)
  Store.Lookup(tier) → deep copy → Snapshot.Recommend(profile, Portfolio)
  → saved Recommendation and response bytes, one transaction
```

A generation is everything a request reads about the market
([ADR 0021](adr/0021-score-the-market-outside-flip-web.md)): its number, its
outcome (scored, failed with its cause, or partial), the cycle's start and
completion times, each tier's Snapshot, and the Prefilter measurement of every
item `/mapping` lists, not only the roughly 1,000 the Prefilter admits.
Recommendations, Quotes and `/health` read the installed generation.

The market is scored once per cycle for everyone; a request only filters and
allocates, and because the Snapshot is scored with every Account value
cleared, no Account can remove another's candidates. A tier whose latest score is more than twice
`MarketSnapshotIntervalSeconds` old answers 503 rather than serve stale prices.
`flip web` judges that by its own copy of the interval and its own clock, so a
stopped or starved scorer needs no signal: its last generation goes stale.

`GET /health` answers 503 by that same rule, and also when the journal or
scheduler is unhealthy, so a monitor sees unavailable exactly when
Recommendations are. The scheduler condition keeps its name from when `flip
web` scored in-process: it is unhealthy when no generation has been installed
within two intervals, the newest installed generation is a failed cycle, or
none has loaded since startup. It reads only state the server already holds, so polling
it cannot fetch, score, write or spend the upstream budget. For the same
reason it never opens journal.db itself, which is why `flip web` opens the
journal at startup instead of on first use.

An on-demand Quote for an item outside the Snapshot fetches that item's wiki
data and runs its one-item model pass, but takes the item's Prefilter
measurement from the same generation, so no Quote opens `market.db`. A listed
item that generation did not measure, like one whose fetch failed, exists but
answers 503 until a generation measures it.

On-demand Quotes for items outside the Snapshot share one cache keyed by
(generation, tier, item), never by Account. Personal checks run afterwards on a
copy, so one Account's warm entry answers another with that Account's own
values. The cache never evicts on another Account's traffic.

### The scorer

`flip scorer` runs the cycle outside `flip web`
([ADR 0021](adr/0021-score-the-market-outside-flip-web.md)), as its own
process and service. It runs until SIGINT or SIGTERM, starts a cycle at once
and then one every `MarketSnapshotIntervalSeconds`, and logs a `market pass`
stage line per cycle. It resolves the operator configuration `flip web` does,
needs no `FLIP_WEB_*` setting and never opens `journal.db`. `flip web` runs no
cycle and opens no `market.db`.

Each generation, scored, failed or partial, replaces one file, `current`, in
the directory `FLIP_GENERATION_DIR` names (default `data/generations`, relative
to the working directory). Both processes find it through that one variable,
so moving it is a change to both service units and none to the code. A write
goes to a temporary file in the same directory, is synced and is renamed over
`current`, so a reader sees one whole generation or the one before.

- **Numbers never repeat.** `published`, beside `current`, holds the highest
  number ever published, written before the generation itself. A restarted
  scorer continues from it, and refuses to start when it cannot read it rather
  than guess low.
- **A shutdown is not a failed market.** A cycle cut short by the scorer's own
  signal publishes nothing, so a restart leaves the last generation current.
- **The file names its format version**: a codec revision and a digest of the
  encoded types' layout, so a field added to an Evaluation changes the version
  without anyone remembering to. `snapshot.LoadGeneration` refuses an unknown
  version, a truncated file, trailing bytes and a payload that fails its
  checksum. `snapshot` owns the format because it holds the Snapshot's
  unexported fields; it still is independent of `journal`.
- **`flip web` loads before it serves.** It reads the current generation at
  startup, so a restart answers Recommendations at once while that generation
  is fresh, and then notices a replaced file within a second by its identity,
  size and time. A refused file installs nothing and is logged once; the
  installed generation ages out under the two-interval rule, as if the scorer
  had stopped. A generation numbered no higher than the installed one is
  ignored and logged.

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

Production is one host with Caddy in front of one `flip web` per journal and
one `flip scorer` beside it, as systemd services ([`deployment.md`](deployment.md)):
one failure domain, recovered from the hourly encrypted off-host backup.

- **`FLIP_GENERATION_DIR` is the generation directory** for `flip scorer`
  and `flip web`. It is an environment variable
  rather than a `config.yaml` key because the two processes may run as
  different users with different working directories, and both units must name
  the same absolute path.
- **`FLIP_WEB_*` fails closed before any side effect**: no journal opens and no
  listener binds on a missing or malformed setting. `flip web` serves only
  `SecureHandler()` and loopback relaxes nothing, so there is no development
  mode to leave on by accident. Forwarded headers are
  read only from a trusted immediate peer, and `FLIP_WEB_TRUSTED_PROXIES` has
  no default: `none` or the proxy's address is always written down.
- **`FLIP_MAIL_*` is optional at startup, mandatory per route.** With none set,
  the server runs and mail-dependent routes answer 503; a partial setting
  fails startup like a malformed one. Nothing skips certificate
  verification; `FLIP_MAIL_SMTP_CA_FILE` adds roots instead.
- **`FLIP_WEB_REFRESH_RECOVERY_KEY_FILE` is the Plugin refresh recovery key**:
  a private file of `<version> <64 hex>` lines that encrypts each refresh
  rotation's result for its 24-hour recovery window. It must live outside the
  journal directory and its backups (`flip web` refuses otherwise) and is
  reread on every refresh. A missing, removed or replaced version is a
  retryable 503, never `invalid_grant`. Deployment and rotation steps are in
  [`local-https-runelite.md`](local-https-runelite.md#3-configure-and-start-flip-web);
  Plugin credential lifetimes and recovery are decided in
  [ADR 0012](adr/0012-rotate-plugin-refresh-credentials.md).
- **`FLIP_ERROR_REPORTING_*` is optional at startup** like `FLIP_MAIL_*`:
  none set discards browser failure reports, and a partial setting fails
  closed. The server, not the page, holds the DSN and relays a closed report
  grammar to Sentry's EU region ([ADR 0014](adr/0014-relay-browser-failures-to-sentry-eu.md),
  [operator checklist](browser-error-reporting.md)).
- **Local HTTPS for RuneLite** is documented in [`local-https-runelite.md`](local-https-runelite.md).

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
  are for tests, not configuration. e2e starts `flip scorer` beside `flip web`
  under the same seams and points both at a closed port unless a test supplies
  a fake market API, so no test reaches the real wiki.
