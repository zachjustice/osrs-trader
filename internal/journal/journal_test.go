package journal

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func fp(v float64) *float64 { return &v }

func newTestJournal(t *testing.T) *Journal {
	t.Helper()
	j, err := Open(filepath.Join(t.TempDir(), "journal.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

func TestInsertRunAndGetRun(t *testing.T) {
	j := newTestJournal(t)
	if err := j.InsertRun(1000, "sha1", 6, map[string]any{"gold": 1000000.0}); err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	run, err := j.GetRun(1000)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if run == nil {
		t.Fatal("expected a run, got nil")
	}
	if run.GitSHA != "sha1" || run.Semantics != 6 {
		t.Errorf("unexpected run: %+v", run)
	}
	if run.Config["gold"] != 1000000.0 {
		t.Errorf("unexpected config: %+v", run.Config)
	}
}

func TestGetRunMissing(t *testing.T) {
	j := newTestJournal(t)
	run, err := j.GetRun(999)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if run != nil {
		t.Errorf("expected nil for a missing run, got %+v", run)
	}
}

// TestInsertRunConflictDoesNothing pins Rule 6: a re-run in the same second
// (same run_id) must reuse the existing row rather than erroring or
// overwriting a possibly-different config/semantics under the same id.
func TestInsertRunConflictDoesNothing(t *testing.T) {
	j := newTestJournal(t)
	if err := j.InsertRun(1000, "first-sha", 6, map[string]any{"x": 1.0}); err != nil {
		t.Fatalf("first InsertRun: %v", err)
	}
	if err := j.InsertRun(1000, "second-sha", 7, map[string]any{"x": 2.0}); err != nil {
		t.Fatalf("second InsertRun: %v", err)
	}
	run, err := j.GetRun(1000)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if run.GitSHA != "first-sha" || run.Semantics != 6 {
		t.Errorf("expected the first insert to win (ON CONFLICT DO NOTHING), got %+v", run)
	}
}

func TestAllRunsOrderedByRunID(t *testing.T) {
	j := newTestJournal(t)
	if err := j.InsertRun(2000, "b", 1, map[string]any{}); err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	if err := j.InsertRun(1000, "a", 1, map[string]any{}); err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	runs, err := j.AllRuns()
	if err != nil {
		t.Fatalf("AllRuns: %v", err)
	}
	if len(runs) != 2 || runs[0].RunID != 1000 || runs[1].RunID != 2000 {
		t.Fatalf("expected runs ordered [1000, 2000], got %+v", runs)
	}
}

func mkSuggestion(itemID int64, name string) Suggestion {
	return Suggestion{
		ItemID: itemID, Name: name, BuyPrice: 100, SellPrice: 110, Qty: 10,
		NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4,
	}
}

func TestRecordRunThenLoadSuggestions(t *testing.T) {
	j := newTestJournal(t)
	err := j.RecordRun(1000, "sha", 6, map[string]any{}, []Suggestion{
		mkSuggestion(1, "Item A"),
		mkSuggestion(2, "Item B"),
	})
	if err != nil {
		t.Fatalf("RecordRun: %v", err)
	}

	suggestions, err := j.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("LoadSuggestions: %v", err)
	}
	if len(suggestions) != 2 {
		t.Fatalf("expected 2 suggestions, got %d: %+v", len(suggestions), suggestions)
	}
	for _, s := range suggestions {
		if s.RunID != 1000 {
			t.Errorf("expected run_id=1000 on every row, got %+v", s)
		}
	}
}

// TestInsertSuggestionsRejectsOrphanRunID pins the foreign-key enforcement
// this package's doc comment calls out: a suggestion naming a run_id that
// doesn't exist in runs must be rejected, not silently accepted.
func TestInsertSuggestionsRejectsOrphanRunID(t *testing.T) {
	j := newTestJournal(t)
	err := j.InsertSuggestions(999999, []Suggestion{mkSuggestion(1, "Orphan")})
	if err == nil {
		t.Fatal("expected an error inserting a suggestion under a nonexistent run_id, got nil")
	}
	if !strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
		t.Errorf("expected a foreign key constraint error, got: %v", err)
	}
}

// TestRecordRunAtomicRollback pins the "one transaction" guarantee: RecordRun
// wraps InsertRun and InsertSuggestions in a single transaction, so any
// failure inside the call -- here, a config value json.Marshal refuses to
// encode -- must leave neither the run nor its suggestions committed. A
// `flip run` invocation must never leave a runs row with no suggestions.
func TestRecordRunAtomicRollback(t *testing.T) {
	j := newTestJournal(t)

	badConfig := map[string]any{"bad": make(chan int)}
	err := j.RecordRun(2000, "sha", 6, badConfig, []Suggestion{mkSuggestion(1, "X")})
	if err == nil {
		t.Fatal("expected RecordRun to fail on an unmarshalable config")
	}

	run, getErr := j.GetRun(2000)
	if getErr != nil {
		t.Fatalf("GetRun: %v", getErr)
	}
	if run != nil {
		t.Errorf("expected no runs row to survive a rolled-back RecordRun, got %+v", run)
	}
}

func TestLoadSuggestionsRunIDRange(t *testing.T) {
	j := newTestJournal(t)
	if err := j.RecordRun(1000, "a", 1, map[string]any{}, []Suggestion{mkSuggestion(1, "A")}); err != nil {
		t.Fatalf("RecordRun 1000: %v", err)
	}
	if err := j.RecordRun(2000, "b", 1, map[string]any{}, []Suggestion{mkSuggestion(2, "B")}); err != nil {
		t.Fatalf("RecordRun 2000: %v", err)
	}
	if err := j.RecordRun(3000, "c", 1, map[string]any{}, []Suggestion{mkSuggestion(3, "C")}); err != nil {
		t.Fatalf("RecordRun 3000: %v", err)
	}

	start := int64(1500)
	end := int64(2500)
	suggestions, err := j.LoadSuggestions(&start, &end)
	if err != nil {
		t.Fatalf("LoadSuggestions: %v", err)
	}
	if len(suggestions) != 1 || suggestions[0].RunID != 2000 {
		t.Fatalf("expected only the run_id=2000 row, got %+v", suggestions)
	}
}

func TestSuggestionNullableFieldsRoundTrip(t *testing.T) {
	j := newTestJournal(t)
	sw := 36.0
	sug := Suggestion{
		ItemID: 1, Name: "X", BuyPrice: 100, SellPrice: 110, Qty: 10,
		NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9,
		PBuyLCB: fp(0.8), PSellLCB: fp(0.75), EssBuy: fp(10), EssSell: fp(9),
		Q: 0.1, HorizonHours: 4, SellWindowHours: &sw, ExpectedHoldH: fp(12),
	}
	if err := j.RecordRun(1000, "sha", 6, map[string]any{}, []Suggestion{sug}); err != nil {
		t.Fatalf("RecordRun: %v", err)
	}
	got, err := j.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("LoadSuggestions: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 suggestion, got %d", len(got))
	}
	g := got[0]
	if g.PBuyLCB == nil || *g.PBuyLCB != 0.8 || g.SellWindowHours == nil || *g.SellWindowHours != 36.0 || g.ExpectedHoldH == nil || *g.ExpectedHoldH != 12.0 {
		t.Errorf("nullable fields did not round-trip: %+v", g)
	}
}

// TestSchemaVersionTooNewFails pins the downgrade guard: an old binary
// (SchemaVersion=1) opening a journal.db stamped with a HIGHER
// user_version than it understands must fail loudly with
// SchemaVersionError, never silently read a partial/mismatched view.
func TestSchemaVersionTooNewFails(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")

	// Create the DB with a fresh Journal first (applies the schema, stamps
	// user_version=1), then hand-stamp it to a version this code doesn't
	// understand.
	j, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for stamping: %v", err)
	}
	if _, err := db.Exec("PRAGMA user_version = 999"); err != nil {
		t.Fatalf("stamp user_version=999: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close stamping connection: %v", err)
	}

	_, err = Open(dbPath)
	if err == nil {
		t.Fatal("expected Open to fail when user_version(999) > SchemaVersion(1)")
	}
	var schemaErr *SchemaVersionError
	if !errors.As(err, &schemaErr) {
		t.Fatalf("expected a *SchemaVersionError, got %T: %v", err, err)
	}
	if schemaErr.StoredVersion != 999 {
		t.Errorf("expected StoredVersion=999, got %d", schemaErr.StoredVersion)
	}
	if !strings.Contains(err.Error(), "999") {
		t.Errorf("expected the error message to mention 999, got: %v", err)
	}
}

// TestMigrationV1ToV2AddsSpentColumnWithoutDataLoss pins the v1->v2
// migration: an existing journal.db written by the pre-migration code
// (user_version=1, ge_offers with no spent column) must open cleanly under
// the current code, gain the nullable spent column, and keep every
// existing row untouched -- journal.db is the irreplaceable operator
// record, so this migration must be purely additive, never a rewrite.
func TestMigrationV1ToV2AddsSpentColumnWithoutDataLoss(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")

	// Hand-build a v1-shaped database: the pre-migration ge_offers table
	// (no spent column), one seeded row, stamped user_version=1 -- exactly
	// what a journal.db written before this migration existed looks like.
	seed, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for seeding: %v", err)
	}
	const oldGeOffers = `
	CREATE TABLE ge_offers (
	    uuid              TEXT PRIMARY KEY,
	    item_id           INTEGER NOT NULL,
	    item_name         TEXT NOT NULL,
	    is_buy            INTEGER NOT NULL,
	    price             INTEGER NOT NULL,
	    qty_filled        INTEGER NOT NULL,
	    qty_total         INTEGER NOT NULL,
	    slot              INTEGER,
	    state             TEXT NOT NULL,
	    completed_at_ms   INTEGER,
	    posted_at_ms      INTEGER,
	    imported_at       INTEGER NOT NULL
	) WITHOUT ROWID;`
	if _, err := seed.Exec(oldGeOffers); err != nil {
		t.Fatalf("create v1 ge_offers: %v", err)
	}
	if _, err := seed.Exec(
		`INSERT INTO ge_offers
		 (uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, slot, state, completed_at_ms, posted_at_ms, imported_at)
		 VALUES ('u1', 554, 'Fire rune', 1, 5, 1000, 1000, 0, 'BOUGHT', 1000, 900, 2000)`,
	); err != nil {
		t.Fatalf("seed v1 row: %v", err)
	}
	if _, err := seed.Exec("PRAGMA user_version = 1"); err != nil {
		t.Fatalf("stamp user_version=1: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seeding connection: %v", err)
	}

	j, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open on a v1 journal.db must migrate cleanly, got: %v", err)
	}
	defer j.Close()

	var version int
	if err := j.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != SchemaVersion {
		t.Errorf("expected user_version=%d after migration, got %d", SchemaVersion, version)
	}

	var uuid, itemName string
	var qtyFilled int64
	var spent sql.NullInt64
	if err := j.db.QueryRow(
		"SELECT uuid, item_name, qty_filled, spent FROM ge_offers WHERE uuid = 'u1'",
	).Scan(&uuid, &itemName, &qtyFilled, &spent); err != nil {
		t.Fatalf("select migrated row: %v", err)
	}
	if uuid != "u1" || itemName != "Fire rune" || qtyFilled != 1000 {
		t.Errorf("existing row data was lost/altered: uuid=%s item_name=%s qty_filled=%d", uuid, itemName, qtyFilled)
	}
	if spent.Valid {
		t.Errorf("expected spent to be NULL for a pre-migration row, got %v", spent.Int64)
	}

	// Re-opening an already-migrated (v2) database must not error trying to
	// ADD COLUMN a second time.
	j2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("re-opening an already-migrated journal.db must not error: %v", err)
	}
	if err := j2.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// TestForeignKeysEnforcedAcrossPooledConnections guards the exact footgun
// the package doc comment calls out: PRAGMA foreign_keys is per-connection,
// and database/sql hands out a pool, so a naive implementation that only
// sets the pragma once (e.g. on the first connection) could pass a
// single-connection test yet let an orphan insert through once the pool
// opens a second physical connection. This forces concurrent use of at
// least two pooled connections before attempting the orphan insert.
func TestForeignKeysEnforcedAcrossPooledConnections(t *testing.T) {
	j := newTestJournal(t)

	// Force the pool to open more than one physical connection by holding
	// one busy while issuing another query.
	tx, err := j.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec("SELECT 1"); err != nil {
		t.Fatalf("exec on tx: %v", err)
	}
	defer tx.Rollback()

	if err := j.InsertSuggestions(999999, []Suggestion{mkSuggestion(1, "Orphan")}); err == nil {
		t.Fatal("expected an orphan suggestion insert on a second pooled connection to be rejected")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
		t.Errorf("expected a foreign key error, got: %v", err)
	}
}

// -- decisions (Change 7, plans/done/2026_08_22-recommendation-query-layer.md) -------------

func mkDecision(runID, itemID int64, action string) Decision {
	return Decision{
		DecidedAtMs: 1_700_000_000_000,
		RunID:       runID,
		ItemID:      itemID,
		Action:      action,
		Buy:         100,
		Sell:        110,
		Qty:         10,
		NetUnit:     8,
	}
}

// TestMigrationV2ToV3AddsDecisionsTableWithoutDataLoss pins the v2->v3
// migration: an existing journal.db written by the pre-v3 code
// (user_version=2, no decisions table) must open cleanly under the current
// code, gain an empty `decisions` table, and keep every existing row in
// every other table untouched -- journal.db is the irreplaceable operator
// record, so this migration must be purely additive.
func TestMigrationV2ToV3AddsDecisionsTableWithoutDataLoss(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")

	// Hand-build a v2-shaped database: runs/suggestions as today, no
	// decisions table, stamped user_version=2 -- exactly what a journal.db
	// written before this migration existed looks like.
	seed, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for seeding: %v", err)
	}
	const v2Schema = `
	CREATE TABLE runs (
	    run_id      INTEGER PRIMARY KEY,
	    git_sha     TEXT NOT NULL,
	    semantics   INTEGER NOT NULL,
	    config_json TEXT NOT NULL
	);
	CREATE TABLE suggestions (
	    run_id        INTEGER NOT NULL REFERENCES runs(run_id),
	    item_id       INTEGER NOT NULL,
	    name          TEXT NOT NULL,
	    buy_price     INTEGER NOT NULL,
	    sell_price    INTEGER NOT NULL,
	    qty           INTEGER NOT NULL,
	    net_unit      REAL NOT NULL,
	    e_profit      REAL NOT NULL,
	    p_buy         REAL NOT NULL,
	    p_sell        REAL NOT NULL,
	    p_buy_lcb     REAL,
	    p_sell_lcb    REAL,
	    ess_buy       REAL,
	    ess_sell      REAL,
	    q             REAL NOT NULL,
	    horizon_hours REAL NOT NULL,
	    sell_window_hours REAL,
	    expected_hold_h   REAL,
	    PRIMARY KEY (run_id, item_id)
	) WITHOUT ROWID;`
	if _, err := seed.Exec(v2Schema); err != nil {
		t.Fatalf("create v2 schema: %v", err)
	}
	if _, err := seed.Exec(`INSERT INTO runs (run_id, git_sha, semantics, config_json) VALUES (1000, 'v2-sha', 6, '{}')`); err != nil {
		t.Fatalf("seed v2 runs row: %v", err)
	}
	if _, err := seed.Exec(
		`INSERT INTO suggestions (run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
		 VALUES (1000, 554, 'Fire rune', 4, 5, 1000, 0.9, 900, 0.9, 0.9, 0.1, 4)`,
	); err != nil {
		t.Fatalf("seed v2 suggestions row: %v", err)
	}
	if _, err := seed.Exec("PRAGMA user_version = 2"); err != nil {
		t.Fatalf("stamp user_version=2: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seeding connection: %v", err)
	}

	j, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open on a v2 journal.db must migrate cleanly, got: %v", err)
	}
	defer j.Close()

	var version int
	if err := j.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != SchemaVersion {
		t.Errorf("expected user_version=%d after migration, got %d", SchemaVersion, version)
	}

	// The pre-existing rows must be untouched.
	run, err := j.GetRun(1000)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if run == nil || run.GitSHA != "v2-sha" {
		t.Errorf("existing runs row was lost/altered: %+v", run)
	}
	sugs, err := j.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("LoadSuggestions: %v", err)
	}
	if len(sugs) != 1 || sugs[0].ItemID != 554 {
		t.Errorf("existing suggestions row was lost/altered: %+v", sugs)
	}

	// The decisions table must exist (queryable) and start empty.
	decisions, err := j.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions on a freshly migrated v2->v3 database must not error: %v", err)
	}
	if len(decisions) != 0 {
		t.Errorf("expected an empty decisions table right after migration, got %+v", decisions)
	}

	// A migrated database must now accept a decisions insert against the
	// pre-existing run.
	if err := j.InsertDecision(mkDecision(1000, 554, "skip")); err != nil {
		t.Errorf("InsertDecision against a migrated database's pre-existing run failed: %v", err)
	}

	// Re-opening an already-migrated (v3) database must not error trying to
	// CREATE TABLE a second time.
	j2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("re-opening an already-migrated journal.db must not error: %v", err)
	}
	if err := j2.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// TestInsertDecisionAndAllDecisions is the basic round trip: insert one
// accept and one skip against the same run, then read them back via
// AllDecisions in decided_at order, with offer_uuid still NULL for both.
func TestInsertDecisionAndAllDecisions(t *testing.T) {
	j := newTestJournal(t)
	if err := j.InsertRun(1000, "sha", 6, map[string]any{}); err != nil {
		t.Fatalf("InsertRun: %v", err)
	}

	skip := mkDecision(1000, 554, "skip")
	skip.DecidedAtMs = 1_700_000_000_000
	accept := mkDecision(1000, 561, "accept")
	accept.DecidedAtMs = 1_700_000_000_500
	accept.Buy, accept.Sell, accept.Qty, accept.NetUnit = 200, 210, 5, 9.5

	if err := j.InsertDecision(skip); err != nil {
		t.Fatalf("InsertDecision skip: %v", err)
	}
	if err := j.InsertDecision(accept); err != nil {
		t.Fatalf("InsertDecision accept: %v", err)
	}

	got, err := j.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 decisions, got %d: %+v", len(got), got)
	}
	if got[0].Action != "skip" || got[0].ItemID != 554 {
		t.Errorf("decisions[0] = %+v, want the skip row (earlier decided_at)", got[0])
	}
	if got[1].Action != "accept" || got[1].ItemID != 561 || got[1].Buy != 200 || got[1].NetUnit != 9.5 {
		t.Errorf("decisions[1] = %+v, want the accept row with its on-screen numbers", got[1])
	}
	if got[0].OfferUUID != nil || got[1].OfferUUID != nil {
		t.Errorf("expected offer_uuid to be NULL for both rows before any backfill, got %+v / %+v", got[0].OfferUUID, got[1].OfferUUID)
	}
}

func TestInsertDecisionRecordedSerializesDuplicateDecisionIDs(t *testing.T) {
	j := newTestJournal(t)
	if err := j.InsertRun(1000, "sha", 6, map[string]any{}); err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	id := "same-decision"
	const workers = 16
	results := make(chan struct {
		recorded bool
		err      error
	}, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recorded, err := j.InsertDecisionRecorded(Decision{
				DecidedAtMs: 1_700_000_000_000, RunID: 1000, ItemID: 554,
				Action: "accept", Buy: 100, Sell: 110, Qty: 10, NetUnit: 8,
				DecisionID: &id,
			})
			results <- struct {
				recorded bool
				err      error
			}{recorded, err}
		}()
	}
	wg.Wait()
	close(results)

	recorded := 0
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent InsertDecisionRecorded: %v", result.err)
		}
		if result.recorded {
			recorded++
		}
	}
	if recorded != 1 {
		t.Fatalf("recorded=%d, want exactly one successful insertion", recorded)
	}
	decisions, err := j.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(decisions) != 1 {
		t.Fatalf("decisions=%d, want one row: %+v", len(decisions), decisions)
	}
}

func TestInsertDecisionRejectsInvalidDecisionIDs(t *testing.T) {
	j := newTestJournal(t)
	if err := j.InsertRun(1000, "sha", 6, map[string]any{}); err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	cases := []struct {
		name string
		id   string
	}{
		{name: "empty", id: ""},
		{name: "unicode whitespace", id: "\u2003\u00a0\n"},
		{name: "invalid utf8", id: string([]byte{0xff, 0xfe})},
		{name: "over 128 bytes", id: strings.Repeat("x", 129)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.id
			d := mkDecision(1000, 554, "skip")
			d.DecisionID = &id
			if _, err := j.InsertDecisionRecorded(d); err == nil {
				t.Fatal("accepted invalid decision ID")
			}
		})
	}
}

// TestInsertDecisionWaitsOutTheNarrowRunPublishRace pins the hazard Change 7
// calls out explicitly: RunPipelineTick publishes the shortlist (and the
// run_id the plugin will echo back) before it journals that tick's `runs`
// row. A decision naming that run_id can therefore arrive at InsertDecision
// before the runs row exists yet -- this must not be treated as a
// permanent, unrecoverable orphan; InsertDecision must wait for it to
// appear and then succeed.
func TestInsertDecisionWaitsOutTheNarrowRunPublishRace(t *testing.T) {
	j := newTestJournal(t)

	go func() {
		time.Sleep(30 * time.Millisecond)
		if err := j.InsertRun(2000, "sha", 6, map[string]any{}); err != nil {
			t.Errorf("background InsertRun: %v", err)
		}
	}()

	start := time.Now()
	if err := j.InsertDecision(mkDecision(2000, 554, "accept")); err != nil {
		t.Fatalf("InsertDecision should have waited for the racing InsertRun to land, got: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 20*time.Millisecond {
		t.Errorf("InsertDecision returned in %v without ever waiting; the run row was seeded 30ms late on purpose", elapsed)
	}
}

// TestInsertDecisionGivesUpWhenRunNeverAppears pins the other side of the
// same hazard: if run_id never gains a `runs` row at all (journalScoreRun's
// own write failed outright, which it already treats as non-fatal and
// swallowed), InsertDecision must give up with ErrRunNotFound rather than
// waiting forever or silently inserting an orphan.
func TestInsertDecisionGivesUpWhenRunNeverAppears(t *testing.T) {
	j := newTestJournal(t)

	err := j.InsertDecision(mkDecision(999999, 554, "skip"))
	if !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("expected ErrRunNotFound for a run_id that never appears, got: %v", err)
	}

	decisions, allErr := j.AllDecisions()
	if allErr != nil {
		t.Fatalf("AllDecisions: %v", allErr)
	}
	if len(decisions) != 0 {
		t.Errorf("expected no decisions row to have been written, got %+v", decisions)
	}
}

// TestBackfillDecisionOfferUUID exercises the precision the plan calls for:
// the newest unmatched accept row for the given item gains the uuid; a
// different item's accept row, an already-filled accept row, and a skip row
// must all be left untouched.
func TestBackfillDecisionOfferUUID(t *testing.T) {
	j := newTestJournal(t)
	if err := j.InsertRun(1000, "sha", 6, map[string]any{}); err != nil {
		t.Fatalf("InsertRun: %v", err)
	}

	otherItemAccept := mkDecision(1000, 999, "accept")
	otherItemAccept.DecidedAtMs = 1_700_000_000_100
	alreadyFilled := mkDecision(1000, 554, "accept")
	alreadyFilled.DecidedAtMs = 1_700_000_000_200
	existingUUID := "already-filled-uuid"
	alreadyFilled.OfferUUID = &existingUUID
	skipRow := mkDecision(1000, 554, "skip")
	skipRow.DecidedAtMs = 1_700_000_000_300
	olderAccept := mkDecision(1000, 554, "accept")
	olderAccept.DecidedAtMs = 1_700_000_000_400
	newestAccept := mkDecision(1000, 554, "accept")
	newestAccept.DecidedAtMs = 1_700_000_000_500

	for _, d := range []Decision{otherItemAccept, alreadyFilled, skipRow, olderAccept, newestAccept} {
		if err := j.InsertDecision(d); err != nil {
			t.Fatalf("InsertDecision %+v: %v", d, err)
		}
	}
	if updated, err := j.BackfillDecisionOfferUUID(554, existingUUID); err != nil {
		t.Fatalf("BackfillDecisionOfferUUID duplicate UUID: %v", err)
	} else if updated {
		t.Fatal("reused offer UUID should not attach to another decision")
	}

	updated, err := j.BackfillDecisionOfferUUID(554, "fresh-uuid")
	if err != nil {
		t.Fatalf("BackfillDecisionOfferUUID: %v", err)
	}
	if !updated {
		t.Fatal("expected BackfillDecisionOfferUUID to report a row updated")
	}

	got, err := j.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("expected 5 decisions, got %d", len(got))
	}

	var filledCount int
	for _, d := range got {
		switch {
		case d.ItemID == 999:
			if d.OfferUUID != nil {
				t.Errorf("a different item's accept row must never be touched, got offer_uuid=%v", *d.OfferUUID)
			}
		case d.Action == "skip":
			if d.OfferUUID != nil {
				t.Errorf("a skip row must never gain an offer_uuid, got %v", *d.OfferUUID)
			}
		case d.DecidedAtMs == alreadyFilled.DecidedAtMs:
			if d.OfferUUID == nil || *d.OfferUUID != existingUUID {
				t.Errorf("an already-filled accept row must not be overwritten, got %v", d.OfferUUID)
			}
		case d.DecidedAtMs == olderAccept.DecidedAtMs:
			if d.OfferUUID != nil {
				t.Errorf("the OLDER unmatched accept row must not be filled while a newer one is available, got %v", *d.OfferUUID)
			}
		case d.DecidedAtMs == newestAccept.DecidedAtMs:
			if d.OfferUUID == nil || *d.OfferUUID != "fresh-uuid" {
				t.Errorf("expected the newest unmatched accept row to gain offer_uuid=fresh-uuid, got %v", d.OfferUUID)
			}
			filledCount++
		}
	}
	if filledCount != 1 {
		t.Errorf("expected exactly 1 row freshly filled by this backfill call, got %d", filledCount)
	}

	// A second backfill call for the same item must match the next-newest
	// remaining unmatched row (olderAccept), not report "nothing to do" and
	// not re-touch newestAccept.
	updated2, err := j.BackfillDecisionOfferUUID(554, "second-uuid")
	if err != nil {
		t.Fatalf("second BackfillDecisionOfferUUID: %v", err)
	}
	if !updated2 {
		t.Fatal("expected the second backfill call to match olderAccept")
	}
	got2, err := j.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	for _, d := range got2 {
		if d.DecidedAtMs == olderAccept.DecidedAtMs {
			if d.OfferUUID == nil || *d.OfferUUID != "second-uuid" {
				t.Errorf("expected olderAccept to gain offer_uuid=second-uuid on the second call, got %v", d.OfferUUID)
			}
		}
		if d.DecidedAtMs == newestAccept.DecidedAtMs && (d.OfferUUID == nil || *d.OfferUUID != "fresh-uuid") {
			t.Errorf("the second backfill call must not re-touch the already-filled newestAccept row, got %v", d.OfferUUID)
		}
	}

	// No unmatched accept rows remain for item 554 now -- a third call must
	// report no update.
	updated3, err := j.BackfillDecisionOfferUUID(554, "third-uuid")
	if err != nil {
		t.Fatalf("third BackfillDecisionOfferUUID: %v", err)
	}
	if updated3 {
		t.Error("expected the third backfill call to find nothing left to match for item 554")
	}
}

// TestMigrationV3ToV4AddsBuyWaitColumnWithoutDataLoss pins the v3->v4
// migration the same way TestMigrationV1ToV2 pins v1->v2: an existing
// journal.db written before expected_buy_wait_h existed (user_version=3)
// must open cleanly, gain the nullable column, and keep every suggestion
// row exactly as written -- journal.db is the irreplaceable operator
// record, so this is purely additive. A pre-migration row must read back
// with a NULL prediction, never a fabricated one: the buy wait cannot be
// reconstructed after the fact, and grade skips a NULL rather than guessing.
func TestMigrationV3ToV4AddsBuyWaitColumnWithoutDataLoss(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")

	seed, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for seeding: %v", err)
	}
	// The v3-shaped suggestions table: everything through
	// expected_hold_h, no expected_buy_wait_h.
	const oldSuggestions = `
	CREATE TABLE runs (
	    run_id      INTEGER PRIMARY KEY,
	    git_sha     TEXT NOT NULL,
	    semantics   INTEGER NOT NULL,
	    config_json TEXT NOT NULL
	);
	CREATE TABLE suggestions (
	    run_id        INTEGER NOT NULL REFERENCES runs(run_id),
	    item_id       INTEGER NOT NULL,
	    name          TEXT NOT NULL,
	    buy_price     INTEGER NOT NULL,
	    sell_price    INTEGER NOT NULL,
	    qty           INTEGER NOT NULL,
	    net_unit      REAL NOT NULL,
	    e_profit      REAL NOT NULL,
	    p_buy         REAL NOT NULL,
	    p_sell        REAL NOT NULL,
	    p_buy_lcb     REAL,
	    p_sell_lcb    REAL,
	    ess_buy       REAL,
	    ess_sell      REAL,
	    q             REAL NOT NULL,
	    horizon_hours REAL NOT NULL,
	    sell_window_hours REAL,
	    expected_hold_h   REAL,
	    PRIMARY KEY (run_id, item_id)
	) WITHOUT ROWID;`
	if _, err := seed.Exec(oldSuggestions); err != nil {
		t.Fatalf("create v3 suggestions: %v", err)
	}
	if _, err := seed.Exec(
		`INSERT INTO runs (run_id, git_sha, semantics, config_json) VALUES (100, 'abc', 7, '{}')`,
	); err != nil {
		t.Fatalf("seed v3 run: %v", err)
	}
	if _, err := seed.Exec(
		`INSERT INTO suggestions
		 (run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit,
		  p_buy, p_sell, q, horizon_hours, sell_window_hours, expected_hold_h)
		 VALUES (100, 565, 'Blood rune', 335, 347, 25000, 4.0, 79964.0, 1.0, 1.0, 0.1, 1.5, 1.0, 0.167)`,
	); err != nil {
		t.Fatalf("seed v3 suggestion: %v", err)
	}
	if _, err := seed.Exec("PRAGMA user_version = 3"); err != nil {
		t.Fatalf("stamp user_version=3: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seeding connection: %v", err)
	}

	j, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open on a v3 journal.db must migrate cleanly, got: %v", err)
	}
	defer j.Close()

	var version int
	if err := j.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != SchemaVersion {
		t.Errorf("expected user_version=%d after migration, got %d", SchemaVersion, version)
	}

	got, err := j.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("LoadSuggestions after migration: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected the pre-migration row to survive, got %d rows", len(got))
	}
	s := got[0]
	if s.ItemID != 565 || s.Name != "Blood rune" || s.BuyPrice != 335 || s.Qty != 25000 {
		t.Errorf("existing row data was lost/altered: %+v", s)
	}
	if s.ExpectedHoldH == nil || *s.ExpectedHoldH != 0.167 {
		t.Errorf("expected_hold_h was lost: %v", s.ExpectedHoldH)
	}
	if s.ExpectedBuyWaitH != nil {
		t.Errorf("expected a NULL buy wait on a pre-migration row, got %v", *s.ExpectedBuyWaitH)
	}

	// A row written AFTER the migration round-trips the new value.
	wait := 0.0833
	if err := j.RecordRun(200, "def", 8, map[string]any{}, []Suggestion{{
		ItemID: 2, Name: "Cannonball", BuyPrice: 240, SellPrice: 249, Qty: 10307,
		NetUnit: 4, EProfit: 43919, PBuy: 0.99, PSell: 1.0, Q: 0.1,
		HorizonHours: 1.5, ExpectedBuyWaitH: &wait,
	}}); err != nil {
		t.Fatalf("RecordRun after migration: %v", err)
	}
	newRun := int64(200)
	after, err := j.LoadSuggestions(&newRun, nil)
	if err != nil {
		t.Fatalf("LoadSuggestions for the new run: %v", err)
	}
	if len(after) != 1 {
		t.Fatalf("expected 1 new row, got %d", len(after))
	}
	if after[0].ExpectedBuyWaitH == nil || *after[0].ExpectedBuyWaitH != wait {
		t.Errorf("expected_buy_wait_h did not round-trip: %v", after[0].ExpectedBuyWaitH)
	}

	// Re-opening an already-migrated (v4) database must not error trying to
	// ADD COLUMN a second time.
	j2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("re-opening an already-migrated journal.db must not error: %v", err)
	}
	if err := j2.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// TestMigrationV4ToV5AddsDecisionIDWithoutDataLoss pins the v4->v5
// migration: a genuine pre-v5 journal.db (user_version=4, decisions with no
// decision_id column) must open cleanly under the current code, gain
// exactly one nullable decision_id column, and keep every existing
// decisions row -- including its offer_uuid -- untouched, with DecisionID
// reading back nil rather than a fabricated value. The fixture below is
// hand-built with raw SQL, not produced by opening the current Journal and
// stamping the version backward, so the test cannot pass merely because a
// v5 database already had the column.
func TestMigrationV4ToV5AddsDecisionIDWithoutDataLoss(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")

	seed, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for seeding: %v", err)
	}
	// The complete v4 shape: runs, v4 suggestions (with
	// expected_buy_wait_h), decisions with no decision_id column, ge_offers
	// (with spent), flip_overrides, and notified_fills -- exactly what
	// migrate() sees right before its v4->v5 step runs.
	const v4Schema = `
	CREATE TABLE runs (
	    run_id      INTEGER PRIMARY KEY,
	    git_sha     TEXT NOT NULL,
	    semantics   INTEGER NOT NULL,
	    config_json TEXT NOT NULL
	);
	CREATE TABLE suggestions (
	    run_id        INTEGER NOT NULL REFERENCES runs(run_id),
	    item_id       INTEGER NOT NULL,
	    name          TEXT NOT NULL,
	    buy_price     INTEGER NOT NULL,
	    sell_price    INTEGER NOT NULL,
	    qty           INTEGER NOT NULL,
	    net_unit      REAL NOT NULL,
	    e_profit      REAL NOT NULL,
	    p_buy         REAL NOT NULL,
	    p_sell        REAL NOT NULL,
	    p_buy_lcb     REAL,
	    p_sell_lcb    REAL,
	    ess_buy       REAL,
	    ess_sell      REAL,
	    q             REAL NOT NULL,
	    horizon_hours REAL NOT NULL,
	    sell_window_hours REAL,
	    expected_hold_h   REAL,
	    expected_buy_wait_h REAL,
	    PRIMARY KEY (run_id, item_id)
	) WITHOUT ROWID;
	CREATE TABLE decisions (
	    decided_at  INTEGER NOT NULL,
	    run_id      INTEGER NOT NULL REFERENCES runs(run_id),
	    item_id     INTEGER NOT NULL,
	    action      TEXT NOT NULL CHECK (action IN ('accept', 'skip')),
	    buy         INTEGER NOT NULL,
	    sell        INTEGER NOT NULL,
	    qty         INTEGER NOT NULL,
	    net_unit    REAL NOT NULL,
	    offer_uuid  TEXT
	);
	CREATE TABLE ge_offers (
	    uuid              TEXT PRIMARY KEY,
	    item_id           INTEGER NOT NULL,
	    item_name         TEXT NOT NULL,
	    is_buy            INTEGER NOT NULL,
	    price             INTEGER NOT NULL,
	    qty_filled        INTEGER NOT NULL,
	    qty_total         INTEGER NOT NULL,
	    slot              INTEGER,
	    state             TEXT NOT NULL,
	    completed_at_ms   INTEGER,
	    posted_at_ms      INTEGER,
	    imported_at       INTEGER NOT NULL,
	    spent             INTEGER
	) WITHOUT ROWID;
	CREATE TABLE flip_overrides (
	    uuid        TEXT PRIMARY KEY,
	    override    TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
	    updated_at  INTEGER NOT NULL
	) WITHOUT ROWID;
	CREATE TABLE notified_fills (
	    uuid          TEXT PRIMARY KEY,
	    notified_at   INTEGER NOT NULL
	) WITHOUT ROWID;`
	if _, err := seed.Exec(v4Schema); err != nil {
		t.Fatalf("create v4 schema: %v", err)
	}
	if _, err := seed.Exec(
		`INSERT INTO runs (run_id, git_sha, semantics, config_json) VALUES (100, 'v4-sha', 9, '{}')`,
	); err != nil {
		t.Fatalf("seed v4 run: %v", err)
	}
	if _, err := seed.Exec(
		`INSERT INTO decisions (decided_at, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid)
		 VALUES (1700000000000, 100, 777, 'accept', 321, 333, 42, 11.5, 'v4-offer-uuid')`,
	); err != nil {
		t.Fatalf("seed v4 decision: %v", err)
	}
	if _, err := seed.Exec("PRAGMA user_version = 4"); err != nil {
		t.Fatalf("stamp user_version=4: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seeding connection: %v", err)
	}

	j, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open on a v4 journal.db must migrate cleanly, got: %v", err)
	}

	var version int
	if err := j.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != SchemaVersion {
		t.Errorf("expected user_version=%d after migration, got %d", SchemaVersion, version)
	}

	var decisionIDColumns int
	if err := j.db.QueryRow(
		`SELECT count(*) FROM pragma_table_info('decisions') WHERE name = 'decision_id'`,
	).Scan(&decisionIDColumns); err != nil {
		t.Fatalf("inspect decisions columns: %v", err)
	}
	if decisionIDColumns != 1 {
		t.Errorf("expected exactly one decision_id column on decisions, got %d", decisionIDColumns)
	}
	// The plan's other half of the shape contract: the column is nullable
	// at the column level (not merely NULL for this one row), and the
	// migration adds no index or uniqueness -- InsertDecisionRecorded
	// serializes its duplicate check with BEGIN IMMEDIATE precisely because
	// legacy NULL ids and multi-process access are part of its contract, so
	// a UNIQUE index here would break it.
	var notNull int
	if err := j.db.QueryRow(
		`SELECT "notnull" FROM pragma_table_info('decisions') WHERE name = 'decision_id'`,
	).Scan(&notNull); err != nil {
		t.Fatalf("inspect decision_id nullability: %v", err)
	}
	if notNull != 0 {
		t.Errorf("decision_id must be nullable, got NOT NULL")
	}
	var idxCount int
	if err := j.db.QueryRow(
		`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'decisions'`,
	).Scan(&idxCount); err != nil {
		t.Fatalf("inspect decisions indexes: %v", err)
	}
	if idxCount != 0 {
		t.Errorf("the v4->v5 migration must add no index on decisions, found %d", idxCount)
	}

	got, err := j.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions after migration: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected the pre-migration decision to survive, got %d rows: %+v", len(got), got)
	}
	old := got[0]
	// DecidedAtMs is asserted explicitly, not folded into a "looks right"
	// spot check: it is AllDecisions' sort key and the window key in
	// insertDecision's legacy-accept dedupe, so a migration reimplemented
	// as a table rebuild that truncated or rescaled the millisecond
	// timestamp would preserve every other field here and pass.
	if old.DecidedAtMs != 1_700_000_000_000 {
		t.Errorf("decided_at was altered by the migration: got %d, want 1700000000000", old.DecidedAtMs)
	}
	if old.RunID != 100 || old.ItemID != 777 || old.Action != "accept" || old.Buy != 321 ||
		old.Sell != 333 || old.Qty != 42 || old.NetUnit != 11.5 {
		t.Errorf("existing decision data was lost/altered: %+v", old)
	}
	if old.OfferUUID == nil || *old.OfferUUID != "v4-offer-uuid" {
		t.Errorf("expected offer_uuid to survive migration untouched, got %v", old.OfferUUID)
	}
	if old.DecisionID != nil {
		t.Errorf("expected a NULL decision_id on a pre-migration row, got %v", *old.DecisionID)
	}

	// A decision inserted AFTER the migration, with a literal decision_id,
	// must record and round-trip.
	newID := "v5-decision-1"
	recorded, err := j.InsertDecisionRecorded(Decision{
		DecidedAtMs: 1_700_000_001_000, RunID: 100, ItemID: 778, Action: "skip",
		Buy: 400, Sell: 420, Qty: 7, NetUnit: 15.5, DecisionID: &newID,
	})
	if err != nil {
		t.Fatalf("InsertDecisionRecorded after migration: %v", err)
	}
	if !recorded {
		t.Fatal("expected the new decision to be recorded")
	}

	got, err = j.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions after post-migration insert: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 decisions, got %d: %+v", len(got), got)
	}
	newRow := got[1]
	if newRow.ItemID != 778 || newRow.DecisionID == nil || *newRow.DecisionID != newID {
		t.Errorf("new decision did not round-trip its decision_id: %+v", newRow)
	}

	if err := j.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Reopening must not error trying to ADD COLUMN a second time, and both
	// rows must still be there.
	j2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("re-opening an already-migrated journal.db must not error: %v", err)
	}
	defer j2.Close()
	got2, err := j2.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions after reopen: %v", err)
	}
	if len(got2) != 2 {
		t.Fatalf("expected both decisions to survive a close/reopen, got %d: %+v", len(got2), got2)
	}
}

// TestMigrationV5ToV6AddsOfferObservationsWithoutDataLoss pins the additive
// v5->v6 migration against a hand-built pre-observation database. The parent
// offer is checked field-for-field after Open so creating the child ledger can
// never silently rewrite the irreplaceable current-state record.
func TestMigrationV5ToV6AddsOfferObservationsWithoutDataLoss(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")
	seed, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for seeding: %v", err)
	}
	const v5Schema = `
	CREATE TABLE runs (
	    run_id      INTEGER PRIMARY KEY,
	    git_sha     TEXT NOT NULL,
	    semantics   INTEGER NOT NULL,
	    config_json TEXT NOT NULL
	);
	CREATE TABLE suggestions (
	    run_id        INTEGER NOT NULL REFERENCES runs(run_id),
	    item_id       INTEGER NOT NULL,
	    name          TEXT NOT NULL,
	    buy_price     INTEGER NOT NULL,
	    sell_price    INTEGER NOT NULL,
	    qty           INTEGER NOT NULL,
	    net_unit      REAL NOT NULL,
	    e_profit      REAL NOT NULL,
	    p_buy         REAL NOT NULL,
	    p_sell        REAL NOT NULL,
	    p_buy_lcb     REAL,
	    p_sell_lcb    REAL,
	    ess_buy       REAL,
	    ess_sell      REAL,
	    q             REAL NOT NULL,
	    horizon_hours REAL NOT NULL,
	    sell_window_hours REAL,
	    expected_hold_h   REAL,
	    expected_buy_wait_h REAL,
	    PRIMARY KEY (run_id, item_id)
	) WITHOUT ROWID;
	CREATE TABLE decisions (
	    decided_at  INTEGER NOT NULL,
	    run_id      INTEGER NOT NULL REFERENCES runs(run_id),
	    item_id     INTEGER NOT NULL,
	    action      TEXT NOT NULL CHECK (action IN ('accept', 'skip')),
	    buy         INTEGER NOT NULL,
	    sell        INTEGER NOT NULL,
	    qty         INTEGER NOT NULL,
	    net_unit    REAL NOT NULL,
	    offer_uuid  TEXT,
	    decision_id TEXT
	);
	CREATE TABLE ge_offers (
	    uuid              TEXT PRIMARY KEY,
	    item_id           INTEGER NOT NULL,
	    item_name         TEXT NOT NULL,
	    is_buy            INTEGER NOT NULL,
	    price             INTEGER NOT NULL,
	    qty_filled        INTEGER NOT NULL,
	    qty_total         INTEGER NOT NULL,
	    slot              INTEGER,
	    state             TEXT NOT NULL,
	    completed_at_ms   INTEGER,
	    posted_at_ms      INTEGER,
	    imported_at       INTEGER NOT NULL,
	    spent             INTEGER
	) WITHOUT ROWID;
	CREATE TABLE flip_overrides (
	    uuid        TEXT PRIMARY KEY,
	    override    TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
	    updated_at  INTEGER NOT NULL
	) WITHOUT ROWID;
	CREATE TABLE notified_fills (
	    uuid          TEXT PRIMARY KEY,
	    notified_at   INTEGER NOT NULL
	) WITHOUT ROWID;`
	if _, err := seed.Exec(v5Schema); err != nil {
		t.Fatalf("create v5 schema: %v", err)
	}
	if _, err := seed.Exec(`INSERT INTO ge_offers
		(uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, slot,
		 state, completed_at_ms, posted_at_ms, imported_at, spent)
		VALUES ('v5-offer', 561, 'Nature rune', 1, 145, 37, 100, 4,
		        'CANCELLED_BUY', 1700000100000, 1700000000000, 1700000200, 5365)`); err != nil {
		t.Fatalf("seed v5 offer: %v", err)
	}
	if _, err := seed.Exec("PRAGMA user_version = 5"); err != nil {
		t.Fatalf("stamp user_version=5: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed database: %v", err)
	}

	j, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open on v5 database: %v", err)
	}
	defer j.Close()

	var version int
	if err := j.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != SchemaVersion {
		t.Errorf("user_version = %d, want %d", version, SchemaVersion)
	}

	var uuid, name, state string
	var itemID, isBuy, price, qtyFilled, qtyTotal, slot, completed, posted, imported, spent int64
	if err := j.db.QueryRow(`SELECT uuid, item_id, item_name, is_buy, price,
		qty_filled, qty_total, slot, state, completed_at_ms, posted_at_ms,
		imported_at, spent FROM ge_offers WHERE uuid='v5-offer'`).Scan(
		&uuid, &itemID, &name, &isBuy, &price, &qtyFilled, &qtyTotal, &slot,
		&state, &completed, &posted, &imported, &spent,
	); err != nil {
		t.Fatalf("read preserved offer: %v", err)
	}
	if uuid != "v5-offer" || itemID != 561 || name != "Nature rune" || isBuy != 1 ||
		price != 145 || qtyFilled != 37 || qtyTotal != 100 || slot != 4 ||
		state != "CANCELLED_BUY" || completed != 1700000100000 ||
		posted != 1700000000000 || imported != 1700000200 || spent != 5365 {
		t.Errorf("v5 offer changed during migration: uuid=%q item=%d name=%q buy=%d price=%d filled=%d total=%d slot=%d state=%q completed=%d posted=%d imported=%d spent=%d",
			uuid, itemID, name, isBuy, price, qtyFilled, qtyTotal, slot, state, completed, posted, imported, spent)
	}

	if _, err := j.db.Exec(`INSERT INTO ge_offer_observations
		(event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind, imported_at)
		VALUES ('v6-event', 'v5-offer', 0, 1700000000000, 0, 'BUYING', 'posted', 1700000201)`); err != nil {
		t.Fatalf("insert observation against preserved parent: %v", err)
	}
}

// TestFreshSchemaCreatesObservationForeignKeyAndIndex pins the v6 physical
// shape, including the one deliberate secondary index used to reconstruct an
// offer's append-only history in observation-time order.
func TestFreshSchemaCreatesObservationForeignKeyAndIndex(t *testing.T) {
	j := newTestJournal(t)

	var parentTable, parentColumn string
	if err := j.db.QueryRow(`SELECT "table", "to" FROM pragma_foreign_key_list('ge_offer_observations')
		WHERE "from"='offer_uuid'`).Scan(&parentTable, &parentColumn); err != nil {
		t.Fatalf("inspect observation foreign key: %v", err)
	}
	if parentTable != "ge_offers" || parentColumn != "uuid" {
		t.Errorf("offer_uuid foreign key = %s(%s), want ge_offers(uuid)", parentTable, parentColumn)
	}

	var indexCount int
	if err := j.db.QueryRow(`SELECT count(*) FROM pragma_index_list('ge_offer_observations')
		WHERE name='ge_offer_observations_offer_time'`).Scan(&indexCount); err != nil {
		t.Fatalf("inspect observation index: %v", err)
	}
	if indexCount != 1 {
		t.Errorf("reconstruction index count = %d, want 1", indexCount)
	}

	if _, err := j.db.Exec(`INSERT INTO ge_offer_observations
		(event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind, imported_at)
		VALUES ('orphan', 'missing-offer', 0, 1, 0, 'BUYING', 'posted', 1)`); err == nil {
		t.Fatal("expected an orphan observation to fail its foreign key")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
		t.Fatalf("expected foreign key error, got %v", err)
	}
}
