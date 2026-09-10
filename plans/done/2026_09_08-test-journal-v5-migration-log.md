# Progress log: test-journal-v5-migration

## 2026-09-08 — implementation done, verification blocked

Implemented the plan's task:

1. `internal/journal/journal_test.go`: added
   `TestMigrationV4ToV5AddsDecisionIDWithoutDataLoss`. It hand-builds a
   genuine v4 database with raw SQL (`runs`, v4 `suggestions` including
   `expected_buy_wait_h`, `decisions` with no `decision_id` column but with
   `offer_uuid`, `ge_offers` with `spent`, `flip_overrides`,
   `notified_fills`), seeds one run and one decision with distinctive
   literal values (`run_id=100`, `item_id=777`, `offer_uuid='v4-offer-uuid'`,
   `buy=321/sell=333/qty=42/net_unit=11.5`), stamps `PRAGMA user_version=4`,
   and closes the raw connection before ever touching `journal.Open`. It
   then opens through `journal.Open`, asserts `user_version=5`, asserts
   `pragma_table_info('decisions')` has exactly one `decision_id` column,
   loads the old row through `AllDecisions` and checks every field
   (including `OfferUUID`) survived with `DecisionID` nil, inserts a second
   decision through `InsertDecisionRecorded` with a literal ID, asserts it
   records and round-trips, closes the `Journal`, reopens it, and asserts
   both rows remain.

   The fixture is independent raw SQL, not the current schema stamped
   backward, so the test cannot pass merely because a v5 database already
   had the column.

2. `e2e/harness/seed.go`: updated `OpenJournalDB`'s inline `journalSchema`
   to add `decisions.decision_id TEXT`, bumped the stamped
   `PRAGMA user_version` from 4 to 5, and corrected the doc comments (the
   package doc comment above `journalSchema` and the comment on
   `OpenJournalDB`) to describe v5 and to state this helper is
   current-schema-only, pointing at the journal package's own test for the
   genuine pre-v5 migration fixture. Did not add a general
   `OpenJournalDBV4` helper — no e2e black-box migration scenario calls for
   one, matching the plan's explicit instruction not to add one
   speculatively.

Did not touch `internal/journal/journal.go`'s migration code itself — it
already implements the v4→v5 step (`decisions.decision_id`, gated on
`pragma_table_info`) correctly by inspection; this task was coverage, not a
migration bug fix, and the plan's own text expects the genuine test to pass
against the existing code unless it exposes a defect.

### Verification (reviewing session, 2026-09-08)

The implementing session had no `go test`/`go vet` permission and left the
change uncommitted. The reviewing session ran the plan's full validation:

```
go test -count=1 ./internal/journal          # ok  0.526s
go test -race -count=1 ./internal/journal    # ok  1.802s
go vet ./...                                 # clean
cd e2e && FLIP_BIN=../bin/flip go test -count=1 ./...   # ok  34.975s
```

Review notes on the fixture's fidelity: the hand-built v4 SQL matches
`internal/journal`'s current `schema` literal plus exactly the columns
earlier migrations add (`ge_offers.spent` from v1->v2,
`suggestions.expected_buy_wait_h` from v3->v4) and minus the v5 column, so
`migrate()` sees a real v4 shape. `AllDecisions` orders by
`decided_at ASC, rowid ASC`, so the test's `got[1]` is deterministically
the post-migration row.

## Status: DONE
