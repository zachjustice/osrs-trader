# Owned-journal cutover: verification record

> Historical record. The ownership conversion command described below has
> been retired; current journals must already use the current schema.

This records what was verified before the owned-journal feature landed on one
branch, and what remains an operator action afterwards. It is evidence, not
instructions — [`owner-migration.md`](owner-migration.md) is the procedure an
operator follows, and [`architecture.md`](architecture.md) is the current
contract.

**No real journal was converted.** Every rehearsal and every failure
injection below ran against isolated fixtures in throwaway directories.

## What was integrated

Four separately reviewed tracks, released together as one binary:

| Track | What it added |
| --- | --- |
| Account identity and controlled bootstrap | `users`, `password_credentials`, `security_events`, `bootstrap_state`, and `flip accounts bootstrap` |
| Owned schema and scoped repositories | `user_id` on every personal table, composite foreign keys, `journal.ForUser`, opaque run identity, explicit `_ms` times |
| Ownership conversion | `flip accounts migrate-owner` — preflight, verified backup, single-transaction conversion, external report, `--finish-report` recovery |
| Web startup boundary | `flip web` refuses before it opens a journal or binds a port |

There is no intermediate partially owned build. A journal is the
proof-of-concept schema, or it is the owned schema, and the only thing that
moves it between them is the conversion command.

## The rehearsal

`e2e/cli_owned_journal_cutover_test.go` performs the complete operator
workflow against the compiled binary, and is deliberately built out of real
artifacts rather than fixtures wherever one was available:

1. `flip accounts bootstrap` creates an Account. Its generated identifier,
   Argon2id credential, security event and bootstrap marker are the ones the
   identity feature actually writes.
2. That Account is transplanted into a version-6 personal record, producing
   the supported conversion source: the proof-of-concept tables plus the
   identity foundation, stamped version 7.
3. `--dry-run` previews the conversion and is checked to have changed nothing
   on the filesystem — no backup, no report, no SQLite sidecar, no journal
   mode change.
4. The conversion runs and commits.
5. The verified backup and the converted journal are then opened
   **independently of the converter**, and reconciled against each other and
   against the documented mapping table: schema versions, per-table counts,
   run identity and event time, recovered and unrecovered score-generation
   time, nullable predictions present and absent, second-to-millisecond
   timestamp conversion, Decision identifier retention and replacement, and
   null device provenance on every row that has a `device_id` column.
6. The Account itself is compared field for field, including the encoded
   password hash. A conversion that correctly owns every row under an Account
   nobody can authenticate as would otherwise pass every other check.

Three integration checks join tracks that never had to agree before:

- **Preflight against execution.** For a source nothing changed between the
  two runs, the preview's planned counts, the conversion's reported counts,
  the backup's actual counts and the converted journal's actual counts are
  four readings of one quantity. They are compared to each other, not to a
  constant.
- **The converted journal against a fresh one.** The conversion builds the
  target from the owned-schema constant, but carries the identity tables over
  from the version-7 writer, where `CREATE TABLE IF NOT EXISTS` would not
  correct a changed shape. The two journals' normalized DDL must be identical.
- **The e2e harness against the binary.** `e2e/harness` may not import
  `internal/journal`, so it once kept a hand-maintained copy of the owned
  schema, and a change that did not bump the schema version was invisible to
  its drift guard. It now executes `internal/journal`'s golden schema file,
  which that package's own test pins to a fresh journal.

## Fault injection and recovery

`FLIP_OWNER_MIGRATION_FAIL_AT` fails or interrupts one named stage of a
conversion. Each injected stage is inspected independently, and the result is
required to be one complete database and never a mixture of the two schemas:

| Injected at | Required outcome |
| --- | --- |
| `backup_create`, `target_created`, `copying`, `before_replacement`, `after_replacement`, `final_validation`, `report_prepare` | Rolled back. The source is the complete legacy journal — legacy columns intact, no ownership column, no scratch object left behind — the binary still refuses to open it, and the report reads `rolled_back`. Every one of these stages fires before the commit, `after_replacement` included: the table swap is inside the transaction |
| `interrupt_after_commit` | Committed. The source is the complete owned journal while the report still reads `prepared`; a rerun is refused, and `--finish-report` establishes the committed outcome from durable evidence |
| `report_finalize` | Committed but unfinalized. The run says so plainly and names `--finish-report`, rather than reporting a rollback it did not perform |
| backup verification failure | Source unchanged, artifact left in place, report marked not verified |
| maintenance contention | Refused before anything was written |
| unsafe or unavailable destination, insufficient storage | Refused before anything was written |

The distinction in the first three rows is the one an operator's recovery
depends on, which is why each is injected and inspected rather than reasoned
about: a `prepared` report is not evidence of a rollback, and the source's own
schema version is what settles it.

## Owner isolation

Two Accounts sharing one journal cannot reach each other's record, and the
cases are chosen to be the ones that fail quietly rather than loudly:
overlapping Offer UUIDs, item ids, Decision identifiers and run request keys;
FIFO matching inputs; Decision offer-UUID backfill; fill notification
deduplication; live Portfolio budgets; grading; and fill calibration. Foreign
keys are checked across separate physical connections, because
`PRAGMA foreign_keys` is per-connection and defaults off, and two runs
recorded in the same millisecond are required to be two records.

## Consumer inventory

`internal/journal/consumers_test.go` re-derives the inventory from the source
on every run rather than trusting a list: no package outside
`internal/journal` may build a query against a personal table, and no such
query outside the offline conversion may name a legacy second-granularity
timestamp column. It reads string literals rather than file text, so prose
about the old spellings — which the conversion's own doc comments need — is
not mistaken for a use of them. `cmd/profile` and `cmd/misses` take a
validated `--user` and open the journal through `journal.OpenForUser`, so
they give an unconverted journal the same guidance every other command does.

## Suites run

Built to `bin/flip`; `go vet ./...` clean across the repository.

| Suite | Result |
| --- | --- |
| `go test ./...` (root module, including `cmd/flip`) | pass |
| `internal/journal` | pass |
| `internal/accounts`, `internal/auth` | pass |
| `internal/tradelog/flipcopilot`, `internal/tradelog/matching` | pass |
| `internal/grade`, `internal/calibrate` | pass |
| `internal/tradelog/web` | pass |
| `e2e` against the compiled binary | pass |

No frozen numeric fixture changed. Convergence introduced no scoring change
and no change to market-only replay, which is why `backtest` and `explain`
goldens are untouched.

## Outstanding constraints

These are known and deliberately not closed by this feature:

- **The operational cutover is a separate action.** Scheduling a maintenance
  window, converting the real journal, and restarting anything that uses it
  are operator steps outside this tooling and outside its tests.
- **`flip web` stays closed.** At the time this feature landed it refused to
  start outright; issue #28 (`internal/tradelog/web/policy.go`) replaced that
  blanket refusal with a route registry that runs the server but denies every
  personal route by policy, leaving the same gap this line describes:
  authenticated access to a Portfolio belongs to a later feature, not this
  one or #28.
- **The RuneLite DTO parity guard is restored for the authenticated routes
  (issue #166).** The check that compared live JSON responses against the
  plugin's Java DTOs needed a running server. It now lives in
  `e2e/cli_web_plugin_dto_contract_test.go`, driving a compiled `flip web` as a
  bearer-authenticated Plugin and comparing its recommendation, Quote, Decision
  and error bodies with the shared golden bodies in
  `runelite-plugin/src/test/resources/contract`, which the Plugin's
  `PluginDtoContractTest` holds its DTOs to. The old local mode's shapes
  (`run_id`, seconds-based `generated_at`) are gone with it; the e2e suite
  checks that the production server answers none of them
  (`cli_web_local_mode_removed_test.go`).
- **`--finish-report` can misread a WAL journal.** It can record
  `rolled_back` for a conversion that committed, because it reads the schema
  version through an immutable connection that ignores `-wal` contents.
  `sqlite3 'PRAGMA user_version;'` is authoritative. See
  [`owner-migration.md`](owner-migration.md#known-gap---finish-report-can-misread-a-wal-journal).
- **Score-generation time stays unknown for most imported runs.** It is
  recovered only from a complete scheduler tier group. That is provenance, not
  a defect to repair later.
- **Legacy Decision identifiers survive only in the conversion report.** The
  owned schema stores no compatibility column for them, so the report and the
  verified backup are the only record.
