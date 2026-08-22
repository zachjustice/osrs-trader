package offers

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// TestNewOfferStorePropagatesSchemaVersionError pins that this package
// surfaces internal/journal's downgrade guard rather than masking it: an
// old binary opening a journal.db stamped with a newer user_version than
// this code understands must fail loudly, exactly like every other caller
// of journal.Open.
func TestNewOfferStorePropagatesSchemaVersionError(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")

	j, err := journal.Open(dbPath)
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for stamping: %v", err)
	}
	if _, err := db.Exec("PRAGMA user_version = 999"); err != nil {
		t.Fatalf("stamp user_version: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close stamping connection: %v", err)
	}

	_, err = NewOfferStore(dbPath)
	if err == nil {
		t.Fatal("expected NewOfferStore to fail opening a newer-than-understood journal.db")
	}
	var schemaErr *journal.SchemaVersionError
	if !errors.As(err, &schemaErr) {
		t.Fatalf("expected a *journal.SchemaVersionError, got %T: %v", err, err)
	}
}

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

// TestOpenOffersFiltersToNonTerminalStates pins the BUYING/SELLING filter:
// terminal states (BOUGHT/SOLD/CANCELLED_*) must never appear, and this
// package's job is to record every state faithfully in ge_offers (so
// AllOffers sees them all) while OpenOffers narrows to the live ones.
func TestOpenOffersFiltersToNonTerminalStates(t *testing.T) {
	store := newStore(t)
	records := []OfferRecord{
		{UUID: "buying-1", ItemID: 1, ItemName: "A", IsBuy: true, State: "BUYING"},
		{UUID: "selling-1", ItemID: 2, ItemName: "B", IsBuy: false, State: "SELLING"},
		{UUID: "bought-1", ItemID: 3, ItemName: "C", IsBuy: true, State: "BOUGHT"},
		{UUID: "sold-1", ItemID: 4, ItemName: "D", IsBuy: false, State: "SOLD"},
	}
	if _, err := store.UpsertOffers(records, 100); err != nil {
		t.Fatalf("UpsertOffers: %v", err)
	}

	all, err := store.AllOffers()
	if err != nil {
		t.Fatalf("AllOffers: %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("AllOffers must record every state faithfully, got %d rows", len(all))
	}

	open, err := store.OpenOffers()
	if err != nil {
		t.Fatalf("OpenOffers: %v", err)
	}
	if len(open) != 2 {
		t.Fatalf("OpenOffers = %d rows, want 2 (BUYING+SELLING only)", len(open))
	}
	for _, o := range open {
		if o.State != "BUYING" && o.State != "SELLING" {
			t.Errorf("OpenOffers returned a terminal-state row: %+v", o)
		}
	}
}

// TestRecentBuyQtyByItemSumsFilledAcrossStates pins that qty consumed
// against the rolling GE buy limit counts every buy offer with a nonzero
// fill regardless of state (an in-flight BUYING offer's filled-so-far
// portion counts right now, same as a terminal row's).
func TestRecentBuyQtyByItemSumsFilledAcrossStates(t *testing.T) {
	store := newStore(t)
	ms := func(v int64) *int64 { return &v }
	records := []OfferRecord{
		{UUID: "b1", ItemID: 42, IsBuy: true, QtyFilled: 5, State: "BOUGHT", CompletedAtMs: ms(2_000_000)},
		{UUID: "b2", ItemID: 42, IsBuy: true, QtyFilled: 3, State: "BUYING", PostedAtMs: ms(2_500_000)},
		{UUID: "b3", ItemID: 42, IsBuy: true, QtyFilled: 0, State: "BUYING", PostedAtMs: ms(2_600_000)}, // zero-fill excluded
		{UUID: "s1", ItemID: 42, IsBuy: false, QtyFilled: 10, State: "SOLD", CompletedAtMs: ms(2_100_000)},
		{UUID: "old", ItemID: 42, IsBuy: true, QtyFilled: 99, State: "BOUGHT", CompletedAtMs: ms(500_000)}, // before window
	}
	if _, err := store.UpsertOffers(records, 1); err != nil {
		t.Fatalf("UpsertOffers: %v", err)
	}

	got, err := store.RecentBuyQtyByItem(1_000_000)
	if err != nil {
		t.Fatalf("RecentBuyQtyByItem: %v", err)
	}
	if got[42] != 8 {
		t.Errorf("RecentBuyQtyByItem[42] = %d, want 8 (5 BOUGHT + 3 in-flight BUYING, excluding the zero-fill row and the pre-window row)", got[42])
	}
}

// TestLastBuyAndSellPrice pins the raw last-offer-price accessors: most
// recent by completed_at_ms, separately for buys and sells.
func TestLastBuyAndSellPrice(t *testing.T) {
	store := newStore(t)
	ms := func(v int64) *int64 { return &v }
	records := []OfferRecord{
		{UUID: "buy-old", ItemID: 7, IsBuy: true, Price: 100, State: "BOUGHT", CompletedAtMs: ms(1000)},
		{UUID: "buy-new", ItemID: 7, IsBuy: true, Price: 150, State: "BOUGHT", CompletedAtMs: ms(2000)},
		{UUID: "sell-1", ItemID: 7, IsBuy: false, Price: 200, State: "SOLD", CompletedAtMs: ms(1500)},
	}
	if _, err := store.UpsertOffers(records, 1); err != nil {
		t.Fatalf("UpsertOffers: %v", err)
	}

	buyPrice, err := store.LastBuyPrice(7)
	if err != nil || buyPrice == nil || *buyPrice != 150 {
		t.Errorf("LastBuyPrice(7) = %v, err=%v, want 150", buyPrice, err)
	}
	sellPrice, err := store.LastSellPrice(7)
	if err != nil || sellPrice == nil || *sellPrice != 200 {
		t.Errorf("LastSellPrice(7) = %v, err=%v, want 200", sellPrice, err)
	}
	missing, err := store.LastBuyPrice(999)
	if err != nil || missing != nil {
		t.Errorf("LastBuyPrice(999) = %v, err=%v, want nil,nil", missing, err)
	}
}

// TestAlreadyNotifiedAndMarkNotified pins notified_fills's dedup contract.
func TestAlreadyNotifiedAndMarkNotified(t *testing.T) {
	store := newStore(t)
	before, err := store.AlreadyNotified([]string{"a", "b"})
	if err != nil {
		t.Fatalf("AlreadyNotified: %v", err)
	}
	if len(before) != 0 {
		t.Errorf("expected no uuids notified yet, got %+v", before)
	}

	if err := store.MarkNotified("a", 100); err != nil {
		t.Fatalf("MarkNotified: %v", err)
	}
	// A second mark for the same uuid must be a no-op, not an error.
	if err := store.MarkNotified("a", 200); err != nil {
		t.Fatalf("MarkNotified (repeat): %v", err)
	}

	after, err := store.AlreadyNotified([]string{"a", "b"})
	if err != nil {
		t.Fatalf("AlreadyNotified: %v", err)
	}
	if !after["a"] || after["b"] {
		t.Errorf("AlreadyNotified = %+v, want only 'a' true", after)
	}
}

// TestUpsertOffersEmptyIsNoop pins upsert_offers([]) -> 0, no error, matching
// Python's `if not offers: return 0` short-circuit.
func TestUpsertOffersEmptyIsNoop(t *testing.T) {
	store := newStore(t)
	n, err := store.UpsertOffers(nil, 100)
	if err != nil || n != 0 {
		t.Errorf("UpsertOffers(nil) = %d, err=%v, want 0, nil", n, err)
	}
}

func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
