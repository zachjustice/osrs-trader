package offers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// This file pins Go's import_offers/OfferStore/OverrideStore against JSON
// fixtures captured from the *Python* flip.tradelog.offers implementation
// (see testdata/gen_fixtures.py, regenerate with
// `uv run python internal/tradelog/offers/testdata/gen_fixtures.py`).
// Every scenario replays the exact plugin JSON bytes in
// conformance/testdata/plugin/ (or, where a scenario needs two dump files
// at once, hand-built JSON matching the same wire shape), so a Go/Python
// disagreement here is a real behavioral drift, not a fixture-authoring
// artifact.

const pluginDir = "../../../conformance/testdata/plugin"

// row is the JSON shape one fixture's "rows" entries decode into --
// matches OfferStore.all_offers()'s column set exactly, including SQLite's
// dynamically-typed is_buy (0/1) rather than a bool.
type fixtureRow struct {
	UUID          string `json:"uuid"`
	ItemID        int64  `json:"item_id"`
	ItemName      string `json:"item_name"`
	IsBuy         int64  `json:"is_buy"`
	Price         int64  `json:"price"`
	QtyFilled     int64  `json:"qty_filled"`
	QtyTotal      int64  `json:"qty_total"`
	Slot          *int64 `json:"slot"`
	State         string `json:"state"`
	CompletedAtMs *int64 `json:"completed_at_ms"`
	PostedAtMs    *int64 `json:"posted_at_ms"`
	ImportedAt    int64  `json:"imported_at"`
}

func loadFixture(t *testing.T, name string, v any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("decode fixture %s: %v", name, err)
	}
}

func rowsFromStore(t *testing.T, store *OfferStore) []fixtureRow {
	t.Helper()
	all, err := store.AllOffers()
	if err != nil {
		t.Fatalf("AllOffers: %v", err)
	}
	out := make([]fixtureRow, len(all))
	for i, o := range all {
		isBuy := int64(0)
		if o.IsBuy {
			isBuy = 1
		}
		out[i] = fixtureRow{
			UUID: o.UUID, ItemID: o.ItemID, ItemName: o.ItemName, IsBuy: isBuy,
			Price: o.Price, QtyFilled: o.QtyFilled, QtyTotal: o.QtyTotal,
			Slot: o.Slot, State: o.State, CompletedAtMs: o.CompletedAtMs,
			PostedAtMs: o.PostedAtMs, ImportedAt: o.ImportedAt,
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UUID < out[j].UUID })
	return out
}

func ptrEq(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func assertRowsEqual(t *testing.T, got, want []fixtureRow) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("row count = %d, want %d\ngot:  %+v\nwant: %+v", len(got), len(want), got, want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.UUID != w.UUID || g.ItemID != w.ItemID || g.ItemName != w.ItemName ||
			g.IsBuy != w.IsBuy || g.Price != w.Price || g.QtyFilled != w.QtyFilled ||
			g.QtyTotal != w.QtyTotal || !ptrEq(g.Slot, w.Slot) || g.State != w.State ||
			!ptrEq(g.CompletedAtMs, w.CompletedAtMs) || !ptrEq(g.PostedAtMs, w.PostedAtMs) ||
			g.ImportedAt != w.ImportedAt {
			t.Errorf("row %d mismatch:\n got:  %+v\n want: %+v", i, g, w)
		}
	}
}

func newStore(t *testing.T) *OfferStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "journal.db")
	store, err := NewOfferStore(dbPath)
	if err != nil {
		t.Fatalf("NewOfferStore: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

// TestParityCleanImport replays happy.json + malformed.json (as one
// import_offers call) and in_flight.json + partial_fill.json (as a
// second), covering every offer state (BOUGHT/SOLD/BUYING/SELLING/
// CANCELLED_BUY/CANCELLED_SELL) and malformed.json's dropped rows, against
// testdata/clean_import.json.
func TestParityCleanImport(t *testing.T) {
	var fixture struct {
		ResultHappyMalformed  ImportResult `json:"result_happy_malformed"`
		ResultInFlightPartial ImportResult `json:"result_in_flight_partial"`
		Rows                  []fixtureRow `json:"rows"`
	}
	loadFixture(t, "clean_import.json", &fixture)

	store := newStore(t)
	imported := int64(1787273000)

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

// TestParityIdempotentReimport proves a re-import of the same live file
// does not duplicate rows -- only imported_at (and any changed fields)
// move, against testdata/idempotent_reimport.json.
func TestParityIdempotentReimport(t *testing.T) {
	var fixture struct {
		RowCountFirst  int          `json:"row_count_first"`
		RowCountSecond int          `json:"row_count_second"`
		ResultSecond   ImportResult `json:"result_second"`
		Rows           []fixtureRow `json:"rows"`
	}
	loadFixture(t, "idempotent_reimport.json", &fixture)

	store := newStore(t)
	first := int64(1000)
	if _, err := ImportOffers(store, filepath.Join(pluginDir, "happy.json"), "", &first); err != nil {
		t.Fatalf("first ImportOffers: %v", err)
	}
	firstRows := rowsFromStore(t, store)
	if len(firstRows) != fixture.RowCountFirst {
		t.Fatalf("row count after first import = %d, want %d", len(firstRows), fixture.RowCountFirst)
	}

	second := int64(2000)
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

// TestParityMissingFiles proves neither live nor backup existing is a
// silent no-op (not an error), against testdata/missing_files.json.
func TestParityMissingFiles(t *testing.T) {
	var fixture struct {
		Result ImportResult `json:"result"`
		Rows   []fixtureRow `json:"rows"`
	}
	loadFixture(t, "missing_files.json", &fixture)

	store := newStore(t)
	imported := int64(1234)
	dir := t.TempDir()
	result, err := ImportOffers(store, filepath.Join(dir, "no-such-live.json"), filepath.Join(dir, "no-such-backup.json"), &imported)
	if err != nil {
		t.Fatalf("ImportOffers on missing files should not error: %v", err)
	}
	if result.OffersProcessed != 0 || result.LiveOfferCount != 0 || result.ImportedAt != fixture.Result.ImportedAt {
		t.Errorf("result = %+v, want %+v", result, fixture.Result)
	}
	assertRowsEqual(t, rowsFromStore(t, store), fixture.Rows)
}

// TestParityBackupThenLiveWins hand-builds a backup+live pair sharing a
// conflicting uuid ("dup1") to prove backup imports first, live imports
// second and wins the upsert, and the shared uuid is double-counted in
// offers_processed -- against testdata/backup_then_live_wins.json.
func TestParityBackupThenLiveWins(t *testing.T) {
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
	imported := int64(999)
	result, err := ImportOffers(store, livePath, backupPath, &imported)
	if err != nil {
		t.Fatalf("ImportOffers: %v", err)
	}
	if result.OffersProcessed != fixture.Result.OffersProcessed || result.LiveOfferCount != fixture.Result.LiveOfferCount {
		t.Errorf("result = %+v, want %+v", result, fixture.Result)
	}
	assertRowsEqual(t, rowsFromStore(t, store), fixture.Rows)
}

// TestParityMalformedDropsBadRows replays malformed.json alone: a row
// missing "uuid" and a row whose "p" is a non-numeric string are both
// dropped without failing the batch; a well-formed row and a trade with an
// empty sO[] are handled -- against testdata/malformed_truncated.json.
func TestParityMalformedDropsBadRows(t *testing.T) {
	var fixture struct {
		Result ImportResult `json:"result"`
		Rows   []fixtureRow `json:"rows"`
	}
	loadFixture(t, "malformed_truncated.json", &fixture)

	store := newStore(t)
	imported := int64(42)
	result, err := ImportOffers(store, filepath.Join(pluginDir, "malformed.json"), "", &imported)
	if err != nil {
		t.Fatalf("ImportOffers: %v", err)
	}
	if result.OffersProcessed != fixture.Result.OffersProcessed || result.LiveOfferCount != fixture.Result.LiveOfferCount {
		t.Errorf("result = %+v, want %+v", result, fixture.Result)
	}
	assertRowsEqual(t, rowsFromStore(t, store), fixture.Rows)
}

// TestParityTruncatedJSONErrors proves a genuinely truncated/invalid JSON
// file surfaces an *ImportError rather than crashing or silently importing
// nothing -- against testdata/truncated_json_raises.json (which just pins
// that Python's OfferImportError fires; this test checks the Go
// equivalent).
func TestParityTruncatedJSONErrors(t *testing.T) {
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

// TestParityOverrideSurvivesReimport proves an override set on an offer's
// uuid survives a re-import of that same offer -- against
// testdata/override_survives_reimport.json.
func TestParityOverrideSurvivesReimport(t *testing.T) {
	var fixture struct {
		BeforeOverrides map[string]string `json:"before_overrides"`
		AfterOverrides  map[string]string `json:"after_overrides"`
		Rows            []fixtureRow      `json:"rows"`
	}
	loadFixture(t, "override_survives_reimport.json", &fixture)

	dbPath := filepath.Join(t.TempDir(), "journal.db")
	store, err := NewOfferStore(dbPath)
	if err != nil {
		t.Fatalf("NewOfferStore: %v", err)
	}
	defer store.Close()
	ostore, err := NewOverrideStore(dbPath)
	if err != nil {
		t.Fatalf("NewOverrideStore: %v", err)
	}
	defer ostore.Close()

	imported1 := int64(1)
	if _, err := ImportOffers(store, filepath.Join(pluginDir, "happy.json"), "", &imported1); err != nil {
		t.Fatalf("first ImportOffers: %v", err)
	}
	notFlip := "not_flip"
	if err := ostore.SetOverride("happy-554-buy-1", &notFlip, 100); err != nil {
		t.Fatalf("SetOverride: %v", err)
	}
	before, err := ostore.AllOverrides()
	if err != nil {
		t.Fatalf("AllOverrides: %v", err)
	}
	if len(before) != len(fixture.BeforeOverrides) || before["happy-554-buy-1"] != fixture.BeforeOverrides["happy-554-buy-1"] {
		t.Errorf("before overrides = %+v, want %+v", before, fixture.BeforeOverrides)
	}

	imported2 := int64(2)
	if _, err := ImportOffers(store, filepath.Join(pluginDir, "happy.json"), "", &imported2); err != nil {
		t.Fatalf("second ImportOffers: %v", err)
	}
	after, err := ostore.AllOverrides()
	if err != nil {
		t.Fatalf("AllOverrides: %v", err)
	}
	if len(after) != len(fixture.AfterOverrides) || after["happy-554-buy-1"] != fixture.AfterOverrides["happy-554-buy-1"] {
		t.Errorf("after overrides = %+v, want %+v (override must survive a re-import)", after, fixture.AfterOverrides)
	}
	assertRowsEqual(t, rowsFromStore(t, store), fixture.Rows)
}

// TestParityOverrideSetClearInvalid pins set/clear-via-nil/invalid-value
// behavior for OverrideStore against testdata/override_set_clear_invalid.json.
func TestParityOverrideSetClearInvalid(t *testing.T) {
	var fixture struct {
		Mid           map[string]string `json:"mid"`
		NotFlipUUIDs  []string          `json:"not_flip_uuids"`
		AfterClear    map[string]string `json:"after_clear"`
		InvalidRaised bool              `json:"invalid_raised"`
	}
	loadFixture(t, "override_set_clear_invalid.json", &fixture)

	dbPath := filepath.Join(t.TempDir(), "journal.db")
	store, err := NewOfferStore(dbPath)
	if err != nil {
		t.Fatalf("NewOfferStore: %v", err)
	}
	defer store.Close()
	ostore, err := NewOverrideStore(dbPath)
	if err != nil {
		t.Fatalf("NewOverrideStore: %v", err)
	}
	defer ostore.Close()

	imported := int64(1)
	if _, err := ImportOffers(store, filepath.Join(pluginDir, "happy.json"), "", &imported); err != nil {
		t.Fatalf("ImportOffers: %v", err)
	}

	notFlip, forceFlip := "not_flip", "force_flip"
	if err := ostore.SetOverride("happy-554-buy-1", &notFlip, 10); err != nil {
		t.Fatalf("SetOverride not_flip: %v", err)
	}
	if err := ostore.SetOverride("happy-561-buy-1", &forceFlip, 20); err != nil {
		t.Fatalf("SetOverride force_flip: %v", err)
	}
	mid, err := ostore.AllOverrides()
	if err != nil {
		t.Fatalf("AllOverrides: %v", err)
	}
	if len(mid) != len(fixture.Mid) {
		t.Errorf("mid overrides = %+v, want %+v", mid, fixture.Mid)
	}
	for k, v := range fixture.Mid {
		if mid[k] != v {
			t.Errorf("mid overrides[%s] = %v, want %v", k, mid[k], v)
		}
	}

	notFlipUUIDs, err := ostore.NotFlipUUIDs()
	if err != nil {
		t.Fatalf("NotFlipUUIDs: %v", err)
	}
	if len(notFlipUUIDs) != len(fixture.NotFlipUUIDs) {
		t.Errorf("not_flip_uuids = %+v, want %+v", notFlipUUIDs, fixture.NotFlipUUIDs)
	}
	for _, u := range fixture.NotFlipUUIDs {
		if !notFlipUUIDs[u] {
			t.Errorf("expected %s in not_flip_uuids", u)
		}
	}

	if err := ostore.SetOverride("happy-554-buy-1", nil, 30); err != nil {
		t.Fatalf("SetOverride clear: %v", err)
	}
	afterClear, err := ostore.AllOverrides()
	if err != nil {
		t.Fatalf("AllOverrides: %v", err)
	}
	if len(afterClear) != len(fixture.AfterClear) {
		t.Errorf("after_clear overrides = %+v, want %+v", afterClear, fixture.AfterClear)
	}
	for k, v := range fixture.AfterClear {
		if afterClear[k] != v {
			t.Errorf("after_clear overrides[%s] = %v, want %v", k, afterClear[k], v)
		}
	}

	bogus := "bogus"
	invalidErr := ostore.SetOverride("happy-561-buy-1", &bogus, 40)
	if (invalidErr != nil) != fixture.InvalidRaised {
		t.Errorf("SetOverride with invalid value: err=%v, want raised=%v", invalidErr, fixture.InvalidRaised)
	}
}
