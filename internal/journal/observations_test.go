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
