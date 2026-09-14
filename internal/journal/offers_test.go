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
