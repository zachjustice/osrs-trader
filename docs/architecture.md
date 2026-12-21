# Architecture

Cross-cutting rules no single package owns. Frontend: [web/AGENTS.md](../web/AGENTS.md)
and [ADR 0013](adr/0013-account-scoped-typescript-frontend.md).

## Layers

```
cmd/flip ── composes everything; owns the wiki fetch pipeline (fetchStage, marketScorer)
   │         `flip scorer` scores the market; `flip web` serves (two processes)
   │
   ├─ internal/tradelog/web ─ HTTP: route policy, Principals, handlers
   │     installs scorer generations; gets a one-item Market from cmd/flip for
   │     on-demand Quotes, so it never imports the pipeline
   │
   ├─ market side                       personal side
   │  wiki → series → estimators        journal  (every journal.db query)
   │  → evaluate → snapshot             grade, backtest, tradelog/matching,
   │                                    datasummary
   │  store (every market.db query)
   │
   └─ primitives, no database handle:
      auth, accounts, access, mail, errorreport, taxes, config,
      ratelimit, deletionledger, tradelog/legacyoffers, httpsverify,
      tlsprobe
```

- `snapshot` never imports `journal`, so a Market Snapshot cannot hold Account
  data.
- Primitives never import upward (`mail` never imports `tradelog/web`); they
  duplicate small policies such as canonical-origin validation instead. They
  hold no `*sql.DB`, so their rules test without a database; `journal` writes
  what they validate or hash.
- `access` decides one owned Character's advice from journal facts the caller
  reads first. Every advice route, the Character DTO and detection share it;
  only the HTTP API applies it (CLI research is unmetered).
- `dbboundary` has no production caller: its reflection tests prove no
  database handle escapes `journal` or `store`.

## Two databases

`market.db` is a rebuildable cache; `journal.db` is the irreplaceable,
multi-Account record. The owning package (`store`, `journal`) composes every
query against its database, so owner scoping is checkable in one place.
`cmd/misses` and `cmd/profile` opening `market.db` directly is debt, not a
pattern.

In production the boundary is also a Unix one
([ADR 0021](adr/0021-score-the-market-outside-flip-web.md)): `flip scorer` and
`flip collect` run as `flip-market`, owning `market.db`, their wiki cache and
the generation directory, and cannot read `flip`'s journal, its pre-upgrade
copies or the Deletion receipt ledger. `flip web` runs as `flip`, opens no
`market.db`, and can read but not write the generation directory
(`deploy/sysusers.d`, `deploy/tmpfiles.d`; [host setup](deployment.md#host-setup)).

Opening an older journal upgrades it after a checked backup
([ADR 0011](adr/0011-upgrade-journal-on-open.md)); a pre-Character journal with
trades refuses, naming `flip journal upgrade`. `flip journal backup` takes the
same checked `VACUUM INTO` copy, and `internal/journalbackup` encrypts it (with
the Deletion receipt ledger, read after the snapshot) to public `age`
recipients only, so the host cannot read its own backups. `--publish` uploads
through `internal/artifactstore`, which can only create objects in the
`FLIP_BACKUP_S3_*` bucket ([runbook](journal-backup.md)).

`flip journal export-research` reads the same snapshot into a new
journal-format file that agents may read: every Account's trading record under
ids drawn fresh for each export, with a manifest beside it. An allowlist in
`internal/journal` (`researchTables`) names every column that leaves; a test
fails on a schema column neither listed nor excluded, so a new column stays
out until someone decides. Personal commands run on the export with
`--user <pseudonym>`.

### One invariant, one transaction

A repository method is a transaction; a write spanning tables is one method on
the repository owning the invariant. Callers never begin or commit one.

- **Account actions** name their change from a closed set
  (`ActivateVerifiedAccount`, `ReplacePasswordHash`, ...), never a `*sql.Tx`
  callback that would let handlers write `users`.
- **Credential changes revoke in the same transaction**
  (`RevokingEveryCredential`; password change calls the same revocation), so a
  new password is never live beside an old session. `revocation.go` includes
  approved-but-unredeemed PKCE codes, which can still mint a session.
- **Offer uploads** merge, pair duplicates, link accepted Decisions and
  allocate new counted buys to Free tier ideas under one `BEGIN IMMEDIATE`, so
  concurrent devices cannot interleave or double-count a buy.
- **Free tier advice** reads the use count, decides exhaustion, opens the Usage
  window and records ideas under one `BEGIN IMMEDIATE`; a trigger refuses
  overlapping windows, so racing first requests share one.
- **Character linking, confirming, assigning, free-replacing and releasing**
  each read capacity and write under one `BEGIN IMMEDIATE`, so racing windows
  or confirmations take a slot exactly once and a retried confirmation finds
  its recorded outcome. A first link also makes the Primary character. Partial unique indexes on `character_assignments` hold
  one effective assignment per Character and per slot. Release only ends the
  row (the slot keeps its last holder) and detection never writes
  assignments, so a release sticks.
- **Deleting a paying Account** writes a Cancellation obligation (only the
  Stripe Customer and Subscription references) and removes billing rows in the
  same transaction, so late events grant nothing; Stripe is called after commit
  and the billing sweep retries until it confirms.
- **Erasing an Account** (`EraseAccount`) keeps that obligation, deletes owned
  rows children-first, anonymizes Security events and refuses to commit on any
  new foreign-key violation. Its Deletion receipt (`internal/deletionledger`)
  is written before the transaction, so every committed erasure, and every
  later backup, has one. `flip accounts restore-check` reapplies receipts to a
  decrypted backup in one transaction that also ends restored credentials,
  checks it, then links it to a fresh path ([runbook](account-deletion.md)).

Slow work (Argon2id) runs before the transaction, and the write is conditional
on what was proven (e.g. `PasswordChange.ExpectedHash`), so a concurrent change
matches no row instead of being overwritten.

## Serving requests

`SecureHandler()` and `Handler()` wrap one mux: test handler correctness with
`Handler()`, who may reach it with `SecureHandler()`. Every route names a
`RoutePolicy` (`policy.go`); browser policies admit pending Accounts (to fix an
email or password), and personal data needs `VerifiedBrowser`.

- **Current state every request.** Principals reload from the journal per
  request; nothing is trusted from a session or token's contents.
- **Owner from the Principal.** Only `journalForPrincipal` reaches an Account;
  no body, query, header or config key chooses an Account or Character.
- **Authenticate, then parse.** Resolve the Character inside the caller's
  Account, and any path-addressed record inside its Portfolio, before decoding
  the body. Unknown and foreign get byte-identical 404s.
- **Uniform failure.** Anything that could probe Account state collapses to one
  answer at the same rate-limit cost: one 422 for every unusable action token,
  one `invalid_grant`, one 401, the same 202 whether an email exists or not.
- **Commit, then mail.** Delivery runs outside HTTP. One extra batch can wait
  in memory. Workers recheck eligibility before sending. A definite refusal
  restores earlier recovery links, never an old email proposal. Advisory
  failure cannot roll back a committed change.
- **Referrers.** Page shells are `no-referrer`; only `/authorize` is
  `same-origin`, so its native decision posts keep Origin for CSRF
  ([`web/README.md`](../web/README.md#referrer-policy)).
- **Never framed or sniffed.** Every `SecureHandler()` response, errors
  included, refuses framing and MIME sniffing (no overlaying `/authorize`).
  Non-loopback origins get HSTS without `includeSubDomains` or `preload`. flip
  sets these, not the proxy.
- **The caller never sizes a transaction.** Credential-less writes validate,
  spend a per-address budget, and clean up in bounded batches.
- **Bounded work in flight** (`in_flight.go`). Below the origin check, at most
  eight requests run and 64 wait up to five seconds; beyond that, `503
  server_busy` with `Retry-After` before any session or journal read.
  `/health` and static files share this bound. Recommendation authentication,
  Character resolution and replay/allowance checks run first in their own lane
  (four running, 64 waiting) so an over-allowance Account gets a prompt 429;
  an admitted Recommendation then waits for a work slot. Caddy caps bodies at
  2 MiB but buffers 2,097,153 bytes, so every allowed body has fully arrived
  before it takes a flip slot.
- **Answer before the proxy gives up** (`response_deadline.go`). A request
  unfinished 20 s after arrival gets `503 server_busy` and a canceled context,
  so Caddy's 30 s `response_header_timeout` never yields a 504. Responses are
  buffered, so no partial answer escapes; the late handler keeps its slot
  until it returns, and its writes are discarded.
- **Slow requests** over 250 ms log one `slow request` line
  (`request_timing.go`) with route pattern, status and wait breakdown, never
  the path, so no Account, Character or query value is logged.

## Market path

```
flip scorer (own process; no owner, no journal)
  fetch once → score each tier under snapshot.MarketConfig (Account values cleared)
  → one snapshot.Generation → FLIP_GENERATION_DIR/current

flip web (no fetch, no model pass, no market.db)
  load at startup, poll each second → snapshot.Store installs it whole,
  rotating the on-demand Quote cache

request
  Store.Lookup(tier) → deep copy → Snapshot.Recommend(profile, Portfolio)
  → saved Recommendation and response bytes, one transaction
```

A generation is everything a request reads about the market
([ADR 0021](adr/0021-score-the-market-outside-flip-web.md)): number, outcome
(scored, failed with cause, partial), cycle times, each tier's Snapshot, and
the Prefilter measurement of every `/mapping` item, not only the ~1,000
admitted. Scoring with Account values cleared means no Account can remove
another's candidates.

| Market data | Maximum |
| --- | ---: |
| Wiki `/mapping` | 4 MiB |
| Wiki `/latest`, `/1h`, `/5m` | 2 MiB each |
| Wiki `/timeseries` | 128 KiB per item and timestep |
| Wiki error preview | 200 bytes |
| Generation file (`current`) | 64 MiB |
| Decoded fields and index entries | 128 MiB |
| Generation number (`published`) | 21 bytes |

Wiki limits cover decompressed bodies and cached JSON. A reader may probe
one extra byte. Oversized updates leave the previous data and its age intact.

- **Staleness.** A tier scored more than twice `MarketSnapshotIntervalSeconds`
  ago answers 503, judged by `flip web`'s own interval and clock, so a stopped
  scorer needs no signal. `GET /health` answers 503 by the same rule, and when
  the journal or scheduler is unhealthy (no generation installed within two
  intervals, the newest is failed or partial, or none loaded since startup).
  Its last score time comes only from a generation the Store serves. It reads only
  held state, so polling cannot fetch, score, write or spend upstream budget;
  that is why `flip web` opens the journal at startup.
- **On-demand Quotes** for items outside the Snapshot fetch that item and run
  its one-item model pass, but take its Prefilter measurement from the
  generation (unmeasured items answer 503). Their cache is keyed by
  (generation, tier, item), never Account; personal checks run afterwards on a
  copy, and other Accounts' traffic never evicts.
- **Generation file.** Writes go to a temp file in the same directory, synced
  and renamed over `current`. `published` holds the highest number ever
  published, written first; a restarted scorer continues from it and refuses
  to start if it cannot read it. A cycle cut short by shutdown publishes
  nothing. The file's format version includes a digest of the encoded types'
  layout, so adding an Evaluation field changes it automatically;
  `snapshot.LoadGeneration` refuses unknown versions, truncation, trailing
  bytes and bad checksums.
- **Loading.** `flip web` loads before serving, then notices a replaced file
  within a second by identity, size and time. A refused file installs nothing
  and logs once, so the installed generation ages out; a number no higher than
  the installed one is ignored.

Repeated polls of one Snapshot grade as one Exposure.

## Offer evidence

Devices report out of order with their own clocks, so merging is monotonic,
server receipt time never stands in for a client time, and timing reads
`Offers.TimingObservations` (dropping spans that cross devices or go
backwards). Duplicate pairing is permanent, since unpairing would move
Decisions and overrides; `offer_pairing.go` lists its accepted limits. The
server reads no local file; legacy plugin history enters only via
`cmd/import-offer-history`.

## Deployment configuration

One host: Caddy, one `flip web` per journal and one `flip scorer`, as systemd
services ([`deployment.md`](deployment.md)), recovered from the hourly
encrypted off-host backup.

- **`FLIP_GENERATION_DIR`** (default `data/generations`, relative to the
  working directory) is an environment variable, not a config key, because the
  two processes run as different users and both units must name one absolute path.
- **`FLIP_WEB_*` fails closed** before any journal opens or listener binds.
  There is no development mode; loopback relaxes nothing. Forwarded headers
  come only from a trusted peer, and `FLIP_WEB_TRUSTED_PROXIES` has no default.
- **`FLIP_MAIL_*` and `FLIP_ERROR_REPORTING_*`** are optional at startup
  (unset: mail routes answer 503, browser reports are discarded) but a partial
  setting fails startup. Mail never skips certificate verification
  (`FLIP_MAIL_SMTP_CA_FILE` adds roots). The server holds the Sentry DSN and
  relays a closed report grammar to Sentry EU
  ([ADR 0014](adr/0014-relay-browser-failures-to-sentry-eu.md),
  [checklist](browser-error-reporting.md)).
- **`FLIP_WEB_REFRESH_RECOVERY_KEY_FILE`** holds `<version> <64 hex>` lines
  encrypting each Plugin refresh rotation for its 24-hour recovery window. It
  must live outside the journal directory and backups (enforced), is reread
  per refresh, and a missing version is a retryable 503, never
  `invalid_grant` ([setup](local-https-runelite.md#3-configure-and-start-flip-web),
  [ADR 0012](adr/0012-rotate-plugin-refresh-credentials.md)).
- **Local HTTPS for RuneLite**: [`local-https-runelite.md`](local-https-runelite.md).

## Testing strategy

- **Real SQLite, not fakes.** Owner scoping rests on composite foreign keys,
  `_foreign_keys` and owner-scoped conflict targets, which a fake would not
  check. Tests seeding rows open with `_foreign_keys=on` (it defaults off).
- **Consumers declare narrow interfaces**; `journal` and `store` export
  concrete types.
- **Source guards.** `consumers_test.go` fails on personal-table SQL outside
  `internal/journal` and on second-precision columns (string literals only).
- **Contracts span processes.** e2e builds journals from the schema golden;
  Plugin DTO goldens bind server responses to the Java DTOs.
- **Hermetic seams** (`FLIP_API_BASE`, `FLIP_NOW`, `FLIP_MARKET_TICK_SECONDS`,
  `FLIP_LOG_WORK_ADMISSIONS`) are for tests only. e2e runs `flip scorer` beside `flip web` pointed at a
  closed port or a fake market API, so no test reaches the real wiki.
