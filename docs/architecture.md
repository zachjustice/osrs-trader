# Architecture

`flip` is a Go CLI (`cmd/flip`) with internal packages arranged by concern.
This document describes current ownership boundaries; consult
[`docs/model.md`](model.md) for scoring semantics and [`CONTEXT.md`](../CONTEXT.md)
for domain terms.

## Packages

- `internal/wiki` fetches and caches OSRS Wiki market data.
- `internal/store` owns the re-derivable `data/market.db` market cache.
- `internal/series` holds market-series construction, cleaning, and robust
  numeric routines.
- `internal/estimators` owns touch, round-trip, fill-curve, and simulation
  primitives.
- `internal/evaluate` owns prefiltering, quotes, checks, sizing, and allocation.
- `internal/taxes` is the single implementation of GE tax data and arithmetic.
- `internal/auth` owns identity typing, email normalization, and Argon2id
  password hashing, with no database handle of its own.
- `internal/accounts` owns what an operator supplies to create an account --
  the bootstrap request and result types, display-name normalization,
  identifier generation, and the validation errors -- composed from
  `internal/auth`'s primitives. It holds no SQL and no database handle, and
  `PrepareBootstrap` is its seam to storage: it returns an already-hashed
  write, so the Argon2id cost lands outside anyone's transaction. The fixed
  row vocabulary the write fills in (role, status, audit classification)
  lives beside the INSERT in `internal/journal`.
- `internal/journal` owns the durable `data/journal.db` run and suggestion
  record, and is the only way to reach a personal row: `Journal` owns schema
  and connection lifetime, `Journal.ForUser` returns the Account-scoped
  repository every read and write goes through, and `Journal.Accounts`
  returns the unscoped identity repository that owns the users, credential,
  security-event, and bootstrap-state SQL.
- `internal/grade` grades journaled suggestions against market observations.
- `internal/backtest` performs causal historical replay.
- `internal/tradelog` owns imported offers, matching, overrides, and the web
  server; `web/` is its React client and `runelite-plugin/` is the companion
  RuneLite integration.

## Storage boundaries

`data/market.db` is a cache with one market-observation responsibility and can
be rebuilt by collection. `data/journal.db` is the operator record and must
not be treated as disposable. It contains runs, suggestions, operator
decisions, imported offer snapshots, overrides, append-only offer
observations, linked-device provenance, and the account identity, credential,
security-event, and bootstrap-state tables. Trade-log code uses the journal
path, never the market-cache path.

`journal.db` is SHARED, and ownership follows the same line as durability:
every personal table carries a `user_id` referencing `users`, and every
relationship between two personal rows is a composite foreign key containing
it, so SQL itself cannot attach one Account's record to another's. Market
observations gained no owner, because a cache anyone may rebuild has no
author. Application code never reaches a personal row through a raw handle;
it holds a `journal.UserJournal`, which cannot be constructed without an
account and has no default, first-account, or global fallback, and exposes no
connection pool of its own. Every query against the offer, override, and
observation tables lives in `internal/journal` alongside the rest of the
journal's SQL; no application package holds a `*sql.DB` over `journal.db`,
and `Journal` exposes no accessor that would hand one out.

That last claim is mechanical rather than review-enforced.
`internal/dbboundary` walks the exported surface reachable from a root type
by reflection -- methods, exported fields, and the types they return, followed
transitively through the package's own types -- and reports every path to a
`*sql.DB`, `*sql.Tx`, `*sql.Conn`, `*sql.Stmt` or `*sql.Rows`. Both
SQL-owning packages assert it finds nothing: `journal.Journal` and
`journal.UserJournal` in `internal/journal/rawaccess_test.go`, and
`store.Store` -- which owns `market.db` and its derived-coverage design the
same way -- in `internal/store/rawaccess_test.go`. Being reflective, it
needs no allow-list of blessed call sites and survives renames; it cannot
see a handle smuggled inside an unexported field, which is the accepted
limit.

Tests that need to seed a row no repository writes open their own connection
against the same path, with `_foreign_keys=on` -- the pragma is
per-connection and defaults off, so a bare connection would accept a seed
naming an owner that does not exist. The identity tables
are the one aggregate with no owner to scope by -- an account list must be
readable before an operator can name an owner, and the bootstrap write
creates the very row a scoped handle would need -- so they are reached
through the unscoped `Journal.Accounts` repository rather than through a raw
pool. That write is one method and one transaction over all four identity
tables: an account, its credential, an allowlisted audit event, and the
singleton completion marker land together or not at all.
`internal/tradelog/flipcopilot` reads and parses the Flip Copilot plugin's
own offer-history files and hands the resulting records to a caller-supplied
repository -- it has no SQL and no database handle of its own. CLI commands
that touch personal data require an explicit validated `--user`; no
configuration key supplies one.

`runs.run_id` is an opaque database-allocated integer with no time meaning.
Event time is `created_at_ms` and score-generation time is the separate,
nullable `score_generated_at_ms`; unknown stays null rather than being
inferred from an identifier. Ordering, `since` filters, grading readiness and
market-series windows all read `created_at_ms`. All journal timestamps are
Unix milliseconds with an `_ms` suffix.

The deliberate journal indexes are `runs(user_id, created_at_ms, run_id)` --
necessary because ids are no longer time and two Accounts' runs interleave in
id order -- plus `decisions(user_id, run_id)`, `ge_offers(user_id, item_id,
completed_at_ms)`, `ge_offer_observations(user_id, offer_uuid,
observed_at_ms, offer_seq)`, and `security_events(occurred_at_ms, event_id)`.
There is deliberately no run-id-only index: no query looks up a run without
knowing whose it is.

Ordinary opening creates the owned schema for a fresh database and REFUSES a
proof-of-concept one with typed migration guidance, changing nothing about
the file. Assigning owners to existing records is an explicit, backed-up,
reported conversion (`flip accounts migrate-owner`), never a startup side
effect. The too-new refusal is unchanged.

The RuneLite plugin writes a compact offer-history file and a durable
observation outbox. `flip web` imports the former and records the latter in
the journal ledger. A compact parent offer is not a replacement for the
time-stamped observation history.

## Configuration and interfaces

`internal/config` exposes a fixed operator YAML surface. Strategy parameters
are named constants in their owning packages; removed configuration keys fail
with migration guidance rather than silently doing nothing. Add a config key
only when an operator-controlled concern genuinely requires it.

`Evaluate` is the shared scoring/audit seam for run, explain, and replay
paths. Changes to scoring must remain visible through its check table and
through `flip explain`.

The web scheduler scores on its cadence; recommendation requests resize and
filter that scored set for the caller but do not independently fetch or score.
Handler/API changes require updated Swagger annotations and regenerated files
under `internal/tradelog/web/docs/`.

## Verification contracts

The internal tests include frozen numerical fixtures. Change a fixture only
after deliberately validating the changed behavior. The separate `e2e` Go
module executes the real binary and HTTP server; when CLI output, API shape,
or filter semantics change, update it in the same change. Its parity checks
compare order and numerical tolerance, not byte-identical floating point.

The hermetic e2e seams are `FLIP_API_BASE`, `FLIP_NOW`, and JSON output flags;
they are test seams, not configuration options.
