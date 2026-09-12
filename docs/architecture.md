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
- `internal/accounts` owns the transactional account-identity write paths
  against `journal.db`, composing `internal/auth`'s primitives with the
  identity tables.
- `internal/journal` owns the durable `data/journal.db` run and suggestion
  record.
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
observations, and the account identity, credential, security-event, and
bootstrap-state tables. Trade-log code uses the journal path, never the
market-cache path.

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
