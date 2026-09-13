package offers

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// TestOfferStoreBorrowsJournalPool proves the offer store uses the journal's
// pool without taking ownership of it: offer SQL can run, followed by journal
// SQL through the same still-open pool, and then closing the Journal breaks
// the store's queries too -- a separately owned connection would not notice.
func TestOfferStoreBorrowsJournalPool(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")
	j, err := journal.Open(dbPath)
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	defer j.Close()

	store := NewOfferStore(j)
	if _, err := store.UpsertOffers([]OfferRecord{{
		UUID: "borrowed-pool", ItemID: 1, ItemName: "Test", State: "BUYING",
	}}, 1); err != nil {
		t.Fatalf("UpsertOffers: %v", err)
	}
	if err := j.RecordRun(2, "test-sha", 1, map[string]any{}, nil); err != nil {
		t.Fatalf("RecordRun after OfferStore use: %v", err)
	}

	// If OfferStore held a separate connection instead of borrowing the
	// Journal's pool, closing the Journal would leave the store's queries
	// still working.
	if err := j.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := store.UpsertOffers([]OfferRecord{{
		UUID: "after-close", ItemID: 1, ItemName: "Test", State: "BUYING",
	}}, 1); err == nil {
		t.Fatal("UpsertOffers succeeded after Journal.Close; OfferStore did not borrow the Journal connection pool")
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

// TestUpsertOffersEmptyIsNoop pins UpsertOffers(nil) -> 0, no error.
func TestUpsertOffersEmptyIsNoop(t *testing.T) {
	store := newStore(t)
	n, err := store.UpsertOffers(nil, 100)
	if err != nil || n != 0 {
		t.Errorf("UpsertOffers(nil) = %d, err=%v, want 0, nil", n, err)
	}
}

// offer is a terse OfferRecord builder for the monotonicity table below:
// only uuid/state/qty_filled/price actually participate in the upsert's
// conflict resolution, so everything else is held constant.
func offer(uuid, state string, qtyFilled, price int64) OfferRecord {
	return OfferRecord{
		UUID: uuid, ItemID: 561, ItemName: "Nature rune", IsBuy: true,
		Price: price, QtyFilled: qtyFilled, QtyTotal: 100, State: state,
	}
}

// TestUpsertOffersIsMonotonic pins the guard that keeps a stale
// trades.json snapshot from reverting an offer the plugin already pushed:
// a conflicting row wins only when it is at least as advanced as the
// stored one, ordered by (still-open? 0 : 1, qty_filled).
//
// The regression this exists for is silent, not loud -- the stale row
// reverts a finished flip to "still buying", and the ledger heals itself
// at the plugin's next compaction -- so it is exactly the kind of bug that
// reads as flakiness rather than as breakage.
func TestUpsertOffersIsMonotonic(t *testing.T) {
	cases := []struct {
		name      string
		stored    OfferRecord
		incoming  OfferRecord
		wantState string
		wantQty   int64
		wantPrice int64
	}{
		{
			name:      "stale open snapshot cannot revert a pushed terminal offer",
			stored:    offer("u1", "BOUGHT", 100, 100),
			incoming:  offer("u1", "BUYING", 5, 100),
			wantState: "BOUGHT", wantQty: 100, wantPrice: 100,
		},
		{
			name:      "qty_filled never decreases within one state",
			stored:    offer("u1", "BUYING", 40, 100),
			incoming:  offer("u1", "BUYING", 5, 999),
			wantState: "BUYING", wantQty: 40, wantPrice: 100,
		},
		{
			name:      "a genuine fill still advances",
			stored:    offer("u1", "BUYING", 5, 100),
			incoming:  offer("u1", "BUYING", 40, 101),
			wantState: "BUYING", wantQty: 40, wantPrice: 101,
		},
		{
			name:      "open -> terminal applies even at equal qty_filled (a cancel)",
			stored:    offer("u1", "BUYING", 5, 100),
			incoming:  offer("u1", "CANCELLED_BUY", 5, 100),
			wantState: "CANCELLED_BUY", wantQty: 5, wantPrice: 100,
		},
		{
			name:      "same-progress re-observation still refreshes mutable columns",
			stored:    offer("u1", "BOUGHT", 100, 100),
			incoming:  offer("u1", "BOUGHT", 100, 999),
			wantState: "BOUGHT", wantQty: 100, wantPrice: 999,
		},
		{
			// A record with no "st" key at all flattens to state "",
			// which openStateSQL counts as open -- so it must not
			// outrank a terminal row either.
			name:      "a stateless record ranks as open, not terminal",
			stored:    offer("u1", "SOLD", 100, 100),
			incoming:  offer("u1", "", 100, 999),
			wantState: "SOLD", wantQty: 100, wantPrice: 100,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newStore(t)
			if _, err := store.UpsertOffers([]OfferRecord{tc.stored}, 1000); err != nil {
				t.Fatalf("seed upsert: %v", err)
			}
			// The return value counts records PROCESSED, so it stays at
			// 1 whether or not the row actually moved.
			n, err := store.UpsertOffers([]OfferRecord{tc.incoming}, 2000)
			if err != nil {
				t.Fatalf("conflicting upsert: %v", err)
			}
			if n != 1 {
				t.Errorf("UpsertOffers = %d, want 1 (records processed, not rows written)", n)
			}

			rows, err := store.AllOffers()
			if err != nil {
				t.Fatalf("AllOffers: %v", err)
			}
			if len(rows) != 1 {
				t.Fatalf("got %d rows, want exactly 1 (upsert must never duplicate a uuid)", len(rows))
			}
			got := rows[0]
			if got.State != tc.wantState || got.QtyFilled != tc.wantQty || got.Price != tc.wantPrice {
				t.Errorf("after upsert: state=%q qty_filled=%d price=%d, want state=%q qty_filled=%d price=%d",
					got.State, got.QtyFilled, got.Price, tc.wantState, tc.wantQty, tc.wantPrice)
			}
		})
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

// TestLastOfferPriceCountsStillOpenOffers pins the recency convention
// lastOfferPrice shares with AllOffers: a still-open buy (no
// completed_at_ms, only a posted_at_ms) is the operator's last buy price
// once it is the most recent thing they placed. Ordering by a bare
// completed_at_ms would sort it below every finished offer and hand the
// plugin's break-even highlight an older price.
func TestLastOfferPriceCountsStillOpenOffers(t *testing.T) {
	store := newStore(t)
	completed := int64(1000)
	posted := int64(5000)
	records := []OfferRecord{
		{UUID: "done", ItemID: 561, ItemName: "Nature rune", IsBuy: true,
			Price: 100, QtyFilled: 100, QtyTotal: 100, State: "BOUGHT",
			CompletedAtMs: &completed, PostedAtMs: &completed},
		// Placed later, still filling: no completion stamp yet.
		{UUID: "open", ItemID: 561, ItemName: "Nature rune", IsBuy: true,
			Price: 250, QtyFilled: 3, QtyTotal: 100, State: "BUYING",
			PostedAtMs: &posted},
	}
	if _, err := store.UpsertOffers(records, 1); err != nil {
		t.Fatalf("UpsertOffers: %v", err)
	}

	got, err := store.LastBuyPrice(561)
	if err != nil {
		t.Fatalf("LastBuyPrice: %v", err)
	}
	if got == nil || *got != 250 {
		t.Errorf("LastBuyPrice = %v, want 250 (the still-open offer posted at 5000, not the one completed at 1000)", got)
	}
}

func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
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

// TestSpentRoundTripsThroughUpsertAndAllOffers pins the nullable ge_offers.spent
// column end to end: a record with Spent set and one without both survive
// UpsertOffers -> AllOffers unchanged.
func TestSpentRoundTripsThroughUpsertAndAllOffers(t *testing.T) {
	store := newStore(t)
	spent := int64(800)
	records := []OfferRecord{
		{UUID: "u1", ItemID: 554, ItemName: "Fire rune", IsBuy: true, Price: 100, QtyFilled: 10, QtyTotal: 10, State: "BOUGHT", Spent: &spent},
		{UUID: "u2", ItemID: 554, ItemName: "Fire rune", IsBuy: true, Price: 100, QtyFilled: 10, QtyTotal: 10, State: "BOUGHT"},
	}
	if _, err := store.UpsertOffers(records, 1000); err != nil {
		t.Fatalf("UpsertOffers: %v", err)
	}
	all, err := store.AllOffers()
	if err != nil {
		t.Fatalf("AllOffers: %v", err)
	}
	byUUID := map[string]OfferRow{}
	for _, o := range all {
		byUUID[o.UUID] = o
	}
	if got := byUUID["u1"].Spent; got == nil || *got != 800 {
		t.Errorf("u1.Spent = %v, want 800", got)
	}
	if got := byUUID["u2"].Spent; got != nil {
		t.Errorf("u2.Spent = %v, want nil", *got)
	}
}
