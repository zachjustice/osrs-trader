package datasummary

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/store"
)

const (
	ownerID = auth.UserID("11111111-1111-4111-8111-111111111111")
	otherID = auth.UserID("22222222-2222-4222-8222-222222222222")
	base    = int64(1_700_001_600)
)

func ptr[T any](v T) *T { return &v }

// seedMarket collects base+0..base+11 buckets except 3, 4 and 8. Item 1 has a
// row at every collected bucket: its bid is usable at each, its ask lacks a
// price at bucket 1 and volume at bucket 2. Item 2 has rows only at buckets 0
// and 11, with a usable ask at 11 alone.
func seedMarket(t *testing.T, path string) {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for i := int64(0); i < 12; i++ {
		if i == 3 || i == 4 || i == 8 {
			continue
		}
		rows := map[int64]store.Row{1: {AvgLowPrice: ptr(int64(90)), LowPriceVolume: 4, AvgHighPrice: ptr(int64(100)), HighPriceVolume: 2}}
		switch i {
		case 1:
			rows[1] = store.Row{AvgLowPrice: ptr(int64(90)), LowPriceVolume: 4, HighPriceVolume: 0}
		case 2:
			rows[1] = store.Row{AvgLowPrice: ptr(int64(90)), LowPriceVolume: 4, AvgHighPrice: ptr(int64(100)), HighPriceVolume: 0}
		case 0:
			rows[2] = store.Row{LowPriceVolume: 0}
		case 11:
			rows[2] = store.Row{AvgLowPrice: ptr(int64(5)), LowPriceVolume: 0, AvgHighPrice: ptr(int64(6)), HighPriceVolume: 1}
		}
		if _, err := st.InsertWindow(base+i*store.BucketSeconds, rows); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSummarizeMarketReportsPeriodGapsAndSideAvailability(t *testing.T) {
	path := filepath.Join(t.TempDir(), "market.db")
	seedMarket(t, path)
	st, err := store.OpenExistingReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	got, err := SummarizeMarket(st)
	if err != nil {
		t.Fatal(err)
	}
	if got.FirstTS == nil || *got.FirstTS != base || *got.LastTS != base+11*300 || got.Expected != 12 || got.Collected != 9 {
		t.Fatalf("period = %v..%v expected=%d collected=%d, want 12 buckets from %d with 9 collected",
			got.FirstTS, got.LastTS, got.Expected, got.Collected, base)
	}
	wantGaps := []Gap{{FromTS: base + 900, ToTS: base + 1200, Missing: 2}, {FromTS: base + 2400, ToTS: base + 2400, Missing: 1}}
	if !reflect.DeepEqual(got.Gaps, wantGaps) {
		t.Errorf("gaps = %+v, want %+v", got.Gaps, wantGaps)
	}
	wantItems := []ItemSide{
		{ItemID: 1, Side: SideBid, Rows: 9, Usable: 9, Share: 9.0 / 12},
		{ItemID: 1, Side: SideAsk, Rows: 9, Usable: 7, Share: 7.0 / 12},
		{ItemID: 2, Side: SideBid, Rows: 2, Usable: 0, Share: 0},
		{ItemID: 2, Side: SideAsk, Rows: 2, Usable: 1, Share: 1.0 / 12},
	}
	if !reflect.DeepEqual(got.Items, wantItems) {
		t.Errorf("items = %+v, want %+v", got.Items, wantItems)
	}
}

func TestSummarizeMarketEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "market.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	ro, err := store.OpenExistingReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	got, err := SummarizeMarket(ro)
	if err != nil {
		t.Fatal(err)
	}
	if got.FirstTS != nil || got.Expected != 0 || len(got.Gaps) != 0 || len(got.Items) != 0 {
		t.Errorf("empty market = %+v", got)
	}
}

func TestOpenExistingReadOnlyCreatesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "market.db")
	if _, err := store.OpenExistingReadOnly(path); err == nil {
		t.Fatal("opened a market.db that does not exist")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("read-only open created %s: %v", path, err)
	}
	seedMarket(t, path)
	before, err := Checksums("market", path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenExistingReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SummarizeMarket(st); err != nil {
		t.Fatal(err)
	}
	st.Close()
	for _, sidecar := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + sidecar); !os.IsNotExist(err) {
			t.Errorf("read-only summary created %s%s: %v", path, sidecar, err)
		}
	}
	if after, _ := Checksums("market", path); !reflect.DeepEqual(before, after) {
		t.Errorf("checksums after summary = %+v, want %+v", after, before)
	}
}

func TestChecksumsAreStableAndFollowContent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "market.db")
	if err := os.WriteFile(path, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := Checksums("market", path)
	if err != nil {
		t.Fatal(err)
	}
	// sha256("abc")
	if len(first) != 1 || first[0].Bytes != 3 || first[0].SHA256 != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("checksums = %+v", first)
	}
	again, _ := Checksums("market", path)
	if !reflect.DeepEqual(first, again) {
		t.Errorf("rerun checksums = %+v, want %+v", again, first)
	}
	if err := os.WriteFile(path, []byte("abd"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, _ := Checksums("market", path)
	if changed[0].SHA256 == first[0].SHA256 {
		t.Error("changing the file kept its checksum")
	}
	if err := os.WriteFile(path+"-wal", []byte("w"), 0o600); err != nil {
		t.Fatal(err)
	}
	withWAL, _ := Checksums("market", path)
	if len(withWAL) != 2 || withWAL[1].Role != "market-wal" || withWAL[1].Path != path+"-wal" {
		t.Errorf("checksums with WAL = %+v, want the WAL listed", withWAL)
	}
}

func exec(t *testing.T, path, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func seedAccount(t *testing.T, path string, id auth.UserID, characters ...string) {
	t.Helper()
	exec(t, path, `INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, 'Owner', 'active', 'user', 1, 1)`, string(id), string(id)+"@example.com", string(id)+"@example.com")
	for i, c := range characters {
		exec(t, path, `INSERT INTO characters (character_id, user_id, account_hash, display_name, membership, linked_at_ms)
			VALUES (?, ?, ?, 'Fixture', 'unknown', 1)`, c, string(id), int64(i+1)+int64(len(string(id))*10))
	}
}

// seedOffer writes a ge_offers row as stored: posted and adopted Offers
// arrive only through authenticated Plugin uploads.
func seedOffer(t *testing.T, path string, owner auth.UserID, character, uuid, origin string, isBuy bool, filled int64, atMin int64) {
	t.Helper()
	var firstState, firstQty any
	if origin == "adopted" {
		firstState, firstQty = "BUYING", 0
	}
	state := "SOLD"
	if isBuy {
		state = "BOUGHT"
	}
	at := base*1000 + atMin*60_000
	exec(t, path, `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price, qty_filled,
		qty_total, state, completed_at_ms, posted_at_ms, imported_at_ms, origin, first_state, first_qty_filled)
		VALUES (?, ?, ?, 501, 'Item', ?, 100, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(owner), character, uuid, isBuy, filled, filled, state, at+60_000, at, at, origin, firstState, firstQty)
}

func portfolio(t *testing.T, j *journal.Journal, owner auth.UserID, character string) *journal.Portfolio {
	t.Helper()
	pf, err := j.PortfolioFor(context.Background(), journal.PortfolioOwner{UserID: owner, CharacterID: character})
	if err != nil {
		t.Fatal(err)
	}
	return pf
}

func record(t *testing.T, pf *journal.Portfolio, createdAtMs int64, snapshot *int64, semantics int64, items ...int64) int64 {
	t.Helper()
	var sugs []journal.Suggestion
	for _, item := range items {
		sugs = append(sugs, journal.Suggestion{ItemID: item, Name: "Item", BuyPrice: 100, SellPrice: 120, Qty: 10, HorizonHours: 2})
	}
	id, err := pf.RecordRecommendation(journal.RecommendationRecord{CreatedAtMs: createdAtMs, ScoreGeneratedAtMs: snapshot,
		Source: "recommendation", Semantics: semantics, Config: map[string]any{"horizon_hours": 2}}, sugs)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func decide(t *testing.T, pf *journal.Portfolio, rec, item int64, action, id string, offer *string) {
	t.Helper()
	if err := pf.InsertDecision(journal.Decision{DecidedAtMs: base * 1000, RecommendationID: rec, ItemID: item, Action: action,
		Buy: 100, Sell: 120, Qty: 10, OfferUUID: offer, DecisionID: ptr(id)}); err != nil {
		t.Fatal(err)
	}
}

// seedJournal gives ownerID two Characters. On "main": three served polls of
// one Market snapshot saving item 501 and 502 each (6 Quotes, 2 Exposures),
// one CLI Recommendation of 501 (1 Quote, its own Exposure), an accept linking
// the posted buy, a skip and an accept on the CLI one; a posted buy, an
// adopted buy, an imported sell and an imported buy, matching into two lots.
// On "alt": one served Recommendation of 501 at another snapshot and one
// imported buy. otherID holds overlapping uuids and decision ids that a read
// dropping the owner would count.
func seedJournal(t *testing.T, path string) {
	t.Helper()
	j, err := journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	seedAccount(t, path, ownerID, "main", "alt")
	seedAccount(t, path, otherID, "other")

	seedOffer(t, path, ownerID, "main", "buy-posted", "posted", true, 10, 0)
	seedOffer(t, path, ownerID, "main", "buy-adopted", "adopted", true, 10, 1)
	seedOffer(t, path, ownerID, "main", "sell-imported", "imported", false, 20, 10)
	seedOffer(t, path, ownerID, "main", "buy-imported", "imported", true, 5, 20)
	seedOffer(t, path, ownerID, "alt", "alt-buy", "imported", true, 5, 0)
	seedOffer(t, path, otherID, "other", "buy-posted", "posted", true, 10, 0)
	seedOffer(t, path, otherID, "other", "sell-imported", "imported", false, 10, 10)

	main := portfolio(t, j, ownerID, "main")
	snapshot := base*1000 - 60_000
	var served []int64
	for i := int64(1); i <= 3; i++ {
		served = append(served, record(t, main, snapshot+i*5_000, &snapshot, journal.SemanticsServedRecommendation, 501, 502))
	}
	cli := record(t, main, snapshot, nil, 11, 501)
	decide(t, main, served[0], 501, "accept", "d-1", ptr("buy-posted"))
	decide(t, main, served[2], 502, "skip", "d-2", nil)
	decide(t, main, cli, 501, "accept", "d-3", nil)

	alt := portfolio(t, j, ownerID, "alt")
	other := snapshot + 300_000
	record(t, alt, other, &other, journal.SemanticsServedRecommendation, 501)

	o := portfolio(t, j, otherID, "other")
	oRec := record(t, o, snapshot, &snapshot, journal.SemanticsServedRecommendation, 501, 502, 503)
	decide(t, o, oRec, 501, "accept", "d-1", ptr("buy-posted"))
}

func ctx(semantics int64, tier int) Context { return linked(semantics, tier) }

func TestSummarizeJournalCountsEveryRecordBySplit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	seedJournal(t, path)
	j, u, err := journal.OpenForUserReadOnly(path, "--user", string(ownerID))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()

	got, err := SummarizeJournal(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	if got.UserID != string(ownerID) || !reflect.DeepEqual(got.Characters, []string{"alt", "main"}) {
		t.Errorf("owner = %s characters = %v", got.UserID, got.Characters)
	}
	served := journal.SemanticsServedRecommendation
	wantQuotes := Counts[ContextCount]{Total: 8, Split: []ContextCount{{ctx(11, 240), 1}, {ctx(served, 240), 7}}}
	if !reflect.DeepEqual(got.Quotes, wantQuotes) {
		t.Errorf("quotes = %+v, want %+v", got.Quotes, wantQuotes)
	}
	// Three polls of one snapshot are one Exposure per item; alt's other
	// snapshot is its own.
	wantExposures := Counts[ContextCount]{Total: 4, Split: []ContextCount{{ctx(11, 240), 1}, {ctx(served, 240), 3}}}
	if !reflect.DeepEqual(got.Exposures, wantExposures) {
		t.Errorf("exposures = %+v, want %+v", got.Exposures, wantExposures)
	}
	wantDecisions := Counts[DecisionCount]{Total: 3, Split: []DecisionCount{
		{ctx(11, 240), "accept", 1}, {ctx(served, 240), "accept", 1}, {ctx(served, 240), "skip", 1}}}
	if !reflect.DeepEqual(got.Decisions, wantDecisions) {
		t.Errorf("decisions = %+v, want %+v", got.Decisions, wantDecisions)
	}
	wantOffers := Counts[OfferCount]{Total: 5, Split: []OfferCount{
		{"posted", ctx(served, 240), 1}, {"adopted", Context{}, 1}, {"imported", Context{}, 3}}}
	if !reflect.DeepEqual(got.Offers, wantOffers) {
		t.Errorf("offers = %+v, want %+v", got.Offers, wantOffers)
	}
	// FIFO within main: the sell's 20 units take the posted then the adopted
	// buy. The later imported buys stay unmatched.
	wantLots := Counts[LotCount]{Total: 2, Split: []LotCount{
		{"posted", "imported", ctx(served, 240), 1}, {"adopted", "imported", Context{}, 1}}}
	if !reflect.DeepEqual(got.MatchedLots, wantLots) {
		t.Errorf("matched lots = %+v, want %+v", got.MatchedLots, wantLots)
	}
}

func TestSummarizeJournalLeavesTheFileUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	seedJournal(t, path)
	before, err := Checksums("journal", path)
	if err != nil {
		t.Fatal(err)
	}
	j, u, err := journal.OpenForUserReadOnly(path, "--user", string(ownerID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SummarizeJournal(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	j.Close()
	after, _ := Checksums("journal", path)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("checksums after summary = %+v, want %+v", after, before)
	}
}
