package journal

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/zachjustice/osrs-trader/internal/auth"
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

// -- identity/bootstrap (v7, plans/userlogin/contracts/schema.md step 01) ---

// v6Schema is a hand-built, byte-faithful copy of the actual v6 shape (every
// column ALTER TABLE has ever added, per SchemaVersion's history) -- the
// "actual version-6 proof-of-concept fixture" the acceptance criteria call
// for, not a resketched approximation. TestMigrationV6ToV7 seeds a database
// with this shape, migrates it, and checks every existing row's byte values
// survive untouched.
const v6Schema = `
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
) WITHOUT ROWID;
CREATE TABLE ge_offer_observations (
    event_id       TEXT PRIMARY KEY,
    offer_uuid     TEXT NOT NULL REFERENCES ge_offers(uuid),
    offer_seq      INTEGER NOT NULL CHECK (offer_seq >= 0),
    observed_at_ms INTEGER NOT NULL CHECK (observed_at_ms >= 0),
    qty_filled     INTEGER NOT NULL CHECK (qty_filled >= 0),
    spent          INTEGER,
    state          TEXT NOT NULL,
    kind           TEXT NOT NULL CHECK (kind IN ('posted', 'fill_change', 'snapshot', 'terminal')),
    imported_at    INTEGER NOT NULL,
    UNIQUE (offer_uuid, offer_seq)
) WITHOUT ROWID;
CREATE INDEX ge_offer_observations_offer_time
    ON ge_offer_observations (offer_uuid, observed_at_ms, offer_seq);`

var v6PersonalTables = []string{
	"runs",
	"suggestions",
	"decisions",
	"ge_offers",
	"ge_offer_observations",
	"flip_overrides",
	"notified_fills",
}

// snapshotV6PersonalRows records every physical value with SQLite's quote()
// representation. That preserves NULL, integer, real, text, and blob identity
// without converting values through Go types during the comparison.
func snapshotV6PersonalRows(t *testing.T, db *sql.DB) string {
	t.Helper()
	snapshot := make(map[string][]string, len(v6PersonalTables))
	for _, table := range v6PersonalTables {
		columnRows, err := db.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
		if err != nil {
			t.Fatalf("inspect %s columns: %v", table, err)
		}
		var columns []string
		for columnRows.Next() {
			var column string
			if err := columnRows.Scan(&column); err != nil {
				columnRows.Close()
				t.Fatalf("scan %s column: %v", table, err)
			}
			columns = append(columns, column)
		}
		if err := columnRows.Close(); err != nil {
			t.Fatalf("close %s column rows: %v", table, err)
		}

		quotedColumns := make([]string, len(columns))
		for i, column := range columns {
			quotedColumns[i] = `quote("` + strings.ReplaceAll(column, `"`, `""`) + `")`
		}
		quotedTable := `"` + strings.ReplaceAll(table, `"`, `""`) + `"`
		rows, err := db.Query(`SELECT ` + strings.Join(quotedColumns, ", ") + ` FROM ` + quotedTable)
		if err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
		for rows.Next() {
			values := make([]string, len(columns))
			dest := make([]any, len(columns))
			for i := range values {
				dest[i] = &values[i]
			}
			if err := rows.Scan(dest...); err != nil {
				rows.Close()
				t.Fatalf("scan %s snapshot: %v", table, err)
			}
			encoded, err := json.Marshal(values)
			if err != nil {
				rows.Close()
				t.Fatalf("encode %s snapshot: %v", table, err)
			}
			snapshot[table] = append(snapshot[table], string(encoded))
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("close %s snapshot rows: %v", table, err)
		}
		sort.Strings(snapshot[table])
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("encode v6 snapshot: %v", err)
	}
	return string(encoded)
}

type identityColumnSpec struct {
	name     string
	typeName string
	notNull  int
	primary  int
}

type identityForeignKeySpec struct {
	table    string
	from     string
	to       string
	onDelete string
}

var expectedIdentityColumns = map[string][]identityColumnSpec{
	"users": {
		{"user_id", "TEXT", 1, 1},
		{"email", "TEXT", 1, 0},
		{"email_key", "TEXT", 1, 0},
		{"display_name", "TEXT", 1, 0},
		{"status", "TEXT", 1, 0},
		{"role", "TEXT", 1, 0},
		{"email_verified_at_ms", "INTEGER", 0, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"updated_at_ms", "INTEGER", 1, 0},
	},
	"password_credentials": {
		{"user_id", "TEXT", 1, 1},
		{"password_hash", "TEXT", 1, 0},
		{"changed_at_ms", "INTEGER", 1, 0},
	},
	"security_events": {
		{"event_id", "TEXT", 1, 1},
		{"occurred_at_ms", "INTEGER", 1, 0},
		{"actor_user_id", "TEXT", 0, 0},
		{"subject_user_id", "TEXT", 0, 0},
		{"event_type", "TEXT", 1, 0},
		{"outcome", "TEXT", 1, 0},
		{"request_id", "TEXT", 0, 0},
		{"metadata_json", "TEXT", 1, 0},
	},
	"bootstrap_state": {
		{"singleton", "INTEGER", 0, 1},
		{"completed_at_ms", "INTEGER", 1, 0},
		{"initial_owner_id", "TEXT", 0, 0},
	},
}

var expectedIdentityForeignKeys = map[string][]identityForeignKeySpec{
	"users": nil,
	"password_credentials": {
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"security_events": {
		{"users", "actor_user_id", "user_id", "SET NULL"},
		{"users", "subject_user_id", "user_id", "SET NULL"},
	},
	"bootstrap_state": {
		{"users", "initial_owner_id", "user_id", "SET NULL"},
	},
}

// assertIdentitySchema compares fresh and migrated databases to an expected
// representation independent from identitySchema's SQL literal.
func assertIdentitySchema(t *testing.T, db *sql.DB) {
	t.Helper()
	for table, wantColumns := range expectedIdentityColumns {
		rows, err := db.Query(`SELECT name, type, "notnull", pk FROM pragma_table_info(?) ORDER BY cid`, table)
		if err != nil {
			t.Fatalf("inspect %s columns: %v", table, err)
		}
		var gotColumns []identityColumnSpec
		for rows.Next() {
			var column identityColumnSpec
			if err := rows.Scan(&column.name, &column.typeName, &column.notNull, &column.primary); err != nil {
				rows.Close()
				t.Fatalf("scan %s columns: %v", table, err)
			}
			gotColumns = append(gotColumns, column)
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("close %s columns: %v", table, err)
		}
		if !slices.Equal(gotColumns, wantColumns) {
			t.Errorf("%s columns = %+v, want %+v", table, gotColumns, wantColumns)
		}

		fkRows, err := db.Query(`SELECT "table", "from", "to", on_delete FROM pragma_foreign_key_list(?)`, table)
		if err != nil {
			t.Fatalf("inspect %s foreign keys: %v", table, err)
		}
		var gotForeignKeys []identityForeignKeySpec
		for fkRows.Next() {
			var fk identityForeignKeySpec
			if err := fkRows.Scan(&fk.table, &fk.from, &fk.to, &fk.onDelete); err != nil {
				fkRows.Close()
				t.Fatalf("scan %s foreign keys: %v", table, err)
			}
			gotForeignKeys = append(gotForeignKeys, fk)
		}
		if err := fkRows.Close(); err != nil {
			t.Fatalf("close %s foreign keys: %v", table, err)
		}
		sort.Slice(gotForeignKeys, func(i, j int) bool { return gotForeignKeys[i].from < gotForeignKeys[j].from })
		wantForeignKeys := append([]identityForeignKeySpec(nil), expectedIdentityForeignKeys[table]...)
		sort.Slice(wantForeignKeys, func(i, j int) bool { return wantForeignKeys[i].from < wantForeignKeys[j].from })
		if !slices.Equal(gotForeignKeys, wantForeignKeys) {
			t.Errorf("%s foreign keys = %+v, want %+v", table, gotForeignKeys, wantForeignKeys)
		}
	}

	indexRows, err := db.Query(`SELECT name FROM pragma_index_info('security_events_time') ORDER BY seqno`)
	if err != nil {
		t.Fatalf("inspect security_events_time columns: %v", err)
	}
	var indexColumns []string
	for indexRows.Next() {
		var name string
		if err := indexRows.Scan(&name); err != nil {
			indexRows.Close()
			t.Fatalf("scan security_events_time columns: %v", err)
		}
		indexColumns = append(indexColumns, name)
	}
	if err := indexRows.Close(); err != nil {
		t.Fatalf("close security_events_time columns: %v", err)
	}
	if !slices.Equal(indexColumns, []string{"occurred_at_ms", "event_id"}) {
		t.Errorf("security_events_time columns = %v, want [occurred_at_ms event_id]", indexColumns)
	}
}

// TestMigrationV6ToV7AddsIdentityTablesWithoutDataLoss pins the v6->v7
// migration against a hand-built, real v6-shaped database (see v6Schema):
// opening it under the current code must migrate cleanly, gain the four new
// identity/bootstrap tables usable end to end, and leave every preexisting
// personal row in every v6 table byte-for-byte unchanged.
func TestMigrationV6ToV7AddsIdentityTablesWithoutDataLoss(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")
	seed, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for seeding: %v", err)
	}
	if _, err := seed.Exec(v6Schema); err != nil {
		t.Fatalf("create v6 schema: %v", err)
	}
	if _, err := seed.Exec(
		`INSERT INTO runs (run_id, git_sha, semantics, config_json) VALUES (1700000000, 'deadbeef', 3, '{}')`,
	); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	if _, err := seed.Exec(`INSERT INTO suggestions
		(run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit,
		 p_buy, p_sell, p_buy_lcb, p_sell_lcb, ess_buy, ess_sell, q,
		 horizon_hours, sell_window_hours, expected_hold_h, expected_buy_wait_h)
		VALUES (1700000000, 561, 'Nature rune', 140, 150, 37, 8.5, 314.5,
		        0.8, 0.7, NULL, 0.6, 12.25, NULL, 0.15, 6, 4.5, NULL, 0.75)`); err != nil {
		t.Fatalf("seed suggestion: %v", err)
	}
	if _, err := seed.Exec(`INSERT INTO ge_offers
		(uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, slot,
		 state, completed_at_ms, posted_at_ms, imported_at, spent)
		VALUES ('v6-offer', 561, 'Nature rune', 1, 145, 37, 100, 4,
		        'CANCELLED_BUY', 1700000100000, 1700000000000, 1700000200, 5365)`); err != nil {
		t.Fatalf("seed v6 offer: %v", err)
	}
	if _, err := seed.Exec(`INSERT INTO ge_offers
		(uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, slot,
		 state, completed_at_ms, posted_at_ms, imported_at, spent)
		VALUES ('v6-null-offer', 562, 'Chaos rune', 0, 90, 0, 25, NULL,
		        'EMPTY', NULL, NULL, 1700000202, NULL)`); err != nil {
		t.Fatalf("seed v6 offer with nullable values: %v", err)
	}
	if _, err := seed.Exec(
		`INSERT INTO decisions (decided_at, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
		 VALUES (1700000000500, 1700000000, 561, 'accept', 140, 150, 37, 8, 'v6-offer', 'dec-1')`,
	); err != nil {
		t.Fatalf("seed v6 decision: %v", err)
	}
	if _, err := seed.Exec(
		`INSERT INTO decisions (decided_at, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
		 VALUES (1700000000600, 1700000000, 562, 'skip', 80, 90, 25, 7.25, NULL, NULL)`,
	); err != nil {
		t.Fatalf("seed v6 decision with nullable values: %v", err)
	}
	if _, err := seed.Exec(`INSERT INTO ge_offer_observations
		(event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, imported_at)
		VALUES ('v6-event', 'v6-offer', 0, 1700000000000, 0, NULL, 'BUYING', 'posted', 1700000201)`); err != nil {
		t.Fatalf("seed v6 observation: %v", err)
	}
	if _, err := seed.Exec(`INSERT INTO flip_overrides (uuid, override, updated_at)
		VALUES ('v6-offer', 'force_flip', 1700000300)`); err != nil {
		t.Fatalf("seed flip override: %v", err)
	}
	if _, err := seed.Exec(`INSERT INTO notified_fills (uuid, notified_at)
		VALUES ('v6-offer', 1700000400)`); err != nil {
		t.Fatalf("seed notified fill: %v", err)
	}
	if _, err := seed.Exec("PRAGMA user_version = 6"); err != nil {
		t.Fatalf("stamp user_version=6: %v", err)
	}
	beforeRows := snapshotV6PersonalRows(t, seed)
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed database: %v", err)
	}

	j, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open on v6 database: %v", err)
	}
	defer j.Close()

	var version int
	if err := j.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != SchemaVersion {
		t.Errorf("user_version = %d, want %d", version, SchemaVersion)
	}
	assertIdentitySchema(t, j.db)
	afterRows := snapshotV6PersonalRows(t, j.db)
	if afterRows != beforeRows {
		t.Errorf("v6 personal rows changed during migration\nbefore: %s\n after: %s", beforeRows, afterRows)
	}

	// The new tables must be present and usable end to end, including their
	// declared foreign keys and CHECK constraints.
	if _, err := j.db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES ('u1', 'Op@Example.com', 'op@example.com', 'Op', 'active', 'admin', 1, 1)`,
	); err != nil {
		t.Fatalf("insert user into migrated database: %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('u1', 'encoded-hash', 1)`,
	); err != nil {
		t.Fatalf("insert password_credentials into migrated database: %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO security_events (event_id, occurred_at_ms, actor_user_id, subject_user_id, event_type, outcome, metadata_json)
		 VALUES ('ev1', 1, 'u1', 'u1', 'login', 'success', '{}')`,
	); err != nil {
		t.Fatalf("insert security_events into migrated database: %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO bootstrap_state (singleton, completed_at_ms, initial_owner_id) VALUES (1, 1, 'u1')`,
	); err != nil {
		t.Fatalf("insert bootstrap_state into migrated database: %v", err)
	}

	// Re-opening an already-migrated (v7) database must not error trying to
	// CREATE TABLE a second time.
	j2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("re-opening an already-migrated journal.db must not error: %v", err)
	}
	if err := j2.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestMigrationV6ToV7RollsBackOnFailure(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")
	seed, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for seeding: %v", err)
	}
	if _, err := seed.Exec(v6Schema); err != nil {
		t.Fatalf("create v6 schema: %v", err)
	}
	// This v6-compatible name collision lets CREATE TABLE IF NOT EXISTS pass,
	// then makes the following security_events_time CREATE INDEX fail because
	// the expected columns do not exist. The users and password_credentials
	// statements have already run inside the migration transaction by then.
	if _, err := seed.Exec(`CREATE TABLE security_events (legacy_value TEXT)`); err != nil {
		t.Fatalf("create conflicting table: %v", err)
	}
	if _, err := seed.Exec("PRAGMA user_version = 6"); err != nil {
		t.Fatalf("stamp user_version=6: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed database: %v", err)
	}

	if _, err := Open(dbPath); err == nil {
		t.Fatal("expected migration to fail on incompatible security_events table")
	}

	inspect, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open failed migration for inspection: %v", err)
	}
	defer inspect.Close()
	var version int
	if err := inspect.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != 6 {
		t.Errorf("failed migration changed user_version to %d, want 6", version)
	}
	var newTableCount int
	if err := inspect.QueryRow(`SELECT count(*) FROM sqlite_master
		WHERE type='table' AND name IN ('users', 'password_credentials', 'bootstrap_state')`).Scan(&newTableCount); err != nil {
		t.Fatalf("inspect rolled-back tables: %v", err)
	}
	if newTableCount != 0 {
		t.Errorf("failed migration left %d newly-created identity tables, want 0", newTableCount)
	}
	var conflictSQL string
	if err := inspect.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='security_events'`).Scan(&conflictSQL); err != nil {
		t.Fatalf("inspect preexisting conflicting table: %v", err)
	}
	if conflictSQL != "CREATE TABLE security_events (legacy_value TEXT)" {
		t.Errorf("failed migration changed the preexisting table: %q", conflictSQL)
	}
}

func TestConcurrentV6ToV7MigrationRunsExactlyOnce(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")
	seed, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for seeding: %v", err)
	}
	if _, err := seed.Exec(v6Schema); err != nil {
		t.Fatalf("create v6 schema: %v", err)
	}
	if _, err := seed.Exec("PRAGMA journal_mode = WAL"); err != nil {
		t.Fatalf("set v6 journal mode: %v", err)
	}
	if _, err := seed.Exec("PRAGMA user_version = 6"); err != nil {
		t.Fatalf("stamp user_version=6: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed database: %v", err)
	}

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			j, err := Open(dbPath)
			if err == nil {
				err = j.Close()
			}
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent Open: %v", err)
		}
	}

	inspect, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open migrated database for inspection: %v", err)
	}
	defer inspect.Close()
	var version int
	if err := inspect.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != SchemaVersion {
		t.Errorf("user_version = %d, want %d", version, SchemaVersion)
	}
	var identityTables int
	if err := inspect.QueryRow(`SELECT count(*) FROM sqlite_master
		WHERE type='table' AND name IN ('users', 'password_credentials', 'security_events', 'bootstrap_state')`).Scan(&identityTables); err != nil {
		t.Fatalf("inspect identity tables: %v", err)
	}
	if identityTables != 4 {
		t.Errorf("identity table count = %d, want 4", identityTables)
	}
	var timeIndexes int
	if err := inspect.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name='security_events_time'`).Scan(&timeIndexes); err != nil {
		t.Fatalf("inspect security_events_time: %v", err)
	}
	if timeIndexes != 1 {
		t.Errorf("security_events_time count = %d, want 1", timeIndexes)
	}
}

// TestFreshSchemaIdentityConstraints pins the v7 physical shape's
// constraints on a fresh database: users.email_key uniqueness, the
// status/role enums, password_credentials' cascading ownership FK,
// security_events' nullifying actor/subject FKs plus its metadata_json
// shape guard, the security_events time index, and bootstrap_state's
// singleton CHECK.
func TestFreshSchemaIdentityConstraints(t *testing.T) {
	j := newTestJournal(t)
	assertIdentitySchema(t, j.db)

	nullPrimaryKeys := map[string]string{
		"users.user_id": `INSERT INTO users
			(user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
			VALUES (NULL, 'null-user@example.com', 'null-user@example.com', 'Name', 'active', 'user', 1, 1)`,
		"password_credentials.user_id": `INSERT INTO password_credentials
			(user_id, password_hash, changed_at_ms) VALUES (NULL, 'hash', 1)`,
		"security_events.event_id": `INSERT INTO security_events
			(event_id, occurred_at_ms, event_type, outcome, metadata_json)
			VALUES (NULL, 1, 'login', 'failure', '{}')`,
	}
	for name, statement := range nullPrimaryKeys {
		t.Run(name+" rejects NULL", func(t *testing.T) {
			if _, err := j.db.Exec(statement); err == nil {
				t.Fatalf("expected NULL %s to violate NOT NULL", name)
			} else if !strings.Contains(strings.ToUpper(err.Error()), "NOT NULL") {
				t.Fatalf("expected a NOT NULL constraint error, got %v", err)
			}
		})
	}

	insertUser := func(userID, emailKey string) error {
		_, err := j.db.Exec(
			`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
			 VALUES (?, ?, ?, 'Name', 'active', 'user', 1, 1)`,
			userID, emailKey, emailKey,
		)
		return err
	}
	if err := insertUser("u1", "dupe@example.com"); err != nil {
		t.Fatalf("insert first user: %v", err)
	}
	if err := insertUser("u2", "dupe@example.com"); err == nil {
		t.Fatal("expected a second user with the same email_key to violate UNIQUE")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
		t.Fatalf("expected a UNIQUE constraint error, got %v", err)
	}

	if _, err := j.db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES ('bad-status', 'a@b.com', 'a@b.com', 'Name', 'not_a_status', 'user', 1, 1)`,
	); err == nil {
		t.Fatal("expected an invalid status to violate its CHECK constraint")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
		t.Fatalf("expected a CHECK constraint error, got %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES ('bad-role', 'c@d.com', 'c@d.com', 'Name', 'active', 'superuser', 1, 1)`,
	); err == nil {
		t.Fatal("expected an invalid role to violate its CHECK constraint")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
		t.Fatalf("expected a CHECK constraint error, got %v", err)
	}

	if _, err := j.db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('u1', 'hash', 1)`,
	); err != nil {
		t.Fatalf("insert password_credentials: %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO security_events (event_id, occurred_at_ms, actor_user_id, subject_user_id, event_type, outcome, metadata_json)
		 VALUES ('ev1', 1, 'u1', 'u1', 'login', 'success', '{}')`,
	); err != nil {
		t.Fatalf("insert security_events: %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO security_events (event_id, occurred_at_ms, event_type, outcome, metadata_json)
		 VALUES ('ev-bad-json', 1, 'login', 'failure', 'not json')`,
	); err == nil {
		t.Fatal("expected non-JSON metadata_json to violate its json_valid CHECK")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
		t.Fatalf("expected a CHECK constraint error, got %v", err)
	}

	var indexCount int
	if err := j.db.QueryRow(`SELECT count(*) FROM pragma_index_list('security_events') WHERE name='security_events_time'`).Scan(&indexCount); err != nil {
		t.Fatalf("inspect security_events index: %v", err)
	}
	if indexCount != 1 {
		t.Errorf("security_events_time index count = %d, want 1", indexCount)
	}

	if _, err := j.db.Exec(`DELETE FROM users WHERE user_id = 'u1'`); err != nil {
		t.Fatalf("delete owning user: %v", err)
	}
	var credCount int
	if err := j.db.QueryRow(`SELECT count(*) FROM password_credentials WHERE user_id = 'u1'`).Scan(&credCount); err != nil {
		t.Fatalf("count password_credentials after owner deletion: %v", err)
	}
	if credCount != 0 {
		t.Errorf("expected password_credentials to cascade-delete with its user, found %d rows", credCount)
	}
	var actor, subject sql.NullString
	if err := j.db.QueryRow(`SELECT actor_user_id, subject_user_id FROM security_events WHERE event_id = 'ev1'`).Scan(&actor, &subject); err != nil {
		t.Fatalf("read security_events after owner deletion: %v", err)
	}
	if actor.Valid || subject.Valid {
		t.Errorf("expected security_events actor/subject to be nulled on user deletion, got actor=%v subject=%v", actor, subject)
	}

	if _, err := j.db.Exec(
		`INSERT INTO bootstrap_state (singleton, completed_at_ms, initial_owner_id) VALUES (1, 1, NULL)`,
	); err != nil {
		t.Fatalf("insert bootstrap_state singleton row: %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO bootstrap_state (singleton, completed_at_ms, initial_owner_id) VALUES (2, 1, NULL)`,
	); err == nil {
		t.Fatal("expected a non-1 singleton to violate its CHECK constraint")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
		t.Fatalf("expected a CHECK constraint error, got %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO bootstrap_state (singleton, completed_at_ms, initial_owner_id) VALUES (1, 2, NULL)`,
	); err == nil {
		t.Fatal("expected a second bootstrap_state row to violate the singleton primary key")
	}
}

// TestForeignKeysEnforcedAcrossPooledConnectionsForIdentityTables mirrors
// TestForeignKeysEnforcedAcrossPooledConnections for the new v7 tables: an
// orphan password_credentials insert naming a nonexistent user_id must be
// rejected even once the connection pool has opened a second physical
// connection, not just on whichever connection happened to run first.
func TestForeignKeysEnforcedAcrossPooledConnectionsForIdentityTables(t *testing.T) {
	j := newTestJournal(t)

	tx, err := j.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec("SELECT 1"); err != nil {
		t.Fatalf("exec on tx: %v", err)
	}
	defer tx.Rollback()

	if _, err := j.db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('missing-user', 'hash', 1)`,
	); err == nil {
		t.Fatal("expected an orphan password_credentials insert on a second pooled connection to be rejected")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
		t.Errorf("expected a foreign key error, got: %v", err)
	}
}

// seedUser inserts one `users` row directly (bypassing any repository/CLI
// write path, which #17 has no dependency on) so AllUsers's read path is
// tested against the raw table shape.
func seedUser(t *testing.T, j *Journal, userID, email, displayName, status, role string, createdAtMs int64) {
	t.Helper()
	if _, err := j.db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		userID, email, strings.ToLower(email), displayName, status, role, createdAtMs, createdAtMs,
	); err != nil {
		t.Fatalf("seed user %s: %v", userID, err)
	}
}

func TestAllUsersEmpty(t *testing.T) {
	j := newTestJournal(t)
	users, err := j.AllUsers()
	if err != nil {
		t.Fatalf("AllUsers: %v", err)
	}
	if len(users) != 0 {
		t.Fatalf("expected no users, got %+v", users)
	}
}

func TestAllUsersSingle(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "alice@example.com", "Alice", "active", "user", 1000)

	users, err := j.AllUsers()
	if err != nil {
		t.Fatalf("AllUsers: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("expected 1 user, got %+v", users)
	}
	got := users[0]
	if got.UserID != auth.UserID("u1") || got.Email != "alice@example.com" ||
		got.DisplayName != "Alice" || got.Status != auth.StatusActive || got.Role != auth.RoleUser {
		t.Errorf("unexpected user: %+v", got)
	}
}

// TestAllUsersMultipleIncludesEveryStatusAndRole covers the acceptance
// criterion that a pending administrator (or any other status/role
// combination) is listed like any other account -- AllUsers applies no
// WHERE clause on status or role. Ordered by created_at_ms, so seeding out
// of chronological order also exercises the ORDER BY.
func TestAllUsersMultipleIncludesEveryStatusAndRole(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u2", "bob@example.com", "Bob", "disabled", "user", 2000)
	seedUser(t, j, "u1", "alice@example.com", "Alice", "pending", "admin", 1000)
	seedUser(t, j, "u3", "carol@example.com", "Carol", "deactivated", "user", 3000)

	users, err := j.AllUsers()
	if err != nil {
		t.Fatalf("AllUsers: %v", err)
	}
	if len(users) != 3 {
		t.Fatalf("expected 3 users, got %+v", users)
	}
	wantOrder := []string{"u1", "u2", "u3"}
	for i, want := range wantOrder {
		if string(users[i].UserID) != want {
			t.Errorf("users[%d].UserID = %q, want %q (created_at_ms order)", i, users[i].UserID, want)
		}
	}
	if users[0].Status != auth.StatusPending || users[0].Role != auth.RoleAdmin {
		t.Errorf("pending admin not listed unfiltered: %+v", users[0])
	}
}

// TestAllUsersNeverReturnsCredentialFields is the redaction-style test the
// acceptance criteria calls for: seed a sentinel password hash and confirm
// nothing AllUsers returns carries it -- User has no field capable of
// holding it, and this proves that by construction rather than by
// inspecting SQL text.
func TestAllUsersNeverReturnsCredentialFields(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "alice@example.com", "Alice", "active", "user", 1000)
	const sentinel = "argon2id$SENTINEL-DO-NOT-LEAK$deadbeef"
	if _, err := j.db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES (?, ?, ?)`,
		"u1", sentinel, 1000,
	); err != nil {
		t.Fatalf("seed password_credentials: %v", err)
	}

	users, err := j.AllUsers()
	if err != nil {
		t.Fatalf("AllUsers: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("expected 1 user, got %+v", users)
	}
	b, err := json.Marshal(users[0])
	if err != nil {
		t.Fatalf("marshal user: %v", err)
	}
	if strings.Contains(string(b), "SENTINEL") {
		t.Fatalf("AllUsers leaked credential material: %s", b)
	}
}

// -- concurrent Open (openBusyTimeout / busyError) -------------------------

// TestConcurrentOpenOnAFreshJournalAllSucceed covers what
// migrateWaitingOutContention exists for: the DSN's _busy_timeout does not
// cover its own `PRAGMA journal_mode=WAL`, so several openers racing to
// CREATE this file used to get a raw SQLITE_BUSY from the very first physical
// connection. Every opener must instead end up with a usable, fully migrated
// journal.
func TestConcurrentOpenOnAFreshJournalAllSucceed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")

	const openers = 8
	var start sync.WaitGroup
	start.Add(1)
	var done sync.WaitGroup
	errs := make([]error, openers)
	versions := make([]int, openers)
	for i := range openers {
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			j, err := Open(path)
			if err != nil {
				errs[i] = err
				return
			}
			defer j.Close()
			errs[i] = j.db.QueryRow("PRAGMA user_version").Scan(&versions[i])
		}()
	}
	start.Done()
	done.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("opener %d: %v", i, err)
			continue
		}
		if versions[i] != SchemaVersion {
			t.Errorf("opener %d saw user_version %d, want %d", i, versions[i], SchemaVersion)
		}
	}
}

// TestBusyErrorClassifiesOnlyLockCodes pins the numeric classification
// migrateWaitingOutContention retries on. Reading the driver's result code
// rather than its message text is the point: a schema-version refusal or a
// constraint failure must never be mistaken for contention and retried.
func TestBusyErrorClassifiesOnlyLockCodes(t *testing.T) {
	cases := map[string]struct {
		err  error
		want bool
	}{
		"SQLITE_BUSY":                  {codedError{code: 5}, true},
		"SQLITE_LOCKED":                {codedError{code: 6}, true},
		"SQLITE_BUSY_SNAPSHOT":         {codedError{code: 5 | 2<<8}, true},
		"SQLITE_CONSTRAINT":            {codedError{code: 19}, false},
		"SQLITE_ERROR":                 {codedError{code: 1}, false},
		"wrapped SQLITE_BUSY":          {fmt.Errorf("journal: apply schema: %w", codedError{code: 5}), true},
		"uncoded error":                {errors.New("database is locked"), false},
		"schema version refusal":       {&SchemaVersionError{StoredVersion: SchemaVersion + 1}, false},
		"doubly wrapped SQLITE_LOCKED": {fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", codedError{code: 6})), true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := busyError(tc.err); got != tc.want {
				t.Errorf("busyError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// codedError mimics the driver's error shape (an Error() plus a numeric
// Code()) without importing modernc.org/sqlite, matching how busyError
// itself refuses to depend on the concrete driver type.
type codedError struct{ code int }

func (e codedError) Error() string { return fmt.Sprintf("sqlite error %d", e.code) }
func (e codedError) Code() int     { return e.code }

// TestOpenCreatesAPrivateJournalAndLeavesAnExistingModeAlone covers both
// halves of journalFileMode's rule. Since v7 journal.db holds
// password_credentials.password_hash, so a file this package brings into
// existence must not be world-readable -- but an operator's existing
// journal.db is theirs, and silently re-permissioning it is not Open's call.
func TestOpenCreatesAPrivateJournalAndLeavesAnExistingModeAlone(t *testing.T) {
	t.Run("a created journal is private", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "journal.db")
		j, err := Open(path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer j.Close()

		// The -wal and -shm files carry the credential's bytes too: SQLite
		// derives their mode from the main database file, and this asserts
		// that it actually did.
		for _, suffix := range []string{"", "-wal", "-shm"} {
			info, err := os.Stat(path + suffix)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				t.Fatalf("stat %s: %v", path+suffix, err)
			}
			if got := info.Mode().Perm(); got != journalFileMode {
				t.Errorf("%s mode = %04o, want %04o", path+suffix, got, journalFileMode)
			}
		}
	})

	t.Run("an existing journal keeps its own mode", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "journal.db")
		first, err := Open(path)
		if err != nil {
			t.Fatalf("first Open: %v", err)
		}
		first.Close()
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatalf("chmod: %v", err)
		}

		second, err := Open(path)
		if err != nil {
			t.Fatalf("second Open: %v", err)
		}
		defer second.Close()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if got := info.Mode().Perm(); got != 0o644 {
			t.Errorf("mode = %04o, want the operator's own 0644 untouched", got)
		}
	})
}
