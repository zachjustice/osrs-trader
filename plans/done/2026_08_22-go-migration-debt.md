# Current technical debt

The Go implementation is the only implementation of `flip`. The migration is
complete. This file tracks the small pieces of engineering debt that remain
relevant to the current codebase. None is known to make scoring incorrect.

## 1. Remove real retry waits from `internal/wiki` tests

**Status (2026-09-08): complete.** `wiki.Client` now owns a context-aware,
injectable retry wait used by both request paths. Unit tests replace it with an
immediate wait, assert three failed attempts, and prove cancellation stops a
pending production timer before another attempt. Verified with
`go test ./internal/wiki -count=1`, `go test ./internal/... -count=1`,
`go vet ./...`, and `go build -o bin/flip ./cmd/flip`.

The Wiki client retries failed requests three times, waiting 1.5 seconds and
then 3 seconds. Failure-path tests use those production delays, which makes
`internal/wiki` account for most of the unit-suite runtime.

Add a private wait function to `wiki.Client`. Give it a context and a duration.
Make it return an error when the context ends. The production function uses a
timer and keeps the current retry delays. Tests supply a function that returns
immediately.

Use this function in `Client.get` between attempts. Add tests that prove a
failed request still makes three attempts and that context cancellation stops a
pending wait. Remove assertions that depend on elapsed wall-clock time.

## 2. Give `journal.db` one clear connection owner

**Status (2026-09-08): complete.** `journal.Journal` now exposes a documented
borrowed `DB` accessor and remains the sole connection-pool owner. Offer and
override stores borrow that pool and have no open/close path of their own. The
web server lazily opens and retains one journal, shares it with handlers and
live hooks, and closes it on shutdown; keeping the open lazy preserves the API
contract that a temporarily inaccessible journal makes journal-backed requests
return 500 without preventing the server from starting. One-shot command paths
own one journal for their unit of work. Focused tests prove offer SQL and
journal SQL run in sequence through the same pool and pin the 500 behavior.
Verified with `go test ./internal/... -count=1`, `go test ./cmd/flip -count=1`,
`go vet ./...`, and `go build -o bin/flip ./cmd/flip`.

`internal/tradelog/offers` calls `journal.Open` to apply the schema, closes that
connection, and then opens its own `*sql.DB` with duplicated SQLite pragmas.
Web requests can consequently create independent pools for journal and offer
operations against the same file.

Make `internal/journal` the only owner of the connection pool. `flip web` opens
one journal when the server starts and closes it when the server stops. Pass
that journal to the offer store instead of passing a database path. The offer
store does not open or close a connection.

Add a documented accessor that returns the journal's borrowed `*sql.DB`. The
caller must not close it. Change `offers.NewOfferStore` to accept a
`*journal.Journal`, and remove `OfferStore.Close`. Keep offer parsing and SQL in
`internal/tradelog/offers`. This removes the second open path and its duplicated
SQLite settings.

Update command and web call sites so they share the same journal for one unit
of work. Add tests that use the offer store, then use the journal again through
the same pool. Keep schema application, foreign keys, WAL mode, the busy
timeout, and downgrade detection in `journal.Open`.

## 3. Strengthen the stable prefilter truncation guard

**Status (2026-09-08): complete.** Added a focused static test that reads
`prefilter.go` and rejects the exact `sort.Slice(` call syntax while allowing
`sort.SliceStable(`. The existing all-equal data test remains responsible for
survivor order and the `MaxPrefilterItems` boundary. Verified with
`go test ./internal/evaluate -count=1`, `go test ./internal/... -count=1`,
`go vet ./...`, and `go build -buildvcs=false -o bin/flip ./cmd/flip`.

`evaluate.Prefilter` must preserve input order when candidates tie on edge flow
before applying `MaxPrefilterItems`. The implementation correctly uses
`sort.SliceStable`, but the current all-equal fixture may not fail if it is
replaced with `sort.Slice`, because Go's sorter can leave an all-equal input
untouched.

Add a focused static test in `internal/evaluate`. The test reads
`prefilter.go`. It fails if that file contains a call to `sort.Slice(`. Match the
call syntax so `sort.SliceStable(` does not cause a false failure.

Keep the existing data test. It protects the expected item order and the
`MaxPrefilterItems` boundary. The static test protects the required sort
operation without depending on a particular Go version's sort behavior.

## 4. Add boundary tests for risk checks

**Status (2026-09-08): complete.** Moved the three comparisons into small
unexported predicates and added table-driven tests at the exact boundary and
the immediately adjacent values. Each case asserts the named check result, and
each failing case asserts that check as the first rejection reason. Verified
with `go test ./internal/evaluate -count=1`, `go test ./internal/... -count=1`,
`go vet ./...`, and `go build -o bin/flip ./cmd/flip`.

`TestConstantsPinned` protects the configured values, but the behavioral
boundaries of these checks are not exercised directly:

- `volume_concentration` at `MaxBucketVolumeFrac`
- `min_qty` around the one-unit threshold
- `half_life` around `Config.SellWindowHours`

Move the three comparisons into small unexported predicate functions in
`internal/evaluate`. Keep `Evaluate` as the caller that adds each result to its
check table. Add table-driven tests with values immediately below, at, and
immediately above each boundary. Do not use the Wiki API or the `e2e` suite.

For every case, assert the named check's `Passed` value. Also assert the first
rejection reason when the check fails. Keep `TestConstantsPinned`; it protects
the constant values while these tests protect the comparison behavior.

## Suggested order

1. Remove the Wiki test sleeps.
2. Strengthen the stable-sort and risk-boundary tests.
3. Consolidate journal connection ownership.

## Constraints

- Read `PLAN.md` before changing scoring or filtering behavior.
- Keep strategy values as named constants in their owning packages, not new
  operator config keys.
- Keep every strategy computation auditable through `flip explain` and
  `internal/evaluate`'s check table.
- Do not add a dependency for numeric helpers that are straightforward to
  implement locally.
- Use `go build -o bin/flip ./cmd/flip` for the CLI build and `go vet ./...` for
  repository-wide type checking.
