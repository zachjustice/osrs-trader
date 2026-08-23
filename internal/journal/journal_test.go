package journal

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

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
