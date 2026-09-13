package offers

import (
	"strings"
	"testing"
)

func observationParent(uuid string, itemID, total int64) OfferRecord {
	return OfferRecord{
		UUID: uuid, ItemID: itemID, ItemName: "Test item", IsBuy: true,
		Price: 100, QtyTotal: total, State: "BUYING",
	}
}

func observation(eventID, offerUUID string, seq, observedAt, qty int64, kind string) ObservationRecord {
	return ObservationRecord{
		EventID: eventID, OfferUUID: offerUUID, OfferSeq: seq,
		ObservedAtMs: observedAt, QtyFilled: qty, State: "BUYING", Kind: kind,
	}
}

func rejectedByID(result ObservationBatchResult) map[string]string {
	out := make(map[string]string, len(result.RejectedEvents))
	for _, rejected := range result.RejectedEvents {
		out[rejected.EventID] = rejected.Reason
	}
	return out
}

// TestObservationBatchRoundTripAcrossOffers pins the normalized storage
// contract: parents land before their foreign-keyed children, several offer
// UUIDs share one transaction, cumulative zero/partial/full values survive,
// and nullable spent remains distinguishable from a literal cumulative value.
func TestObservationBatchRoundTripAcrossOffers(t *testing.T) {
	store := newStore(t)
	spent := int64(4_000)
	result, err := store.UpsertObservationBatch(
		[]OfferRecord{observationParent("offer-a", 561, 100), observationParent("offer-b", 554, 50)},
		[]ObservationRecord{
			observation("a-0", "offer-a", 0, 1_000, 0, "posted"),
			{EventID: "a-1", OfferUUID: "offer-a", OfferSeq: 1, ObservedAtMs: 2_000, QtyFilled: 40, Spent: &spent, State: "BUYING", Kind: "fill_change"},
			observation("a-2", "offer-a", 2, 3_000, 100, "terminal"),
			observation("b-0", "offer-b", 0, 1_500, 0, "snapshot"),
		},
		9_999,
	)
	if err != nil {
		t.Fatalf("UpsertObservationBatch: %v", err)
	}
	if got := strings.Join(result.AcknowledgedEventIDs, ","); got != "a-0,a-1,a-2,b-0" {
		t.Errorf("acknowledged ids = %q, want input order", got)
	}
	if len(result.RejectedEvents) != 0 {
		t.Fatalf("unexpected rejected events: %+v", result.RejectedEvents)
	}

	aRows, err := store.ObservationsForOffer("offer-a")
	if err != nil {
		t.Fatalf("ObservationsForOffer: %v", err)
	}
	if len(aRows) != 3 {
		t.Fatalf("offer-a rows = %d, want 3: %+v", len(aRows), aRows)
	}
	if aRows[0].QtyFilled != 0 || aRows[1].QtyFilled != 40 || aRows[2].QtyFilled != 100 {
		t.Errorf("cumulative quantities changed: %+v", aRows)
	}
	if aRows[0].Spent != nil || aRows[1].Spent == nil || *aRows[1].Spent != spent || aRows[2].Spent != nil {
		t.Errorf("nullable spent did not round-trip: %+v", aRows)
	}
	for _, row := range aRows {
		if row.ImportedAtMs != 9_999 {
			t.Errorf("event %s imported_at=%d, want 9999", row.EventID, row.ImportedAtMs)
		}
	}
	bRows, err := store.ObservationsForOffer("offer-b")
	if err != nil || len(bRows) != 1 || bRows[0].EventID != "b-0" {
		t.Fatalf("second offer observations = %+v, err=%v", bRows, err)
	}

	grouped, err := store.AllObservationsByOffer()
	if err != nil {
		t.Fatalf("AllObservationsByOffer: %v", err)
	}
	if len(grouped) != 2 || len(grouped["offer-a"]) != 3 || len(grouped["offer-b"]) != 1 {
		t.Fatalf("bulk observation groups = %+v, want offer-a=3 offer-b=1", grouped)
	}
	if grouped["offer-a"][0].EventID != "a-0" || grouped["offer-a"][1].EventID != "a-1" || grouped["offer-a"][2].EventID != "a-2" {
		t.Errorf("bulk offer-a ordering changed: %+v", grouped["offer-a"])
	}
}

// TestObservationEventIDIsIdempotentAndImmutable pins durable-outbox retry
// behavior. An already-committed event is acknowledged on redelivery, never
// duplicated and never rewritten from the retry's newer parent snapshot.
func TestObservationEventIDIsIdempotentAndImmutable(t *testing.T) {
	store := newStore(t)
	original := observation("stable-event", "offer-a", 0, 1_000, 0, "posted")
	if _, err := store.UpsertObservationBatch(
		[]OfferRecord{observationParent("offer-a", 561, 100)},
		[]ObservationRecord{original}, 10,
	); err != nil {
		t.Fatalf("first batch: %v", err)
	}

	newSpent := int64(10_000)
	retry := original
	retry.ObservedAtMs = 9_000
	retry.QtyFilled = 100
	retry.Spent = &newSpent
	retry.State = "BOUGHT"
	retry.Kind = "terminal"
	parent := observationParent("offer-a", 561, 100)
	parent.QtyFilled = 100
	parent.State = "BOUGHT"
	result, err := store.UpsertObservationBatch([]OfferRecord{parent}, []ObservationRecord{retry}, 20)
	if err != nil {
		t.Fatalf("retry batch: %v", err)
	}
	if len(result.AcknowledgedEventIDs) != 1 || result.AcknowledgedEventIDs[0] != "stable-event" || len(result.RejectedEvents) != 0 {
		t.Fatalf("retry result = %+v", result)
	}
	rows, err := store.ObservationsForOffer("offer-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("retry duplicated event: %+v", rows)
	}
	if rows[0].ObservedAtMs != 1_000 || rows[0].QtyFilled != 0 || rows[0].Spent != nil ||
		rows[0].State != "BUYING" || rows[0].Kind != "posted" || rows[0].ImportedAtMs != 10 {
		t.Errorf("retry rewrote accepted history: %+v", rows[0])
	}
}

// TestObservationSequenceValidationUsesNeighbors exercises insertion by
// offer_seq rather than arrival order. A late middle event is accepted when it
// fits both neighbors; quantity or timestamp regressions and a second event at
// an occupied sequence are rejected without disturbing accepted history.
func TestObservationSequenceValidationUsesNeighbors(t *testing.T) {
	testCase := func(name string, pending ObservationRecord, wantReason string) {
		t.Run(name, func(t *testing.T) {
			store := newStore(t)
			parent := observationParent("offer-a", 561, 100)
			if _, err := store.UpsertObservationBatch([]OfferRecord{parent}, []ObservationRecord{
				observation("seq-0", "offer-a", 0, 1_000, 0, "posted"),
				observation("seq-2", "offer-a", 2, 3_000, 80, "snapshot"),
			}, 10); err != nil {
				t.Fatal(err)
			}
			result, err := store.UpsertObservationBatch(nil, []ObservationRecord{pending}, 20)
			if err != nil {
				t.Fatal(err)
			}
			rejected := rejectedByID(result)
			if got := rejected[pending.EventID]; got == "" || !strings.Contains(got, wantReason) {
				t.Errorf("reason[%s] = %q, want category %q; result=%+v", pending.EventID, got, wantReason, result)
			}
			if len(result.AcknowledgedEventIDs) != 0 {
				t.Errorf("acknowledged = %v, want none", result.AcknowledgedEventIDs)
			}
		})
	}

	t.Run("late middle fits both neighbors", func(t *testing.T) {
		store := newStore(t)
		if _, err := store.UpsertObservationBatch([]OfferRecord{observationParent("offer-a", 561, 100)}, []ObservationRecord{
			observation("seq-0", "offer-a", 0, 1_000, 0, "posted"), observation("seq-2", "offer-a", 2, 3_000, 80, "snapshot"),
		}, 10); err != nil {
			t.Fatal(err)
		}
		result, err := store.UpsertObservationBatch(nil, []ObservationRecord{observation("seq-1", "offer-a", 1, 2_000, 40, "fill_change")}, 20)
		if err != nil || len(result.AcknowledgedEventIDs) != 1 {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		rows, err := store.ObservationsForOffer("offer-a")
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 3 || rows[0].OfferSeq != 0 || rows[1].OfferSeq != 1 || rows[2].OfferSeq != 2 {
			t.Fatalf("accepted sequence history = %+v, want seq 0,1,2", rows)
		}
	})
	t.Run("occupied sequence", func(t *testing.T) {
		store := newStore(t)
		if _, err := store.UpsertObservationBatch([]OfferRecord{observationParent("offer-a", 561, 100)}, []ObservationRecord{
			observation("seq-0", "offer-a", 0, 1_000, 0, "posted"),
			observation("seq-1", "offer-a", 1, 2_000, 40, "fill_change"),
		}, 10); err != nil {
			t.Fatal(err)
		}
		result, err := store.UpsertObservationBatch(nil, []ObservationRecord{
			observation("seq-conflict", "offer-a", 1, 2_000, 40, "snapshot"),
		}, 20)
		if err != nil {
			t.Fatal(err)
		}
		if got := rejectedByID(result)["seq-conflict"]; !strings.Contains(got, "already belongs") {
			t.Errorf("reason = %q, want occupied-sequence category", got)
		}
	})
	testCase("quantity below prior", observation("qty-backward", "offer-a", 3, 4_000, 70, "fill_change"), "decreases")
	testCase("quantity above future", observation("qty-too-high-middle", "offer-a", 1, 2_000, 90, "fill_change"), "exceeds later value")
	testCase("timestamp below prior", observation("time-backward", "offer-a", 3, 2_500, 90, "fill_change"), "moves backward")
	testCase("timestamp above future", observation("time-too-high-middle", "offer-a", 1, 4_000, 40, "fill_change"), "exceeds later value")
	testCase("quantity above parent", observation("over-total", "offer-a", 3, 4_000, 101, "fill_change"), "exceeds parent")
}

// TestObservationBatchCommitsValidSubset pins partial success: semantic
// failures are named, while valid events from the same request commit and are
// the only IDs acknowledged after that commit.
func TestObservationBatchCommitsValidSubset(t *testing.T) {
	store := newStore(t)
	result, err := store.UpsertObservationBatch(
		[]OfferRecord{observationParent("offer-a", 561, 10)},
		[]ObservationRecord{
			observation("valid", "offer-a", 0, 1_000, 0, "posted"),
			observation("negative", "offer-a", 1, 2_000, -1, "fill_change"),
			observation("missing-parent", "absent", 0, 1_000, 0, "posted"),
			observation("bad-kind", "offer-a", 2, 3_000, 2, "horizon_15m"),
		}, 50,
	)
	if err != nil {
		t.Fatalf("partial batch: %v", err)
	}
	if len(result.AcknowledgedEventIDs) != 1 || result.AcknowledgedEventIDs[0] != "valid" {
		t.Errorf("acknowledged = %v, want [valid]", result.AcknowledgedEventIDs)
	}
	if len(result.RejectedEvents) != 3 {
		t.Fatalf("rejected = %+v, want 3 events", result.RejectedEvents)
	}
	rows, err := store.ObservationsForOffer("offer-a")
	if err != nil || len(rows) != 1 || rows[0].EventID != "valid" {
		t.Fatalf("committed rows = %+v, err=%v", rows, err)
	}
}
