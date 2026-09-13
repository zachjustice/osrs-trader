package offers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// This file pins ImportOffers/OfferStore/OverrideStore's behavior against
// expected-output JSON fixtures in testdata/. Every scenario replays the
// exact plugin JSON bytes in e2e/testdata/plugin/ (or, where a
// scenario needs two dump files at once, hand-built JSON matching the same
// wire shape), so a mismatch here is a real behavioral regression, not a
// fixture-authoring artifact.

const pluginDir = "../../../e2e/testdata/plugin"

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
	ImportedAtMs  int64  `json:"imported_at_ms"`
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
			PostedAtMs: o.PostedAtMs, ImportedAtMs: o.ImportedAtMs,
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
			g.ImportedAtMs != w.ImportedAtMs {
			t.Errorf("row %d mismatch:\n got:  %+v\n want: %+v", i, g, w)
		}
	}
}

// testOwnerID is the Account every store in these tests belongs to. The
// offer tables are Account-owned, so a store cannot exist without one; tests
// that care about two Portfolios seed a second account explicitly.
const testOwnerID = "11111111-1111-4111-8111-111111111111"

// newTestJournal opens a fresh journal and seeds one account, returning both
// the pool owner and that account's repository.
func newTestJournal(t *testing.T) (*journal.Journal, *journal.UserJournal) {
	t.Helper()
	return newTestJournalFor(t, testOwnerID)
}

func newTestJournalFor(t *testing.T, owners ...string) (*journal.Journal, *journal.UserJournal) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "journal.db")
	j, err := journal.Open(dbPath)
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	t.Cleanup(func() { _ = j.Close() })
	for _, owner := range owners {
		seedAccount(t, j, owner)
	}
	u, err := j.ForUser(auth.UserID(owners[0]))
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	return j, u
}

func seedAccount(t *testing.T, j *journal.Journal, userID string) {
	t.Helper()
	if _, err := j.DB().Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, 'Operator', 'active', 'user', 1, 1)`,
		userID, userID+"@example.com", userID+"@example.com",
	); err != nil {
		t.Fatalf("seed account %s: %v", userID, err)
	}
}

func newStore(t *testing.T) *OfferStore {
	t.Helper()
	_, u := newTestJournal(t)
	return NewOfferStore(u)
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

// TestOverrideSurvivesReimport proves an override set on an offer's uuid
// survives a re-import of that same offer -- against
// testdata/override_survives_reimport.json.
func TestOverrideSurvivesReimport(t *testing.T) {
	var fixture struct {
		BeforeOverrides map[string]string `json:"before_overrides"`
		AfterOverrides  map[string]string `json:"after_overrides"`
		Rows            []fixtureRow      `json:"rows"`
	}
	loadFixture(t, "override_survives_reimport.json", &fixture)

	_, owner := newTestJournal(t)
	store := NewOfferStore(owner)
	ostore := NewOverrideStore(owner)

	imported1 := int64(1_000)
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

	imported2 := int64(2_000)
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

// TestOverrideSetClearInvalid pins set/clear-via-nil/invalid-value behavior
// for OverrideStore against testdata/override_set_clear_invalid.json.
func TestOverrideSetClearInvalid(t *testing.T) {
	var fixture struct {
		Mid           map[string]string `json:"mid"`
		NotFlipUUIDs  []string          `json:"not_flip_uuids"`
		AfterClear    map[string]string `json:"after_clear"`
		InvalidRaised bool              `json:"invalid_raised"`
	}
	loadFixture(t, "override_set_clear_invalid.json", &fixture)

	_, owner := newTestJournal(t)
	store := NewOfferStore(owner)
	ostore := NewOverrideStore(owner)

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
