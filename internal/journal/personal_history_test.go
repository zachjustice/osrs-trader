package journal

import (
	"context"
	"database/sql"
	"maps"
	"testing"
)

func (f *holdingsFixture) wantBoughtSince(sinceMs int64, want map[int64]int64) {
	f.t.Helper()
	history, err := portfolioOf(f.t, f.u).Offers().PersonalHistory(context.Background(), sinceMs)
	if err != nil {
		f.t.Fatalf("PersonalHistory: %v", err)
	}
	if !maps.Equal(history.BoughtSince, want) {
		f.t.Fatalf("PersonalHistory(%d).BoughtSince = %v, want %v", sinceMs, history.BoughtSince, want)
	}
}

func TestPersonalHistoryCountsFilledBuysFromTheirLastMove(t *testing.T) {
	f := newHoldingsFixture(t)
	f.offers(
		heldOffer{uuid: "old-buy", isBuy: true, filled: 4, state: "BOUGHT", postedAt: 100, completedAt: 900},
		heldOffer{uuid: "open-buy", isBuy: true, filled: 6, state: "BUYING", postedAt: 1500},
		heldOffer{uuid: "unfilled-buy", isBuy: true, state: "BUYING", postedAt: 2000},
		heldOffer{uuid: "sale", filled: 3, state: "SOLD", postedAt: 1000, completedAt: 2500},
		heldOffer{uuid: "ambiguous-buy", isBuy: true, filled: 5, state: "BUYING", postedAt: 2000, pairing: "ambiguous"},
	)
	// The completed buy moved at 900, after its posting.
	f.wantBoughtSince(500, map[int64]int64{561: 10})
	f.wantBoughtSince(1000, map[int64]int64{561: 6})
	// An earlier moment than the last read asked for still counts every buy
	// from it on.
	f.wantBoughtSince(0, map[int64]int64{561: 10})
	f.wantBoughtSince(1501, map[int64]int64{})
}

// A read is reused only while nothing about the Character's history has
// changed, however the change was made.
func TestPersonalHistoryFollowsEveryChangeToTheHistory(t *testing.T) {
	f := newHoldingsFixture(t)
	f.offers(heldOffer{uuid: "buy", isBuy: true, filled: 0, state: "BUYING", postedAt: 100})
	f.want(map[int64]int64{})

	// New evidence.
	f.observe("fill", "buy", 0, 200, 20, "fill_change", "")
	f.want(map[int64]int64{561: 20})
	f.wantBoughtSince(0, map[int64]int64{})

	// An Offer row changed without any new evidence.
	if _, err := f.j.db.Exec(`UPDATE ge_offers SET qty_filled = 30, state = 'BOUGHT', completed_at_ms = 300
		WHERE user_id = 'operator' AND uuid = 'buy'`); err != nil {
		t.Fatal(err)
	}
	f.want(map[int64]int64{561: 30})
	f.wantBoughtSince(0, map[int64]int64{561: 30})

	// Another process writing the same journal file.
	other, err := sql.Open("sqlite", f.j.JournalPath+"?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.Exec(`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
		qty_filled, qty_total, state, posted_at_ms, completed_at_ms, imported_at_ms)
		VALUES ('operator', 'operator-main', 'sale', 561, 'Nature rune', 0, 120, 12, 12, 'SOLD', 400, 500, 1)`); err != nil {
		t.Fatal(err)
	}
	f.want(map[int64]int64{561: 18})

	// A removed Offer takes its evidence with it.
	if _, err := f.j.db.Exec(`DELETE FROM ge_offer_observations WHERE user_id = 'operator' AND offer_uuid = 'buy'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.j.db.Exec(`DELETE FROM ge_offers WHERE user_id = 'operator' AND uuid = 'buy'`); err != nil {
		t.Fatal(err)
	}
	f.want(map[int64]int64{})
	f.wantBoughtSince(0, map[int64]int64{})
}

// Each Character's history is its own: a change to one never answers for,
// or goes unnoticed by, another.
func TestPersonalHistoryKeepsCharactersApart(t *testing.T) {
	f := newHoldingsFixture(t)
	other := holdingsFixtureFor(t, f.j, "other")
	f.offers(heldOffer{uuid: "buy", isBuy: true, filled: 7, state: "BOUGHT", postedAt: 100, completedAt: 200})
	other.want(map[int64]int64{})
	f.want(map[int64]int64{561: 7})
	other.offers(heldOffer{uuid: "buy", isBuy: true, filled: 2, state: "BOUGHT", postedAt: 100, completedAt: 200})
	f.want(map[int64]int64{561: 7})
	other.want(map[int64]int64{561: 2})
}
