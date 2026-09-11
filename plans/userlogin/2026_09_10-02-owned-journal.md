# Owned journal migration and scoped repositories

Status: NOT STARTED
Dependencies: 01
Model: `gpt-6-astra`
Reasoning effort: `xhigh`
Estimated scope: XL (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-02-owned-journal.md --tool codex --model gpt-6-astra --effort xhigh
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. The selected effort reflects cross-cutting correctness and security invariants.

## Outcome

Make every personal persistence operation explicitly account-scoped and migrate legacy records safely. This is one atomic feature because schema changes without all affected readers/writers would corrupt or expose the operator record.

Read all of `internal/journal/journal.go`, `internal/tradelog/offers/offers.go`, `internal/grade`, notification code, and CLI callers of Journal. Inventory direct SQL with rg before editing.

## Implementation

- Implement schema contract step 02, including plugin_devices as a provenance FK target. Convert facts into the target schema transactionally: normalize timestamps, allocate target run/row identities, remap references and normalize decision IDs. Keep a conversion report; old IDs/column spellings are not target compatibility requirements.
- Support the actual source schema identified during preflight (currently v6); add another offline input adapter only if real data requires it. Do not maintain every proof-of-concept version merely because old tests once covered it.
- Add `flip accounts migrate-owner --user <id> --dry-run --backup <path>` and the same command without `--dry-run`. Dry-run reports source version, target user, per-table counts, orphan/conflict findings, required disk/backup conditions, and planned changes without writing. Real migration requires explicit existing owner, a verified consistent backup, exclusive maintenance access, and successful preflight. Bootstrap and migration are separate operations.
- Ordinary `journal.Open` creates the target schema for a fresh database and rejects proof-of-concept schemas with actionable `ErrOwnerMigrationRequired`. Only the explicit converter reads old schemas; do not keep historical schema creation/migration chains in normal runtime initialization.
- Use SQLite-supported consistent backup (not copying a live .db without WAL), then a dedicated connection and transaction for create/copy/check/swap/version. On interruption or failed foreign_key_check, roll back. Do not silently repair orphan records.
- Introduce an owned repository facade, e.g. `j.ForUser(userID)`, with identity required and no zero-value/global fallback. Update reads, writes, upserts, conflict checks, decision backfill, notified fills, FIFO input loading, grade and calibration to use it. Restrict raw DB access to infrastructure/migrations; HTTP code cannot choose an arbitrary owner.
- Add explicit `--user <id>` to CLI operations that read/write personal journal data (`run`, `grade`, calibration and local imports as applicable). Market-only collect/backtest remains independent. No selection by first account or a global YAML gold profile.
- Move run creation to integer allocation plus explicit `created_at_ms`; port all RunID-as-time arithmetic in grade, time filters, sorting, serialized output and e2e fixtures. Test that conversion preserves recorded facts and time meaning. Do not preserve historical grading implementations or old output formats; current calibration explicitly selects compatible historical semantics.
- For imported runs, preserve old run_id-derived time only as the historical effective grading start. Recover score_generated_at_ms from independent timestamp/tick evidence or leave it null; never report a tier-offset ID as the score-generation time.
- Until step 03 protects routes, shared-mode server startup refuses to serve personal routes from an owned database. This increment is CLI/repository-testable; do not add temporary unauthenticated ownership selectors.
- Update package rationale and AGENTS storage/index guidance for the intentional key/index migration.

## HTTP contract

No new public API. No response may expose owned data through the old unauthenticated server. Step 03 supplies the authentication boundary; steps 06/08 safely re-enable uploads/scoring routes.

## Schema contract

Every existing personal table gains user_id. Complete before/after fields, composite PKs/FKs, nullable device provenance, normalized timestamps, and justified indexes are in schema step 02. Runs use request_key for request idempotency; decisions have one required unique decision_id, with missing/duplicate source IDs remapped during conversion.

## Acceptance

- Convert populated supported proof-of-concept fixture copies to the intended owner; compare counts, mapped references, normalized factual values and time meaning, plus SQLite integrity/foreign-key checks. Test historical input formats only through the converter; all runtime/e2e fixtures use the target schema.
- Missing/invalid owner, orphan rows, unavailable backup, downgrade, and injected mid-migration failure leave source records intact.
- Two users can share the same offer/event/decision input identifiers without collision; foreign run/offer FKs cannot be inserted, even through raw SQL.
- Two same-user runs within one millisecond receive distinct IDs; grades use created_at_ms, not allocated IDs.
- A scheduler fixture with tier-offset IDs preserves grading starts and yields null score timestamps without independent evidence; a fixture with recoverable tick timestamps imports those exact times.
- Every repository operation rejects missing identity; A cannot read/update/delete/backfill/deduplicate against B.
- Enforce foreign keys on multiple physical connections and preserve notification isolation.
- Full internal suite, vet, updated CLI e2e suite pass; no real DB is opened for migration.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
