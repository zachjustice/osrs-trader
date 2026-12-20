package journal

import (
	"reflect"
	"testing"
)

func eventIDs(obs []Observation) []string {
	out := []string{}
	for _, o := range obs {
		out = append(out, o.EventID)
	}
	return out
}

func (f *mergeFixture) timing(t *testing.T) TimingEvidence {
	t.Helper()
	got, err := portfolioOf(t, f.u).Offers().TimingObservations(nil)
	if err != nil {
		t.Fatalf("TimingObservations: %v", err)
	}
	return got
}

// TestTimingExcludesIntervalsSpanningDevices lets B report timestamps earlier
// than A's for the same Offer: no interval crosses devices, the raw
// timestamps persist unchanged, and the result is the same every read.
func TestTimingExcludesIntervalsSpanningDevices(t *testing.T) {
	f := newMergeFixture(t)
	f.batch(t, f.a, []ParentRecord{parent("o1", "BUYING", 20)},
		obsRecord("a0", "o1", 0, 1_000, 0, "BUYING", "posted"),
		obsRecord("a1", "o1", 1, 2_000, 20, "BUYING", "fill_change"))
	f.batch(t, f.b, []ParentRecord{parent("o1", "BUYING", 60)},
		obsRecord("b0", "o1", 0, 500, 60, "BUYING", "snapshot"),
		obsRecord("b1", "o1", 1, 600, 60, "BUYING", "snapshot"))

	got := f.timing(t)
	if ids := eventIDs(got.ByOffer["o1"]); !reflect.DeepEqual(ids, []string{"a0", "a1"}) {
		t.Fatalf("timing series = %v, want device-a's own", ids)
	}
	want := TimingExclusions{CrossDevice: 1, Unselected: 2}
	if got.Exclusions != want {
		t.Fatalf("exclusions = %+v, want %+v", got.Exclusions, want)
	}
	if again := f.timing(t); !reflect.DeepEqual(again, got) {
		t.Fatalf("second read differs: %+v vs %+v", again, got)
	}
	var at int64
	if err := f.j.db.QueryRow(`SELECT observed_at_ms FROM ge_offer_observations WHERE event_id = 'b0'`).Scan(&at); err != nil || at != 500 {
		t.Fatalf("raw b0 observed_at_ms = %d, %v; want 500 unchanged", at, err)
	}
}

// TestTimingExcludesClockRegression: one device's clock steps backwards; the
// interval across the step is excluded and the longer run is kept.
func TestTimingExcludesClockRegression(t *testing.T) {
	f := newMergeFixture(t)
	f.batch(t, f.a, []ParentRecord{parent("o1", "BUYING", 30)},
		obsRecord("a0", "o1", 0, 1_000, 0, "BUYING", "posted"),
		obsRecord("a1", "o1", 1, 2_000, 10, "BUYING", "fill_change"),
		obsRecord("a2", "o1", 2, 3_000, 20, "BUYING", "fill_change"),
		obsRecord("a3", "o1", 3, 1_500, 30, "BUYING", "fill_change"))
	got := f.timing(t)
	if ids := eventIDs(got.ByOffer["o1"]); !reflect.DeepEqual(ids, []string{"a0", "a1", "a2"}) {
		t.Fatalf("timing series = %v", ids)
	}
	if want := (TimingExclusions{ClockRegression: 1, Unselected: 1}); got.Exclusions != want {
		t.Fatalf("exclusions = %+v, want %+v", got.Exclusions, want)
	}
	// Equal timestamps do not regress.
	f.batch(t, f.a, nil, obsRecord("a4", "o1", 4, 1_500, 30, "BUYING", "snapshot"))
	if got := f.timing(t); got.Exclusions.ClockRegression != 1 {
		t.Fatalf("equal timestamps counted as regression: %+v", got.Exclusions)
	}
}

// TestTimingCountsUnresolvedAndDuplicate: unresolved samples and every
// observation of a duplicate Offer are counted, never used; a departure is a
// slot fact and counted nowhere.
func TestTimingCountsUnresolvedAndDuplicate(t *testing.T) {
	f := newMergeFixture(t)
	posted := slotted("posted-uuid", "posted", "BUYING", 30, 3)
	posted.PostedAtMs, posted.Spent = i64(100), i64(4350)
	f.batch(t, f.a, []ParentRecord{posted},
		obsRecord("p0", "posted-uuid", 0, 100, 0, "BUYING", "posted"),
		obsRecord("p1", "posted-uuid", 1, 200, 30, "BUYING", "fill_change"))
	adopted := slotted("adopted-uuid", "adopted", "BUYING", 40, 3)
	adopted.Spent = i64(5800)
	f.batch(t, f.b, []ParentRecord{adopted},
		obsRecord("d0", "adopted-uuid", 0, 300, 40, "BUYING", "snapshot"))
	if p, _ := f.pairingOf(t, "adopted-uuid"); p != "paired" {
		t.Fatalf("setup: adopted pairing = %s", p)
	}
	f.batch(t, f.a, nil, departedRecord("p2", "posted-uuid", 2, 250, "BUYING", true))
	done := slotted("posted-uuid", "posted", "BOUGHT", 100, 3)
	done.PostedAtMs, done.Spent = i64(100), i64(14500)
	f.batch(t, f.a, []ParentRecord{done},
		obsRecord("p3", "posted-uuid", 3, 300, 100, "BOUGHT", "terminal"))
	if out := f.batch(t, f.a, nil, obsRecord("p4", "posted-uuid", 4, 400, 50, "CANCELLED_BUY", "terminal")); out[0].Disposition != ObservationUnresolved {
		t.Fatalf("setup: p4 outcome = %+v, want unresolved", out[0])
	}
	got := f.timing(t)
	if ids := eventIDs(got.ByOffer["posted-uuid"]); !reflect.DeepEqual(ids, []string{"p0", "p1", "p3"}) {
		t.Fatalf("posted series = %v", ids)
	}
	if _, ok := got.ByOffer["adopted-uuid"]; ok {
		t.Fatalf("duplicate Offer has a timing series: %+v", got.ByOffer)
	}
	if want := (TimingExclusions{Unresolved: 1, Duplicate: 1}); got.Exclusions != want {
		t.Fatalf("exclusions = %+v, want %+v", got.Exclusions, want)
	}
}

// TestTimingKeepsImportedSequenceOrder: null-device evidence is read in its
// own sequence order, and an interval between it and a device is excluded.
func TestTimingKeepsImportedSequenceOrder(t *testing.T) {
	f := newMergeFixture(t)
	if _, err := portfolioOf(t, f.u).Offers().UpsertObservationBatch(
		[]OfferRecord{{UUID: "o1", ItemID: 561, ItemName: "Nature rune", IsBuy: true, QtyTotal: 100, State: "BUYING"}},
		[]ObservationRecord{
			obsRecord("i2", "o1", 2, 3_000, 30, "BUYING", "fill_change"),
			obsRecord("i0", "o1", 0, 1_000, 0, "BUYING", "posted"),
			obsRecord("i1", "o1", 1, 2_000, 10, "BUYING", "fill_change"),
		}, 9_000); err != nil {
		t.Fatal(err)
	}
	f.batch(t, f.a, nil, obsRecord("a3", "o1", 3, 4_000, 40, "BUYING", "fill_change"))
	got := f.timing(t)
	if ids := eventIDs(got.ByOffer["o1"]); !reflect.DeepEqual(ids, []string{"i0", "i1", "i2"}) {
		t.Fatalf("series = %v, want imported in sequence order", ids)
	}
	if got.ByOffer["o1"][0].DeviceID != nil {
		t.Fatalf("imported evidence has a device: %+v", got.ByOffer["o1"][0])
	}
	if want := (TimingExclusions{CrossDevice: 1, Unselected: 1}); got.Exclusions != want {
		t.Fatalf("exclusions = %+v, want %+v", got.Exclusions, want)
	}
}
