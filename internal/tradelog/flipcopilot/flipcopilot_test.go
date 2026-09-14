package offers

import (
	"os"
	"path/filepath"
	"testing"
)

// This file pins ImportOffers/FlattenOfferRecord's behavior against
// expected-output JSON fixtures in testdata/. Every scenario replays the
// exact plugin JSON bytes in e2e/testdata/plugin/ (or, where a
// scenario needs two dump files at once, hand-built JSON matching the same
// wire shape), so a mismatch here is a real behavioral regression, not a
// fixture-authoring artifact.

// TestImportOffersBackupCompanionOnlyForShapeParity proves the
// .backup.json companion is read and its rows land in ge_offers just like
// the live file (root CLAUDE.md: "kept for shape-parity only -- nothing
// writes it yet" describes what currently produces the file, not that this
// importer should ignore it).
func TestImportOffersBackupCompanionOnlyForShapeParity(t *testing.T) {
	dir := t.TempDir()
	backupPath := filepath.Join(dir, "trades.backup.json")
	writeFile(t, backupPath, `{"trades":[{"id":1,"name":"Backup item","h":{"sO":[
		{"uuid":"backup-1","id":1,"b":true,"p":5,"t":10,"cQIT":1,"tQIT":1,"s":0,"st":"BOUGHT"}
	]}}]}`)

	store := newStore(t)
	imported := int64(1)
	// No live file at all -- only the backup companion.
	result, err := ImportOffers(store, filepath.Join(dir, "no-live.json"), backupPath, &imported)
	if err != nil {
		t.Fatalf("ImportOffers: %v", err)
	}
	if result.OffersProcessed != 1 || result.LiveOfferCount != 0 {
		t.Errorf("result = %+v, want OffersProcessed=1 LiveOfferCount=0", result)
	}
	exists, err := store.OfferExists("backup-1")
	if err != nil {
		t.Fatalf("OfferExists: %v", err)
	}
	if !exists {
		t.Error("expected the backup-only offer to be imported")
	}
}

// TestUpsertOffersMonotonicAcrossImport is the end-to-end shape of the
// same guard: the plugin pushes a terminal offer, then ImportOffers reads
// a trades.json that the plugin has not compacted since the offer was
// still open. The pushed row must survive.
func TestUpsertOffersMonotonicAcrossImport(t *testing.T) {
	dir := t.TempDir()
	livePath := filepath.Join(dir, "trades.json")
	writeFile(t, livePath, `{"trades":[{"id":561,"name":"Nature rune","h":{"sO":[
		{"uuid":"u1","b":true,"p":100,"cQIT":5,"tQIT":100,"s":0,"st":"BUYING","t":1000}]}}]}`)

	store := newStore(t)
	if _, err := store.UpsertOffers([]OfferRecord{offer("u1", "BOUGHT", 100, 100)}, 2000); err != nil {
		t.Fatalf("push: %v", err)
	}
	if _, err := ImportOffers(store, livePath, "", nil); err != nil {
		t.Fatalf("ImportOffers: %v", err)
	}

	rows, err := store.AllOffers()
	if err != nil {
		t.Fatalf("AllOffers: %v", err)
	}
	if rows[0].State != "BOUGHT" || rows[0].QtyFilled != 100 {
		t.Errorf("stale snapshot reverted a pushed offer: state=%q qty_filled=%d, want BOUGHT/100",
			rows[0].State, rows[0].QtyFilled)
	}
}

// TestFlattenOfferRecordSpentPresentAndAbsent pins Change 6's parsing rule
// for "sp" (spent): present and coercible -> a non-nil OfferRecord.Spent;
// absent (every record written by a plugin build before this field
// existed) -> nil, not a dropped record and not a zero value that would be
// mistaken for a real 0-gp fill.
func TestFlattenOfferRecordSpentPresentAndAbsent(t *testing.T) {
	withSpent := map[string]any{
		"uuid": "u1", "id": float64(554), "b": true, "p": float64(100),
		"cQIT": float64(10), "tQIT": float64(10), "s": float64(0), "st": "BOUGHT",
		"sp": float64(800),
	}
	rec, ok := FlattenOfferRecord(nil, "Fire rune", withSpent)
	if !ok {
		t.Fatal("expected FlattenOfferRecord to accept a record with a numeric sp")
	}
	if rec.Spent == nil || *rec.Spent != 800 {
		t.Errorf("Spent = %v, want 800", rec.Spent)
	}

	withoutSpent := map[string]any{
		"uuid": "u2", "id": float64(554), "b": true, "p": float64(100),
		"cQIT": float64(10), "tQIT": float64(10), "s": float64(0), "st": "BOUGHT",
	}
	rec2, ok := FlattenOfferRecord(nil, "Fire rune", withoutSpent)
	if !ok {
		t.Fatal("expected FlattenOfferRecord to accept a record with no sp key")
	}
	if rec2.Spent != nil {
		t.Errorf("Spent = %v, want nil for a record with no sp key", *rec2.Spent)
	}

	explicitNull := map[string]any{
		"uuid": "u3", "id": float64(554), "b": true, "p": float64(100),
		"cQIT": float64(10), "tQIT": float64(10), "s": float64(0), "st": "BOUGHT",
		"sp": nil,
	}
	rec3, ok := FlattenOfferRecord(nil, "Fire rune", explicitNull)
	if !ok {
		t.Fatal("expected FlattenOfferRecord to accept a record with an explicit null sp")
	}
	if rec3.Spent != nil {
		t.Errorf("Spent = %v, want nil for an explicit null sp", *rec3.Spent)
	}

	uncoercible := map[string]any{
		"uuid": "u4", "id": float64(554), "b": true, "p": float64(100),
		"cQIT": float64(10), "tQIT": float64(10), "s": float64(0), "st": "BOUGHT",
		"sp": "not-a-number",
	}
	if _, ok := FlattenOfferRecord(nil, "Fire rune", uncoercible); ok {
		t.Error("expected FlattenOfferRecord to drop a record with an uncoercible sp")
	}
}

// TestCleanImport replays happy.json + malformed.json (as one
// import_offers call) and in_flight.json + partial_fill.json (as a
// second), covering every offer state (BOUGHT/SOLD/BUYING/SELLING/
// CANCELLED_BUY/CANCELLED_SELL) and malformed.json's dropped rows, against
// testdata/clean_import.json.
func TestCleanImport(t *testing.T) {
	var fixture struct {
		ResultHappyMalformed  ImportResult `json:"result_happy_malformed"`
		ResultInFlightPartial ImportResult `json:"result_in_flight_partial"`
		Rows                  []fixtureRow `json:"rows"`
	}
	loadFixture(t, "clean_import.json", &fixture)

	store := newStore(t)
	imported := int64(1787273000_000)

	result, err := ImportOffers(store, filepath.Join(pluginDir, "happy.json"), filepath.Join(pluginDir, "malformed.json"), &imported)
	if err != nil {
		t.Fatalf("ImportOffers (happy+malformed): %v", err)
	}
	if result.OffersProcessed != fixture.ResultHappyMalformed.OffersProcessed ||
		result.LiveOfferCount != fixture.ResultHappyMalformed.LiveOfferCount {
		t.Errorf("result = %+v, want %+v", result, fixture.ResultHappyMalformed)
	}

	result2, err := ImportOffers(store, filepath.Join(pluginDir, "in_flight.json"), filepath.Join(pluginDir, "partial_fill.json"), &imported)
	if err != nil {
		t.Fatalf("ImportOffers (in_flight+partial_fill): %v", err)
	}
	if result2.OffersProcessed != fixture.ResultInFlightPartial.OffersProcessed ||
		result2.LiveOfferCount != fixture.ResultInFlightPartial.LiveOfferCount {
		t.Errorf("result2 = %+v, want %+v", result2, fixture.ResultInFlightPartial)
	}

	assertRowsEqual(t, rowsFromStore(t, store), fixture.Rows)
}

// TestIdempotentReimport proves a re-import of the same live file does not
// duplicate rows -- only imported_at_ms (and any changed fields) move, against
// testdata/idempotent_reimport.json.
func TestIdempotentReimport(t *testing.T) {
	var fixture struct {
		RowCountFirst  int          `json:"row_count_first"`
		RowCountSecond int          `json:"row_count_second"`
		ResultSecond   ImportResult `json:"result_second"`
		Rows           []fixtureRow `json:"rows"`
	}
	loadFixture(t, "idempotent_reimport.json", &fixture)

	store := newStore(t)
	first := int64(1_000_000)
	if _, err := ImportOffers(store, filepath.Join(pluginDir, "happy.json"), "", &first); err != nil {
		t.Fatalf("first ImportOffers: %v", err)
	}
	firstRows := rowsFromStore(t, store)
	if len(firstRows) != fixture.RowCountFirst {
		t.Fatalf("row count after first import = %d, want %d", len(firstRows), fixture.RowCountFirst)
	}

	second := int64(2_000_000)
	result, err := ImportOffers(store, filepath.Join(pluginDir, "happy.json"), "", &second)
	if err != nil {
		t.Fatalf("second ImportOffers: %v", err)
	}
	if result.OffersProcessed != fixture.ResultSecond.OffersProcessed {
		t.Errorf("second result = %+v, want %+v", result, fixture.ResultSecond)
	}

	secondRows := rowsFromStore(t, store)
	if len(secondRows) != fixture.RowCountSecond {
		t.Fatalf("row count after second import = %d, want %d (re-import must not duplicate rows)", len(secondRows), fixture.RowCountSecond)
	}
	assertRowsEqual(t, secondRows, fixture.Rows)
}

// TestMissingFiles proves neither live nor backup existing is a silent
// no-op (not an error), against testdata/missing_files.json.
func TestMissingFiles(t *testing.T) {
	var fixture struct {
		Result ImportResult `json:"result"`
		Rows   []fixtureRow `json:"rows"`
	}
	loadFixture(t, "missing_files.json", &fixture)

	store := newStore(t)
	imported := int64(1_234_000)
	dir := t.TempDir()
	result, err := ImportOffers(store, filepath.Join(dir, "no-such-live.json"), filepath.Join(dir, "no-such-backup.json"), &imported)
	if err != nil {
		t.Fatalf("ImportOffers on missing files should not error: %v", err)
	}
	if result.OffersProcessed != 0 || result.LiveOfferCount != 0 || result.ImportedAtMs != fixture.Result.ImportedAtMs {
		t.Errorf("result = %+v, want %+v", result, fixture.Result)
	}
	assertRowsEqual(t, rowsFromStore(t, store), fixture.Rows)
}

// TestBackupThenLiveWins hand-builds a backup+live pair sharing a
// conflicting uuid ("dup1") to prove backup imports first, live imports
// second and wins the upsert, and the shared uuid is double-counted in
// offers_processed -- against testdata/backup_then_live_wins.json.
func TestBackupThenLiveWins(t *testing.T) {
	var fixture struct {
		Result ImportResult `json:"result"`
		Rows   []fixtureRow `json:"rows"`
	}
	loadFixture(t, "backup_then_live_wins.json", &fixture)

	dir := t.TempDir()
	backup := `{"trades":[{"id":100,"name":"Dup item","h":{"sO":[
		{"uuid":"dup1","id":100,"b":true,"p":1,"t":10,"cQIT":1,"tQIT":1,"s":0,"st":"BOUGHT","tradeStartedAt":5},
		{"uuid":"backup-only","id":100,"b":true,"p":2,"t":50,"cQIT":1,"tQIT":1,"s":0,"st":"BOUGHT"}
	]}}]}`
	live := `{"trades":[{"id":100,"name":"Dup item","h":{"sO":[
		{"uuid":"dup1","id":100,"b":true,"p":10,"t":10,"cQIT":1,"tQIT":1,"s":0,"st":"BOUGHT","tradeStartedAt":5},
		{"uuid":"live-only","id":100,"b":false,"p":20,"t":60,"cQIT":1,"tQIT":1,"s":1,"st":"SOLD"}
	]}}]}`
	backupPath := filepath.Join(dir, "trades.backup.json")
	livePath := filepath.Join(dir, "trades.json")
	if err := os.WriteFile(backupPath, []byte(backup), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(livePath, []byte(live), 0o644); err != nil {
		t.Fatal(err)
	}

	store := newStore(t)
	imported := int64(999_000)
	result, err := ImportOffers(store, livePath, backupPath, &imported)
	if err != nil {
		t.Fatalf("ImportOffers: %v", err)
	}
	if result.OffersProcessed != fixture.Result.OffersProcessed || result.LiveOfferCount != fixture.Result.LiveOfferCount {
		t.Errorf("result = %+v, want %+v", result, fixture.Result)
	}
	assertRowsEqual(t, rowsFromStore(t, store), fixture.Rows)
}

// TestMalformedDropsBadRows replays malformed.json alone: a row missing
// "uuid" and a row whose "p" is a non-numeric string are both dropped
// without failing the batch; a well-formed row and a trade with an empty
// sO[] are handled -- against testdata/malformed_truncated.json.
func TestMalformedDropsBadRows(t *testing.T) {
	var fixture struct {
		Result ImportResult `json:"result"`
		Rows   []fixtureRow `json:"rows"`
	}
	loadFixture(t, "malformed_truncated.json", &fixture)

	store := newStore(t)
	imported := int64(42_000)
	result, err := ImportOffers(store, filepath.Join(pluginDir, "malformed.json"), "", &imported)
	if err != nil {
		t.Fatalf("ImportOffers: %v", err)
	}
	if result.OffersProcessed != fixture.Result.OffersProcessed || result.LiveOfferCount != fixture.Result.LiveOfferCount {
		t.Errorf("result = %+v, want %+v", result, fixture.Result)
	}
	assertRowsEqual(t, rowsFromStore(t, store), fixture.Rows)
}

// TestTruncatedJSONErrors proves a genuinely truncated/invalid JSON file
// surfaces an *ImportError rather than crashing or silently importing
// nothing.
func TestTruncatedJSONErrors(t *testing.T) {
	dir := t.TempDir()
	truncatedPath := filepath.Join(dir, "trades.json")
	if err := os.WriteFile(truncatedPath, []byte(`{"trades": [{"id": 1, "name": "X", "h": {"sO": [`), 0o644); err != nil {
		t.Fatal(err)
	}

	store := newStore(t)
	imported := int64(1)
	_, err := ImportOffers(store, truncatedPath, "", &imported)
	if err == nil {
		t.Fatal("expected an error importing truncated/invalid JSON")
	}
	if _, ok := err.(*ImportError); !ok {
		t.Errorf("expected *ImportError, got %T: %v", err, err)
	}
}
