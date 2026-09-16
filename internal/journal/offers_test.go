package journal

import "testing"

// TestOfferRepositoriesBindTheirAccount pins both parts of the repository
// construction contract: each accessor returns a fresh value, and every query
// carries the Account bound by ForUser rather than accepting one per call.
func TestOfferRepositoriesBindTheirAccount(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")

	aliceOffers := alice.Offers()
	if aliceOffers == alice.Offers() {
		t.Fatal("Offers returned the same repository twice; each call must return a fresh value")
	}
	aliceOverrides := alice.Overrides()
	if aliceOverrides == alice.Overrides() {
		t.Fatal("Overrides returned the same repository twice; each call must return a fresh value")
	}

	shared := Offer{
		OfferRecord: OfferRecord{
			UUID: "shared-offer", ItemID: 561, ItemName: "Nature rune",
			IsBuy: true, Price: 100, QtyFilled: 10, QtyTotal: 10, State: "BOUGHT",
		},
	}
	if _, err := aliceOffers.UpsertOffers([]OfferRecord{shared.OfferRecord}, 1); err != nil {
		t.Fatalf("alice UpsertOffers: %v", err)
	}
	bobsVersion := shared.OfferRecord
	bobsVersion.Price = 250
	if _, err := bob.Offers().UpsertOffers([]OfferRecord{bobsVersion}, 2); err != nil {
		t.Fatalf("bob UpsertOffers: %v", err)
	}

	aliceRows, err := aliceOffers.AllOffers()
	if err != nil {
		t.Fatalf("alice AllOffers: %v", err)
	}
	bobRows, err := bob.Offers().AllOffers()
	if err != nil {
		t.Fatalf("bob AllOffers: %v", err)
	}
	if len(aliceRows) != 1 || aliceRows[0].Price != 100 {
		t.Fatalf("alice sees %+v, want only her own 100gp offer", aliceRows)
	}
	if len(bobRows) != 1 || bobRows[0].Price != 250 {
		t.Fatalf("bob sees %+v, want only his own 250gp offer", bobRows)
	}

	notFlip := "not_flip"
	if err := aliceOverrides.SetOverride("shared-offer", &notFlip, 3); err != nil {
		t.Fatalf("alice SetOverride: %v", err)
	}
	bobOverrides, err := bob.Overrides().AllOverrides()
	if err != nil {
		t.Fatalf("bob AllOverrides: %v", err)
	}
	if len(bobOverrides) != 0 {
		t.Fatalf("bob sees alice's overrides: %+v", bobOverrides)
	}
}

func TestOffersQueriesAgainstSQLite(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "operator")
	repository := u.Offers()

	completedOld, completedNew, postedOpen := int64(1_000), int64(2_000), int64(3_000)
	records := []OfferRecord{
		{UUID: "buy-old", ItemID: 561, ItemName: "Nature rune", IsBuy: true,
			Price: 100, QtyFilled: 5, QtyTotal: 5, State: "BOUGHT", CompletedAtMs: &completedOld},
		{UUID: "sell", ItemID: 561, ItemName: "Nature rune", IsBuy: false,
			Price: 200, QtyFilled: 5, QtyTotal: 5, State: "SOLD", CompletedAtMs: &completedNew},
		{UUID: "buy-open", ItemID: 561, ItemName: "Nature rune", IsBuy: true,
			Price: 150, QtyFilled: 3, QtyTotal: 10, State: "BUYING", PostedAtMs: &postedOpen},
		{UUID: "old-window", ItemID: 561, ItemName: "Nature rune", IsBuy: true,
			Price: 90, QtyFilled: 99, QtyTotal: 99, State: "BOUGHT"},
	}
	if n, err := repository.UpsertOffers(records, 4_000); err != nil || n != len(records) {
		t.Fatalf("UpsertOffers = %d, %v; want %d, nil", n, err, len(records))
	}

	all, err := repository.AllOffers()
	if err != nil || len(all) != len(records) || all[0].UUID != "buy-open" {
		t.Fatalf("AllOffers = %+v, %v", all, err)
	}
	open, err := repository.OpenOffers()
	if err != nil || len(open) != 1 || open[0].UUID != "buy-open" {
		t.Fatalf("OpenOffers = %+v, %v; want buy-open", open, err)
	}
	exists, err := repository.OfferExists("sell")
	if err != nil || !exists {
		t.Fatalf("OfferExists(sell) = %v, %v; want true, nil", exists, err)
	}
	missing, err := repository.OfferExists("missing")
	if err != nil || missing {
		t.Fatalf("OfferExists(missing) = %v, %v; want false, nil", missing, err)
	}
	recent, err := repository.RecentBuyQtyByItem(500)
	if err != nil || recent[561] != 8 {
		t.Fatalf("RecentBuyQtyByItem = %+v, %v; want 8 recent units", recent, err)
	}
	buyPrice, err := repository.LastBuyPrice(561)
	if err != nil || buyPrice == nil || *buyPrice != 150 {
		t.Fatalf("LastBuyPrice = %v, %v; want 150", buyPrice, err)
	}
	sellPrice, err := repository.LastSellPrice(561)
	if err != nil || sellPrice == nil || *sellPrice != 200 {
		t.Fatalf("LastSellPrice = %v, %v; want 200", sellPrice, err)
	}

	if err := repository.MarkNotified("buy-open", 5_000); err != nil {
		t.Fatalf("MarkNotified: %v", err)
	}
	notified, err := repository.AlreadyNotified([]string{"buy-open", "sell"})
	if err != nil || !notified["buy-open"] || notified["sell"] {
		t.Fatalf("AlreadyNotified = %+v, %v; want only buy-open", notified, err)
	}
}

// TestNotificationStateIsPerPortfolio pins the dedup guard's owner.
//
// notified_fills answers "have I already told this operator their offer
// probably filled?", and the uuid it answers about comes from the plugin,
// which numbers offers per install -- so two Accounts holding the same uuid
// is ordinary, not a collision. Pooled, the first Account to be notified
// would silence the second: the other operator's own fill, on their own
// offer, would read as already handled and they would never hear about it.
// Nothing errors in that failure; a notification simply does not arrive.
func TestNotificationStateIsPerPortfolio(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")

	shared := OfferRecord{
		UUID: "slot-0", ItemID: 561, ItemName: "Nature rune", IsBuy: true,
		Price: 100, QtyFilled: 10, QtyTotal: 10, State: "BOUGHT",
	}
	for _, u := range []*UserJournal{alice, bob} {
		if _, err := u.Offers().UpsertOffers([]OfferRecord{shared}, 1_000); err != nil {
			t.Fatalf("UpsertOffers: %v", err)
		}
	}

	if err := alice.Offers().MarkNotified("slot-0", 2_000); err != nil {
		t.Fatalf("alice MarkNotified: %v", err)
	}

	bobState, err := bob.Offers().AlreadyNotified([]string{"slot-0"})
	if err != nil {
		t.Fatalf("bob AlreadyNotified: %v", err)
	}
	if bobState["slot-0"] {
		t.Error("alice's notification suppressed bob's: bob would never be told his own offer filled")
	}

	// And bob can record his own, on the same uuid, without colliding with
	// hers -- the flip side of the same boundary.
	if err := bob.Offers().MarkNotified("slot-0", 3_000); err != nil {
		t.Fatalf("bob MarkNotified on a uuid alice already notified: %v", err)
	}
	for name, u := range map[string]*UserJournal{"alice": alice, "bob": bob} {
		state, err := u.Offers().AlreadyNotified([]string{"slot-0"})
		if err != nil {
			t.Fatalf("%s AlreadyNotified: %v", name, err)
		}
		if !state["slot-0"] {
			t.Errorf("%s lost their own notification record", name)
		}
	}
}

// monotonicOffer is a terse OfferRecord builder for TestUpsertOffersIsMonotonic:
// only uuid/state/qty_filled/price actually participate in the upsert's
// conflict resolution, so everything else is held constant.
func monotonicOffer(uuid, state string, qtyFilled, price int64) OfferRecord {
	return OfferRecord{
		UUID: uuid, ItemID: 561, ItemName: "Nature rune", IsBuy: true,
		Price: price, QtyFilled: qtyFilled, QtyTotal: 100, State: state,
	}
}

// TestUpsertOffersIsMonotonic pins the guard that keeps a stale trades.json
// snapshot from reverting an offer the plugin already pushed: a conflicting
// row wins only when it is at least as advanced as the stored one, ordered
// by (still-open? 0 : 1, qty_filled).
//
// The regression this exists for is silent, not loud -- the stale row
// reverts a finished flip to "still buying", and the ledger heals itself at
// the plugin's next compaction -- so it is exactly the kind of bug that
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
			stored:    monotonicOffer("u1", "BOUGHT", 100, 100),
			incoming:  monotonicOffer("u1", "BUYING", 5, 100),
			wantState: "BOUGHT", wantQty: 100, wantPrice: 100,
		},
		{
			name:      "qty_filled never decreases within one state",
			stored:    monotonicOffer("u1", "BUYING", 40, 100),
			incoming:  monotonicOffer("u1", "BUYING", 5, 999),
			wantState: "BUYING", wantQty: 40, wantPrice: 100,
		},
		{
			name:      "a genuine fill still advances",
			stored:    monotonicOffer("u1", "BUYING", 5, 100),
			incoming:  monotonicOffer("u1", "BUYING", 40, 101),
			wantState: "BUYING", wantQty: 40, wantPrice: 101,
		},
		{
			name:      "open -> terminal applies even at equal qty_filled (a cancel)",
			stored:    monotonicOffer("u1", "BUYING", 5, 100),
			incoming:  monotonicOffer("u1", "CANCELLED_BUY", 5, 100),
			wantState: "CANCELLED_BUY", wantQty: 5, wantPrice: 100,
		},
		{
			name:      "same-progress re-observation still refreshes mutable columns",
			stored:    monotonicOffer("u1", "BOUGHT", 100, 100),
			incoming:  monotonicOffer("u1", "BOUGHT", 100, 999),
			wantState: "BOUGHT", wantQty: 100, wantPrice: 999,
		},
		{
			// A record with no "st" key at all flattens to state "", which
			// openStateSQL counts as open -- so it must not outrank a
			// terminal row either.
			name:      "a stateless record ranks as open, not terminal",
			stored:    monotonicOffer("u1", "SOLD", 100, 100),
			incoming:  monotonicOffer("u1", "", 100, 999),
			wantState: "SOLD", wantQty: 100, wantPrice: 100,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j := newTestJournal(t)
			u := newTestAccount(t, j, "operator")
			repository := u.Offers()

			if _, err := repository.UpsertOffers([]OfferRecord{tc.stored}, 1000); err != nil {
				t.Fatalf("seed upsert: %v", err)
			}
			// The return value counts records PROCESSED, so it stays at 1
			// whether or not the row actually moved.
			n, err := repository.UpsertOffers([]OfferRecord{tc.incoming}, 2000)
			if err != nil {
				t.Fatalf("conflicting upsert: %v", err)
			}
			if n != 1 {
				t.Errorf("UpsertOffers = %d, want 1 (records processed, not rows written)", n)
			}

			rows, err := repository.AllOffers()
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
