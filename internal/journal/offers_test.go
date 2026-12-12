package journal

import (
	"strings"
	"testing"
)

// TestOfferRepositoriesBindTheirAccount pins both parts of the repository
// construction contract: each accessor returns a fresh value, and every query
// carries the Account bound by ForUser rather than accepting one per call.
func TestOfferRepositoriesBindTheirAccount(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")

	aliceOffers := portfolioOf(t, alice).Offers()
	if aliceOffers == portfolioOf(t, alice).Offers() {
		t.Fatal("Offers returned the same repository twice; each call must return a fresh value")
	}
	aliceOverrides := portfolioOf(t, alice).Overrides()
	if aliceOverrides == portfolioOf(t, alice).Overrides() {
		t.Fatal("Overrides returned the same repository twice; each call must return a fresh value")
	}

	shared := Offer{
		OfferRecord: OfferRecord{
			UUID: "shared-offer", ItemID: 561, ItemName: "Nature rune",
			IsBuy: true, Price: 100, QtyFilled: 10, QtyTotal: 10, State: "BOUGHT",
		},
	}
	if err := aliceOffers.seedOffers([]OfferRecord{shared.OfferRecord}, 1); err != nil {
		t.Fatalf("alice seedOffers: %v", err)
	}
	bobsVersion := shared.OfferRecord
	bobsVersion.Price = 250
	if err := portfolioOf(t, bob).Offers().seedOffers([]OfferRecord{bobsVersion}, 2); err != nil {
		t.Fatalf("bob seedOffers: %v", err)
	}

	aliceRows, err := aliceOffers.AllOffers()
	if err != nil {
		t.Fatalf("alice AllOffers: %v", err)
	}
	bobRows, err := portfolioOf(t, bob).Offers().AllOffers()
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
	bobOverrides, err := portfolioOf(t, bob).Overrides().AllOverrides()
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
	repository := portfolioOf(t, u).Offers()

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
	if err := repository.seedOffers(records, 4_000); err != nil {
		t.Fatalf("seedOffers: %v", err)
	}

	all, err := repository.AllOffers()
	if err != nil || len(all) != len(records) || all[0].UUID != "buy-open" {
		t.Fatalf("AllOffers = %+v, %v", all, err)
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
		if err := portfolioOf(t, u).Offers().seedOffers([]OfferRecord{shared}, 1_000); err != nil {
			t.Fatalf("seedOffers: %v", err)
		}
	}

	if err := portfolioOf(t, alice).Offers().MarkNotified("slot-0", 2_000); err != nil {
		t.Fatalf("alice MarkNotified: %v", err)
	}

	bobState, err := portfolioOf(t, bob).Offers().AlreadyNotified([]string{"slot-0"})
	if err != nil {
		t.Fatalf("bob AlreadyNotified: %v", err)
	}
	if bobState["slot-0"] {
		t.Error("alice's notification suppressed bob's: bob would never be told his own offer filled")
	}

	// And bob can record his own, on the same uuid, without colliding with
	// hers -- the flip side of the same boundary.
	if err := portfolioOf(t, bob).Offers().MarkNotified("slot-0", 3_000); err != nil {
		t.Fatalf("bob MarkNotified on a uuid alice already notified: %v", err)
	}
	for name, u := range map[string]*UserJournal{"alice": alice, "bob": bob} {
		state, err := portfolioOf(t, u).Offers().AlreadyNotified([]string{"slot-0"})
		if err != nil {
			t.Fatalf("%s AlreadyNotified: %v", name, err)
		}
		if !state["slot-0"] {
			t.Errorf("%s lost their own notification record", name)
		}
	}
}

// monotonicOffer is a terse OfferRecord builder for TestImportedUpsertIsMonotonic:
// only uuid/state/qty_filled/price actually participate in the upsert's
// conflict resolution, so everything else is held constant.
func monotonicOffer(uuid, state string, qtyFilled, price int64) OfferRecord {
	return OfferRecord{
		UUID: uuid, ItemID: 561, ItemName: "Nature rune", IsBuy: true,
		Price: price, QtyFilled: qtyFilled, QtyTotal: 100, State: state,
	}
}

// TestImportedUpsertIsMonotonic pins the guard that keeps a stale trades.json
// snapshot from reverting an offer the plugin already pushed: a conflicting
// row wins only when it is at least as advanced as the stored one, ordered
// by (still-open? 0 : 1, qty_filled).
//
// The regression this exists for is silent, not loud -- the stale row
// reverts a finished flip to "still buying", and the ledger heals itself at
// the plugin's next compaction -- so it is exactly the kind of bug that
// reads as flakiness rather than as breakage.
func TestImportedUpsertIsMonotonic(t *testing.T) {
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
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j := newTestJournal(t)
			u := newTestAccount(t, j, "operator")
			repository := portfolioOf(t, u).Offers()

			if err := repository.seedOffers([]OfferRecord{tc.stored}, 1000); err != nil {
				t.Fatalf("seed upsert: %v", err)
			}
			if err := repository.seedOffers([]OfferRecord{tc.incoming}, 2000); err != nil {
				t.Fatalf("conflicting upsert: %v", err)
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

// TestImportedUpsertValidatesEveryRecord pins that the null-device upsert
// behind UpsertObservationBatch writes nothing unless every Parent passes
// ValidateParent: a record with no state, an unknown one, or a fill beyond its
// total refuses the whole batch.
func TestImportedUpsertValidatesEveryRecord(t *testing.T) {
	for name, bad := range map[string]OfferRecord{
		"empty state":        monotonicOffer("bad", "", 0, 100),
		"unknown state":      monotonicOffer("bad", "COMPLETED", 100, 100),
		"state against side": monotonicOffer("bad", "SOLD", 100, 100),
		"filled above total": monotonicOffer("bad", "BUYING", 101, 100),
	} {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			repository := portfolioOf(t, newTestAccount(t, j, "operator")).Offers()
			good := monotonicOffer("good", "BUYING", 5, 100)
			if _, err := repository.UpsertObservationBatch([]OfferRecord{good, bad}, nil, 1000); err == nil {
				t.Fatal("UpsertObservationBatch accepted an invalid Parent")
			}
			if rows, err := repository.AllOffers(); err != nil || len(rows) != 0 {
				t.Fatalf("AllOffers = %+v, %v; want nothing written", rows, err)
			}
		})
	}
}

// TestImportedUpsertNeverClearsDeparted pins departed as a one-way flag: an
// Offer stored departed with an open state (what a slot found empty writes)
// stays departed when a later open record advances it, while a terminal
// upsert still sets departed on an open, non-departed Offer.
func TestImportedUpsertNeverClearsDeparted(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "operator")
	repository := portfolioOf(t, u).Offers()

	if _, err := j.db.Exec(`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
		qty_filled, qty_total, state, posted_at_ms, imported_at_ms, origin, departed, pairing)
		VALUES ('operator', 'operator-main', 'gone', 561, 'Nature rune', 1, 100, 2, 100, 'BUYING', 1000, 1, 'imported', 1, 'none')`); err != nil {
		t.Fatalf("seed departed open offer: %v", err)
	}
	if err := repository.seedOffers([]OfferRecord{
		monotonicOffer("gone", "BUYING", 5, 100),
		monotonicOffer("live", "BUYING", 5, 100),
	}, 2000); err != nil {
		t.Fatalf("open upsert: %v", err)
	}
	if err := repository.seedOffers([]OfferRecord{monotonicOffer("live", "BOUGHT", 100, 100)}, 3000); err != nil {
		t.Fatalf("terminal upsert: %v", err)
	}

	rows, err := repository.AllOffers()
	if err != nil {
		t.Fatalf("AllOffers: %v", err)
	}
	got := map[string]Offer{}
	for _, o := range rows {
		got[o.UUID] = o
	}
	if g := got["gone"]; g.QtyFilled != 5 || !g.Departed {
		t.Errorf("gone: qty_filled=%d departed=%v, want 5 and true", g.QtyFilled, g.Departed)
	}
	if g := got["live"]; g.State != "BOUGHT" || !g.Departed {
		t.Errorf("live: state=%q departed=%v, want BOUGHT and true", g.State, g.Departed)
	}
}

// TestDerivedReadsExcludeDuplicateOffersAndUnresolvedObservations pins, at
// the repository layer, that every reader of
// "the current, counted state of a Portfolio" sees only pairing='none'
// Offers, every observation read sees only resolved rows of those Offers, and
// the monotonic-progress history UpsertObservationBatch validates against
// skips unresolved rows while still reserving their offer_seq. Each side gets a counted Offer A, a later, differently
// priced 'paired' duplicate B of A, and a still-open 'ambiguous' Offer C, so
// dropping any one filter changes a result below.
func TestDerivedReadsExcludeDuplicateOffersAndUnresolvedObservations(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "operator")
	repository := portfolioOf(t, u).Offers()

	const itemID = 561
	sides := []struct {
		name                     string
		isBuy                    int
		openState, terminalState string
		priceA, priceB, priceC   int64
	}{
		{"buy", 1, "BUYING", "BOUGHT", 100, 120, 130},
		{"sell", 0, "SELLING", "SOLD", 200, 220, 230},
	}
	for _, side := range sides {
		a, b, c := side.name+"-a", side.name+"-b", side.name+"-c"
		if _, err := j.db.Exec(`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, posted_at_ms, completed_at_ms, imported_at_ms, pairing, duplicate_of)
			VALUES
			('operator', 'operator-main', ?, ?, 'Nature rune', ?, ?, 5, 10, ?, 1000, NULL, 1, 'none', NULL),
			('operator', 'operator-main', ?, ?, 'Nature rune', ?, ?, 7, 10, ?, 1100, 3000, 1, 'paired', ?),
			('operator', 'operator-main', ?, ?, 'Nature rune', ?, ?, 3, 10, ?, 2000, NULL, 1, 'ambiguous', NULL)`,
			a, itemID, side.isBuy, side.priceA, side.openState,
			b, itemID, side.isBuy, side.priceB, side.terminalState, a,
			c, itemID, side.isBuy, side.priceC, side.openState,
		); err != nil {
			t.Fatalf("seed %s offers: %v", side.name, err)
		}
	}

	t.Run("offer readers", func(t *testing.T) {
		all, err := repository.AllOffers()
		if err != nil {
			t.Fatalf("AllOffers: %v", err)
		}
		for name, offers := range map[string][]Offer{"AllOffers": all} {
			got := map[string]bool{}
			for _, o := range offers {
				got[o.UUID] = true
			}
			if len(offers) != 2 || !got["buy-a"] || !got["sell-a"] {
				t.Errorf("%s = %v, want exactly buy-a and sell-a (no paired or ambiguous Offer)", name, got)
			}
		}

		recent, err := repository.RecentBuyQtyByItem(0)
		if err != nil {
			t.Fatalf("RecentBuyQtyByItem: %v", err)
		}
		if len(recent) != 1 || recent[itemID] != 5 {
			t.Errorf("RecentBuyQtyByItem = %v, want only buy-a's 5 units for item %d", recent, itemID)
		}

		for _, tc := range []struct {
			name string
			read func(int64) (*int64, error)
			want int64
		}{
			{"LastBuyPrice", repository.LastBuyPrice, sides[0].priceA},
			{"LastSellPrice", repository.LastSellPrice, sides[1].priceA},
		} {
			price, err := tc.read(itemID)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if price == nil || *price != tc.want {
				t.Errorf("%s = %v, want %d (Offer A's price, not a later duplicate's)", tc.name, price, tc.want)
			}
		}
	})

	t.Run("observation readers", func(t *testing.T) {
		if _, err := j.db.Exec(`INSERT INTO ge_offer_observations
			(user_id, character_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind,
			 unresolved_reason, received_at_ms)
			VALUES
			('operator', 'operator-main', 'resolved', 'buy-a', 0, 1000, 2, 'BUYING', 'fill_change', NULL, 1001),
			('operator', 'operator-main', 'unresolved', 'buy-a', 1, 3000, 8, 'BUYING', 'fill_change', 'identity_mismatch', 3001),
			('operator', 'operator-main', 'of-paired', 'buy-b', 0, 1100, 7, 'BOUGHT', 'terminal', NULL, 1101),
			('operator', 'operator-main', 'of-ambiguous', 'buy-c', 0, 2000, 3, 'BUYING', 'fill_change', NULL, 2001)`,
		); err != nil {
			t.Fatalf("seed observations: %v", err)
		}

		forOffer, err := repository.ObservationsForOffer("buy-a")
		if err != nil {
			t.Fatalf("ObservationsForOffer: %v", err)
		}
		if len(forOffer) != 1 || forOffer[0].EventID != "resolved" {
			t.Errorf("ObservationsForOffer = %+v, want only the resolved observation", forOffer)
		}
		for _, duplicate := range []string{"buy-b", "buy-c"} {
			if got, err := repository.ObservationsForOffer(duplicate); err != nil || len(got) != 0 {
				t.Errorf("ObservationsForOffer(%s) = %+v, %v; want none from a duplicate Offer", duplicate, got, err)
			}
		}
		grouped, err := repository.AllObservationsByOffer()
		if err != nil {
			t.Fatalf("AllObservationsByOffer: %v", err)
		}
		if len(grouped) != 1 || len(grouped["buy-a"]) != 1 || grouped["buy-a"][0].EventID != "resolved" {
			t.Errorf("AllObservationsByOffer = %+v, want only buy-a's resolved observation (no duplicate Offer's)", grouped)
		}

		// Against the resolved history alone (seq 0: qty 2 at 1000), seq 2's
		// qty 5 at 2000 is monotonic progress. Were the unresolved seq 1
		// (qty 8 at 3000) part of the history, it would be rejected for
		// moving qty_filled and observed_at_ms backwards.
		next := ObservationRecord{EventID: "next", OfferUUID: "buy-a", OfferSeq: 2, ObservedAtMs: 2000,
			QtyFilled: 5, State: "BUYING", Kind: "fill_change"}
		result, err := repository.UpsertObservationBatch(nil, []ObservationRecord{next}, 4000)
		if err != nil {
			t.Fatalf("UpsertObservationBatch: %v", err)
		}
		if len(result.RejectedEvents) != 0 || len(result.AcknowledgedEventIDs) != 1 {
			t.Fatalf("UpsertObservationBatch = %+v, want next acknowledged against resolved history only", result)
		}

		// Seq 1 is held by the unresolved row; a null-device unique index
		// still covers it, so it must be rejected, not fail the batch.
		clash := ObservationRecord{EventID: "clash", OfferUUID: "buy-a", OfferSeq: 1, ObservedAtMs: 1500,
			QtyFilled: 3, State: "BUYING", Kind: "fill_change"}
		result, err = repository.UpsertObservationBatch(nil, []ObservationRecord{clash}, 5000)
		if err != nil {
			t.Fatalf("UpsertObservationBatch at unresolved seq: %v", err)
		}
		if len(result.AcknowledgedEventIDs) != 0 || len(result.RejectedEvents) != 1 ||
			result.RejectedEvents[0].EventID != "clash" ||
			!strings.Contains(result.RejectedEvents[0].Reason, `already belongs to event_id "unresolved"`) {
			t.Fatalf("UpsertObservationBatch = %+v, want clash rejected as belonging to the unresolved event", result)
		}
	})
}

// TestReadersTolerateDepartedObservations pins that a 'departed' row -- the
// one kind the schema lets carry NULL cumulative fields -- neither breaks a
// reader's scan nor leaks into derived results, and that it reserves its
// offer_seq without acting as a progress neighbour. The rows are seeded raw
// so the test reads them without the upload path.
func TestReadersTolerateDepartedObservations(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "operator")
	repository := portfolioOf(t, u).Offers()
	seedOffer(t, j, "operator", "offer-a")

	// seq 1 departs with no cumulative fields; seq 3 departs carrying a
	// qty_filled (1) and time (1200) that would reject seq 2 below were it
	// treated as seq 2's later progress neighbour.
	if _, err := j.db.Exec(`INSERT INTO ge_offer_observations
		(user_id, character_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, received_at_ms)
		VALUES
		('operator', 'operator-main', 'filled', 'offer-a', 0, 1000, 2, NULL, 'BUYING', 'fill_change', 1001),
		('operator', 'operator-main', 'left-bare', 'offer-a', 1, 1100, NULL, NULL, 'EMPTY', 'departed', 1101),
		('operator', 'operator-main', 'left-with-fill', 'offer-a', 3, 1200, 1, NULL, 'EMPTY', 'departed', 1201)`,
	); err != nil {
		t.Fatalf("seed observations: %v", err)
	}

	forOffer, err := repository.ObservationsForOffer("offer-a")
	if err != nil {
		t.Fatalf("ObservationsForOffer: %v", err)
	}
	if len(forOffer) != 1 || forOffer[0].EventID != "filled" {
		t.Errorf("ObservationsForOffer = %+v, want only the fill_change observation", forOffer)
	}
	grouped, err := repository.AllObservationsByOffer()
	if err != nil {
		t.Fatalf("AllObservationsByOffer: %v", err)
	}
	if len(grouped["offer-a"]) != 1 || grouped["offer-a"][0].EventID != "filled" {
		t.Errorf("AllObservationsByOffer = %+v, want only the fill_change observation", grouped)
	}

	next := ObservationRecord{EventID: "next", OfferUUID: "offer-a", OfferSeq: 2, ObservedAtMs: 2000,
		QtyFilled: 5, State: "BUYING", Kind: "fill_change"}
	clash := ObservationRecord{EventID: "clash", OfferUUID: "offer-a", OfferSeq: 1, ObservedAtMs: 1050,
		QtyFilled: 3, State: "BUYING", Kind: "fill_change"}
	result, err := repository.UpsertObservationBatch(nil, []ObservationRecord{next, clash}, 3000)
	if err != nil {
		t.Fatalf("UpsertObservationBatch: %v", err)
	}
	if len(result.AcknowledgedEventIDs) != 1 || result.AcknowledgedEventIDs[0] != "next" {
		t.Errorf("acknowledged = %v, want only next (judged against seq 0 alone)", result.AcknowledgedEventIDs)
	}
	if len(result.RejectedEvents) != 1 || result.RejectedEvents[0].EventID != "clash" ||
		!strings.Contains(result.RejectedEvents[0].Reason, `already belongs to event_id "left-bare"`) {
		t.Errorf("rejected = %+v, want clash rejected for reusing the departed row's seq", result.RejectedEvents)
	}
}

// TestOfferWritesRefuseUnknownStateAndOverfill pins the schema's own guard
// under every Offer write: ValidateParent runs first in Go, but a write that
// skipped it must still fail rather than store a state the merge cannot rank
// or a fill beyond the Offer's total.
func TestOfferWritesRefuseUnknownStateAndOverfill(t *testing.T) {
	j := newTestJournal(t)
	portfolioOf(t, newTestAccount(t, j, "operator"))
	insert := func(uuid, state string, filled, total int64) error {
		_, err := j.db.Exec(`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms)
			VALUES ('operator', 'operator-main', ?, 561, 'Nature rune', 1, 100, ?, ?, ?, 1)`,
			uuid, filled, total, state)
		return err
	}
	for _, tc := range []struct {
		name, state   string
		filled, total int64
	}{
		{"empty state", "", 0, 10},
		{"unknown state", "COMPLETED", 10, 10},
		{"lowercase state", "buying", 0, 10},
		{"filled above total", "BUYING", 11, 10},
	} {
		if err := insert(tc.name, tc.state, tc.filled, tc.total); err == nil {
			t.Errorf("insert with %s succeeded, want refused", tc.name)
		}
	}

	if err := insert("good", "BUYING", 5, 10); err != nil {
		t.Fatalf("insert a valid Offer: %v", err)
	}
	for name, update := range map[string]string{
		"unknown state":          `UPDATE ge_offers SET state = 'DONE' WHERE uuid = 'good'`,
		"empty state":            `UPDATE ge_offers SET state = '' WHERE uuid = 'good'`,
		"filled above total":     `UPDATE ge_offers SET qty_filled = 11 WHERE uuid = 'good'`,
		"total below the filled": `UPDATE ge_offers SET qty_total = 4 WHERE uuid = 'good'`,
	} {
		if _, err := j.db.Exec(update); err == nil {
			t.Errorf("update to %s succeeded, want refused", name)
		}
	}
	if _, err := j.db.Exec(`UPDATE ge_offers SET state = 'BOUGHT', qty_filled = 10 WHERE uuid = 'good'`); err != nil {
		t.Fatalf("complete a valid Offer: %v", err)
	}
}
