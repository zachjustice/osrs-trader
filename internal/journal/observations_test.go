package journal

import "testing"

func TestObservationQueriesAgainstSQLite(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "operator")
	repository := portfolioOf(t, u).Offers()
	parents := []OfferRecord{
		{UUID: "offer-a", ItemID: 561, ItemName: "Nature rune", IsBuy: true, QtyTotal: 100, State: "BUYING"},
		{UUID: "offer-b", ItemID: 554, ItemName: "Fire rune", IsBuy: true, QtyTotal: 50, State: "BUYING"},
	}
	spent := int64(4_000)
	observations := []ObservationRecord{
		{EventID: "a-1", OfferUUID: "offer-a", OfferSeq: 1, ObservedAtMs: 2_000, QtyFilled: 40, Spent: &spent, State: "BUYING", Kind: "fill_change"},
		{EventID: "a-0", OfferUUID: "offer-a", OfferSeq: 0, ObservedAtMs: 1_000, State: "BUYING", Kind: "posted"},
		{EventID: "b-0", OfferUUID: "offer-b", OfferSeq: 0, ObservedAtMs: 1_500, State: "BUYING", Kind: "snapshot"},
		{EventID: "invalid", OfferUUID: "offer-b", OfferSeq: 1, ObservedAtMs: 2_500, QtyFilled: -1, State: "BUYING", Kind: "fill_change"},
	}
	result, err := repository.UpsertObservationBatch(parents, observations, 9_000)
	if err != nil {
		t.Fatalf("UpsertObservationBatch: %v", err)
	}
	if len(result.AcknowledgedEventIDs) != 3 || len(result.RejectedEvents) != 1 || result.RejectedEvents[0].EventID != "invalid" {
		t.Fatalf("batch result = %+v; want three acknowledgements and invalid rejected", result)
	}

	aRows, err := repository.ObservationsForOffer("offer-a")
	if err != nil || len(aRows) != 2 || aRows[0].EventID != "a-0" || aRows[1].EventID != "a-1" {
		t.Fatalf("ObservationsForOffer = %+v, %v; want a-0 then a-1", aRows, err)
	}
	if aRows[1].Spent == nil || *aRows[1].Spent != spent || aRows[1].ReceivedAtMs != 9_000 {
		t.Fatalf("observation fields did not round-trip: %+v", aRows[1])
	}
	grouped, err := repository.AllObservationsByOffer()
	if err != nil || len(grouped["offer-a"]) != 2 || len(grouped["offer-b"]) != 1 {
		t.Fatalf("AllObservationsByOffer = %+v, %v", grouped, err)
	}

	retry := observations[0]
	retry.QtyFilled = 99
	retry.ObservedAtMs = 8_000
	retryResult, err := repository.UpsertObservationBatch(nil, []ObservationRecord{retry}, 10_000)
	if err != nil || len(retryResult.AcknowledgedEventIDs) != 1 {
		t.Fatalf("idempotent retry = %+v, %v", retryResult, err)
	}
	aRows, err = repository.ObservationsForOffer("offer-a")
	if err != nil || len(aRows) != 2 || aRows[1].QtyFilled != 40 || aRows[1].ObservedAtMs != 2_000 {
		t.Fatalf("retry rewrote immutable history: %+v, %v", aRows, err)
	}
}

// TestImportedPairReobservation keeps both sides writable after pairing.
// An import can repeat a counted target and its established duplicate in one
// batch; neither write may enter the BEFORE INSERT guards.
func TestImportedPairReobservation(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "operator")
	offers := portfolioOf(t, u).Offers()
	slot := int64(2)
	counted := OfferRecord{UUID: "counted", ItemID: 561, ItemName: "Nature rune", IsBuy: true, Price: 100, QtyTotal: 10, Slot: &slot, State: "BUYING"}
	duplicate := counted
	duplicate.UUID = "duplicate"
	if _, err := offers.UpsertObservationBatch([]OfferRecord{counted, duplicate}, nil, 1_000); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`UPDATE ge_offers SET pairing='paired', duplicate_of='counted' WHERE uuid='duplicate'`); err != nil {
		t.Fatal(err)
	}

	counted.QtyFilled, duplicate.QtyFilled = 5, 6
	result, err := offers.UpsertObservationBatch([]OfferRecord{counted, duplicate},
		[]ObservationRecord{
			{EventID: "counted-fill", OfferUUID: "counted", OfferSeq: 0, ObservedAtMs: 2_000, QtyFilled: 5, State: "BUYING", Kind: "fill_change"},
			{EventID: "duplicate-fill", OfferUUID: "duplicate", OfferSeq: 0, ObservedAtMs: 2_000, QtyFilled: 6, State: "BUYING", Kind: "fill_change"},
		}, 3_000)
	if err != nil {
		t.Fatalf("reobserve pair: %v", err)
	}
	if len(result.AcknowledgedEventIDs) != 2 || len(result.RejectedEvents) != 0 {
		t.Fatalf("batch result = %+v", result)
	}
	var countedFill, duplicateFill int64
	var pairing, target string
	if err := j.db.QueryRow(`SELECT qty_filled FROM ge_offers WHERE uuid='counted'`).Scan(&countedFill); err != nil {
		t.Fatal(err)
	}
	if err := j.db.QueryRow(`SELECT qty_filled, pairing, duplicate_of FROM ge_offers WHERE uuid='duplicate'`).Scan(&duplicateFill, &pairing, &target); err != nil {
		t.Fatal(err)
	}
	if countedFill != 5 || duplicateFill != 6 || pairing != "paired" || target != "counted" {
		t.Fatalf("pair progress = %d, %d; pairing = %s %s", countedFill, duplicateFill, pairing, target)
	}
	occupants, err := offers.SlotOccupants()
	if err != nil {
		t.Fatal(err)
	}
	if len(occupants[slot]) != 1 || occupants[slot][0].UUID != "counted" || occupants[slot][0].QtyFilled != 5 {
		t.Fatalf("slot occupants = %+v; want counted only at fill 5", occupants[slot])
	}
}
