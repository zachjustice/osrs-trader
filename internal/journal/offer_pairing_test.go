package journal

import (
	"context"
	"reflect"
	"testing"
)

// slotted is parent() placed in slot with the given origin.
func slotted(uuid, origin, state string, filled, slot int64) ParentRecord {
	p := parent(uuid, state, filled)
	p.Origin = origin
	p.Slot = i64(slot)
	return p
}

// pairingOf reads an Offer's stored pairing facts, which the counted reads
// deliberately hide for a duplicate.
func (f *mergeFixture) pairingOf(t *testing.T, uuid string) (pairing, duplicateOf string) {
	t.Helper()
	if err := f.j.db.QueryRow(`SELECT pairing, COALESCE(duplicate_of, '') FROM ge_offers
		WHERE user_id = 'alice' AND uuid = ?`, uuid).Scan(&pairing, &duplicateOf); err != nil {
		t.Fatalf("read pairing of %s: %v", uuid, err)
	}
	return pairing, duplicateOf
}

// rawOffer reads one stored row whatever its pairing.
func (f *mergeFixture) rawOffer(t *testing.T, uuid string) Offer {
	t.Helper()
	rows, err := f.j.db.Query(`SELECT `+offerColumns+` FROM ge_offers WHERE user_id = 'alice' AND uuid = ?`, uuid)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("offer %s not stored", uuid)
	}
	o, err := scanOfferRow(rows)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func countedUUIDs(t *testing.T, f *mergeFixture) []string {
	t.Helper()
	all, err := portfolioOf(t, f.u).Offers().AllOffers()
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, o := range all {
		out = append(out, o.UUID)
	}
	return out
}

func occupantsOf(t *testing.T, f *mergeFixture, slot int) []string {
	t.Helper()
	got, err := portfolioOf(t, f.u).Offers().SlotOccupants()
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, o := range got[slot] {
		out = append(out, o.UUID)
	}
	return out
}

// TestPairingAdoptionInEitherArrivalOrder is the adoption flow: device A
// posts an Offer, device B finds it already in the slot at login and adopts
// it. Whichever arrives second becomes the duplicate of the first; the
// counted Offer carries the merge of both, the duplicate keeps its own Parent
// fields and evidence, and later evidence for the duplicate still reaches the
// counted Offer -- so either order ends with the same counted facts.
func TestPairingAdoptionInEitherArrivalOrder(t *testing.T) {
	posted := func(f *mergeFixture) []ObservationOutcome {
		p := slotted("posted-uuid", "posted", "BUYING", 30, 3)
		p.PostedAtMs = i64(100)
		p.Spent = i64(4350)
		return f.batch(t, f.a, []ParentRecord{p},
			obsRecord("a-0", "posted-uuid", 0, 100, 0, "BUYING", "posted"),
			obsRecord("a-1", "posted-uuid", 1, 200, 30, "BUYING", "fill_change"))
	}
	adopted := func(f *mergeFixture) []ObservationOutcome {
		d := slotted("adopted-uuid", "adopted", "BUYING", 40, 3)
		d.Spent = i64(5800)
		return f.batch(t, f.b, []ParentRecord{d},
			obsRecord("b-0", "adopted-uuid", 0, 300, 40, "BUYING", "snapshot"))
	}
	finish := func(f *mergeFixture) []ObservationOutcome {
		d := slotted("adopted-uuid", "adopted", "BOUGHT", 100, 3)
		d.Spent = i64(14500)
		d.CompletedAtMs = i64(900)
		return f.batch(t, f.b, []ParentRecord{d},
			obsRecord("b-1", "adopted-uuid", 1, 900, 100, "BOUGHT", "terminal"),
			departedRecord("b-2", "adopted-uuid", 2, 950, "BOUGHT", false))
	}

	for _, tc := range []struct {
		name             string
		first, second    func(*mergeFixture) []ObservationOutcome
		counted, dupUUID string
	}{
		{"adopted after posted", posted, adopted, "posted-uuid", "adopted-uuid"},
		{"posted after adopted", adopted, posted, "adopted-uuid", "posted-uuid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMergeFixture(t)
			for _, out := range [][]ObservationOutcome{tc.first(f), tc.second(f)} {
				for _, o := range out {
					if o.Disposition != ObservationTrusted {
						t.Fatalf("outcome %+v, want every event trusted", o)
					}
				}
			}
			if p, dup := f.pairingOf(t, tc.dupUUID); p != "paired" || dup != tc.counted {
				t.Fatalf("%s pairing = %s/%q, want paired with %s", tc.dupUUID, p, dup, tc.counted)
			}
			if p, dup := f.pairingOf(t, tc.counted); p != "none" || dup != "" {
				t.Fatalf("%s pairing = %s/%q, want the earlier Offer counted", tc.counted, p, dup)
			}
			if got := countedUUIDs(t, f); !reflect.DeepEqual(got, []string{tc.counted}) {
				t.Fatalf("counted Offers = %v, want the physical order once", got)
			}
			if got := occupantsOf(t, f, 3); !reflect.DeepEqual(got, []string{tc.counted}) {
				t.Fatalf("slot 3 = %v, want only the counted Offer", got)
			}
			c, _ := f.row(t, tc.counted)
			if c.QtyFilled != 40 || *c.Spent != 5800 || c.State != "BUYING" || c.PostedAtMs == nil || *c.PostedAtMs != 100 {
				t.Fatalf("counted Offer = %+v, want the merge of both devices' evidence", c)
			}
			// The duplicate keeps exactly its own Parent fields.
			if d := f.rawOffer(t, "posted-uuid"); d.QtyFilled != 30 && tc.dupUUID == "posted-uuid" {
				t.Errorf("duplicate posted row = %+v, want its own fill", d)
			}

			// B goes on to see the Offer finish and leave its slot.
			for _, o := range finish(f) {
				if o.Disposition != ObservationTrusted {
					t.Fatalf("finish outcome %+v", o)
				}
			}
			c, _ = f.row(t, tc.counted)
			if c.State != "BOUGHT" || c.QtyFilled != 100 || *c.Spent != 14500 || *c.CompletedAtMs != 900 || !c.Departed {
				t.Fatalf("counted Offer after finish = %+v, want terminal, full and departed", c)
			}
			if d := f.rawOffer(t, "adopted-uuid"); d.State != "BOUGHT" || !d.Departed {
				t.Errorf("adopted row = %+v, want its own evidence merged into it", d)
			}
			if got := occupantsOf(t, f, 3); len(got) != 0 {
				t.Fatalf("slot 3 = %v, want empty after the departure", got)
			}

			// Every event is retained; derived timing sees only the counted UUID's.
			if rows := f.observationRows(t, "alice"); len(rows) != 5 {
				t.Fatalf("ledger = %+v, want both devices' evidence retained", rows)
			}
			counted, err := portfolioOf(t, f.u).Offers().AllObservationsByOffer()
			if err != nil {
				t.Fatal(err)
			}
			if len(counted[tc.dupUUID]) != 0 || len(counted[tc.counted]) == 0 {
				t.Fatalf("counted observations = %+v, want none of the duplicate's", counted)
			}
		})
	}
}

// TestPairingNeverMatchesTheSameSideOrADifferentOrder: two posted Offers, two
// adopted Offers, a slotless arrival, and every fixed-identity or slot
// difference stay two counted Offers.
func TestPairingNeverMatchesTheSameSideOrADifferentOrder(t *testing.T) {
	base := func() ParentRecord { return slotted("existing", "posted", "BUYING", 0, 2) }
	arrival := func() ParentRecord { return slotted("arrival", "adopted", "BUYING", 10, 2) }
	for _, tc := range []struct {
		name   string
		change func(existing, arrival *ParentRecord)
	}{
		{"two posted", func(_, a *ParentRecord) { a.Origin = "posted" }},
		{"two adopted", func(e, _ *ParentRecord) { e.Origin = "adopted" }},
		{"imported and posted", func(e, a *ParentRecord) { e.Origin = "imported"; a.Origin = "posted" }},
		{"different slot", func(_, a *ParentRecord) { a.Slot = i64(4) }},
		{"slotless arrival", func(_, a *ParentRecord) { a.Slot = nil }},
		{"different item", func(_, a *ParentRecord) { a.ItemID = 562 }},
		{"different side", func(_, a *ParentRecord) { a.IsBuy = false; a.State = "SELLING" }},
		{"different price", func(_, a *ParentRecord) { a.Price = 146 }},
		{"different total", func(_, a *ParentRecord) { a.QtyTotal = 99 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMergeFixture(t)
			e, a := base(), arrival()
			tc.change(&e, &a)
			f.merge(t, f.a, e)
			f.merge(t, f.b, a)
			for _, uuid := range []string{"existing", "arrival"} {
				if p, _ := f.pairingOf(t, uuid); p != "none" {
					t.Errorf("%s pairing = %s, want none", uuid, p)
				}
			}
			if got := countedUUIDs(t, f); len(got) != 2 {
				t.Errorf("counted = %v, want both", got)
			}
		})
	}
}

// TestPairingRequiresPostedProgressAtOrBehindAdoptedFirstProgress: an
// adopted Offer was found mid-life, so the posted Offer it duplicates can
// only have been seen at or behind where the adopting device first saw it.
func TestPairingRequiresPostedProgressAtOrBehindAdoptedFirstProgress(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *mergeFixture)
		pairs bool
	}{
		{"equal open progress pairs", func(f *mergeFixture) {
			f.merge(t, f.a, slotted("p", "posted", "BUYING", 40, 1))
			f.merge(t, f.b, slotted("d", "adopted", "BUYING", 40, 1))
		}, true},
		{"terminal but uncollected pairs", func(f *mergeFixture) {
			f.merge(t, f.a, slotted("p", "posted", "BOUGHT", 100, 1))
			f.merge(t, f.b, slotted("d", "adopted", "BOUGHT", 100, 1))
		}, true},
		{"posted ahead of the adoption", func(f *mergeFixture) {
			f.merge(t, f.a, slotted("p", "posted", "BUYING", 50, 1))
			f.merge(t, f.b, slotted("d", "adopted", "BUYING", 40, 1))
		}, false},
		{"posted terminal, adopted open", func(f *mergeFixture) {
			f.merge(t, f.a, slotted("p", "posted", "CANCELLED_BUY", 40, 1))
			f.merge(t, f.b, slotted("d", "adopted", "BUYING", 40, 1))
		}, false},
		{"different terminal outcomes", func(f *mergeFixture) {
			f.merge(t, f.a, slotted("p", "posted", "CANCELLED_BUY", 100, 1))
			f.merge(t, f.b, slotted("d", "adopted", "BOUGHT", 100, 1))
		}, false},
		{"posted arrival ahead of the adopted Offer's first observation", func(f *mergeFixture) {
			// The adopted Offer has since advanced to 60, but B first saw it at 20.
			f.batch(t, f.b, []ParentRecord{slotted("d", "adopted", "BUYING", 60, 1)},
				obsRecord("b-0", "d", 0, 100, 20, "BUYING", "snapshot"),
				obsRecord("b-1", "d", 1, 200, 60, "BUYING", "fill_change"))
			f.merge(t, f.a, slotted("p", "posted", "BUYING", 30, 1))
		}, false},
		{"adopted arrival whose own batch first observed it behind the posted Offer", func(f *mergeFixture) {
			// The same two uploads in the other order: the batch's 20 is
			// the adopted Offer's first progress, not its Parent's 60.
			f.merge(t, f.a, slotted("p", "posted", "BUYING", 30, 1))
			f.batch(t, f.b, []ParentRecord{slotted("d", "adopted", "BUYING", 60, 1)},
				obsRecord("b-0", "d", 0, 100, 20, "BUYING", "snapshot"),
				obsRecord("b-1", "d", 1, 200, 60, "BUYING", "fill_change"))
		}, false},
		{"adopted arrival whose own batch first observed it at the posted Offer", func(f *mergeFixture) {
			f.merge(t, f.a, slotted("p", "posted", "BUYING", 20, 1))
			f.batch(t, f.b, []ParentRecord{slotted("d", "adopted", "BUYING", 60, 1)},
				obsRecord("b-0", "d", 0, 100, 20, "BUYING", "snapshot"),
				obsRecord("b-1", "d", 1, 200, 60, "BUYING", "fill_change"))
		}, true},
		{"posted arrival behind the adopted Offer's first observation", func(f *mergeFixture) {
			f.batch(t, f.b, []ParentRecord{slotted("d", "adopted", "BUYING", 60, 1)},
				obsRecord("b-0", "d", 0, 100, 20, "BUYING", "snapshot"),
				obsRecord("b-1", "d", 1, 200, 60, "BUYING", "fill_change"))
			f.merge(t, f.a, slotted("p", "posted", "BUYING", 20, 1))
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMergeFixture(t)
			tc.setup(f)
			pd, _ := f.pairingOf(t, "d")
			pp, _ := f.pairingOf(t, "p")
			paired := pd == "paired" || pp == "paired"
			if paired != tc.pairs {
				t.Fatalf("d=%s p=%s, want paired=%v", pd, pp, tc.pairs)
			}
			if !tc.pairs && (pd != "none" || pp != "none") {
				t.Fatalf("d=%s p=%s, want both counted", pd, pp)
			}
		})
	}
}

// TestPairingExcludesAPostedOfferItsPosterSawDepart: a departure the posting
// device reported happened in its own session, before any later login could
// adopt the order, so it is a different physical Offer. A departure reported
// by another device, or one inferred for a migrated Offer, is no such proof.
func TestPairingExcludesAPostedOfferItsPosterSawDepart(t *testing.T) {
	t.Run("departed by its poster", func(t *testing.T) {
		f := newMergeFixture(t)
		f.batch(t, f.a, []ParentRecord{slotted("p", "posted", "CANCELLED_BUY", 0, 4)},
			obsRecord("a-0", "p", 0, 100, 0, "BUYING", "posted"),
			departedRecord("a-1", "p", 1, 200, "CANCELLED_BUY", true))
		f.merge(t, f.b, slotted("d", "adopted", "BUYING", 0, 4))
		if p, _ := f.pairingOf(t, "d"); p != "none" {
			t.Fatalf("adopted pairing = %s, want none", p)
		}
		if got := occupantsOf(t, f, 4); !reflect.DeepEqual(got, []string{"d"}) {
			t.Fatalf("slot 4 = %v, want only the adopted Offer", got)
		}
	})
	t.Run("departed by its poster in the batch that arrives after the adoption", func(t *testing.T) {
		f := newMergeFixture(t)
		f.merge(t, f.b, slotted("d", "adopted", "BOUGHT", 100, 4))
		out := f.batch(t, f.a, []ParentRecord{slotted("p", "posted", "BOUGHT", 100, 4)},
			obsRecord("a-0", "p", 0, 100, 0, "BUYING", "posted"),
			obsRecord("a-1", "p", 1, 150, 100, "BOUGHT", "terminal"),
			departedRecord("a-2", "p", 2, 200, "BOUGHT", false))
		for _, o := range out {
			if o.Disposition != ObservationTrusted {
				t.Fatalf("outcome %+v, want trusted", o)
			}
		}
		if p, _ := f.pairingOf(t, "p"); p != "none" {
			t.Fatalf("posted pairing = %s, want none", p)
		}
		if got := countedUUIDs(t, f); len(got) != 2 {
			t.Fatalf("counted = %v, want both Offers", got)
		}
		if got := occupantsOf(t, f, 4); !reflect.DeepEqual(got, []string{"d"}) {
			t.Fatalf("slot 4 = %v, want only the adopted Offer", got)
		}
	})
	t.Run("departed in the arriving batch without a posted Observation", func(t *testing.T) {
		f := newMergeFixture(t)
		f.merge(t, f.b, slotted("d", "adopted", "BUYING", 10, 4))
		f.batch(t, f.a, []ParentRecord{slotted("p", "posted", "BUYING", 0, 4)},
			departedRecord("a-0", "p", 0, 200, "BUYING", true))
		if p, dup := f.pairingOf(t, "p"); p != "paired" || dup != "d" {
			t.Fatalf("posted pairing = %s/%q, want paired: no device is known to have posted it", p, dup)
		}
	})
	t.Run("departed by another device", func(t *testing.T) {
		f := newMergeFixture(t)
		f.batch(t, f.a, []ParentRecord{slotted("p", "posted", "BUYING", 0, 4)},
			obsRecord("a-0", "p", 0, 100, 0, "BUYING", "posted"))
		f.batch(t, f.b, nil, departedRecord("b-0", "p", 0, 300, "BUYING", true))
		f.merge(t, f.b, slotted("d", "adopted", "BUYING", 10, 4))
		if p, dup := f.pairingOf(t, "d"); p != "paired" || dup != "p" {
			t.Fatalf("adopted pairing = %s/%q, want paired with p", p, dup)
		}
	})
	t.Run("migrated terminal Offer", func(t *testing.T) {
		f := newMergeFixture(t)
		done := parent("m", "BOUGHT", 100).OfferRecord
		done.Slot = i64(4)
		if _, err := portfolioOf(t, f.u).Offers().UpsertOffers([]OfferRecord{done}, 1_000); err != nil {
			t.Fatal(err)
		}
		if o := f.rawOffer(t, "m"); !o.Departed || o.Origin != "imported" {
			t.Fatalf("migrated row = %+v", o)
		}
		f.merge(t, f.b, slotted("d", "adopted", "BOUGHT", 100, 4))
		if p, dup := f.pairingOf(t, "d"); p != "paired" || dup != "m" {
			t.Fatalf("adopted pairing = %s/%q, want paired with the migrated Offer", p, dup)
		}
	})
}

// TestPairingArrivalSeesItsBatchAsStored: an arrival's own batch decides
// its pairing exactly as that batch, once stored, decides it for a later
// arrival -- a rejected or unresolved Observation counts in neither order,
// and progress is the merged row in both.
func TestPairingArrivalSeesItsBatchAsStored(t *testing.T) {
	sellingDeparture := departedRecord("a-1", "p", 1, 200, "SELLING", true)
	repriced := slotted("d", "adopted", "BUYING", 30, 4)
	repriced.Price = 1
	for _, tc := range []struct {
		name            string
		posted, adopted func(t *testing.T, f *mergeFixture)
	}{
		{"a rejected poster departure", func(t *testing.T, f *mergeFixture) {
			f.batch(t, f.a, []ParentRecord{slotted("p", "posted", "BUYING", 0, 4)},
				obsRecord("a-0", "p", 0, 100, 0, "BUYING", "posted"), sellingDeparture)
		}, func(t *testing.T, f *mergeFixture) {
			f.merge(t, f.b, slotted("d", "adopted", "BUYING", 10, 4))
		}},
		{"a progress Observation tainted by its batch's identity contradiction", func(t *testing.T, f *mergeFixture) {
			f.merge(t, f.a, slotted("p", "posted", "BUYING", 20, 4))
		}, func(t *testing.T, f *mergeFixture) {
			f.batch(t, f.b, []ParentRecord{slotted("d", "adopted", "BUYING", 30, 4), repriced},
				obsRecord("b-0", "d", 0, 100, 10, "BUYING", "snapshot"))
		}},
		{"an adopted Parent behind its own batch's Observation", func(t *testing.T, f *mergeFixture) {
			f.merge(t, f.a, slotted("p", "posted", "BUYING", 20, 4))
		}, func(t *testing.T, f *mergeFixture) {
			f.batch(t, f.b, []ParentRecord{slotted("d", "adopted", "BUYING", 10, 4)},
				obsRecord("b-0", "d", 0, 100, 30, "BUYING", "snapshot"))
		}},
		{"a posted Parent behind a later Parent in its own request", func(t *testing.T, f *mergeFixture) {
			f.merge(t, f.a, slotted("p", "posted", "BUYING", 0, 4), slotted("p", "posted", "BUYING", 30, 4))
		}, func(t *testing.T, f *mergeFixture) {
			f.merge(t, f.b, slotted("d", "adopted", "BUYING", 20, 4))
		}},
		{"a posted Parent behind its own batch's Observation", func(t *testing.T, f *mergeFixture) {
			f.batch(t, f.a, []ParentRecord{slotted("p", "posted", "BUYING", 10, 4)},
				obsRecord("a-0", "p", 0, 100, 0, "BUYING", "posted"),
				obsRecord("a-1", "p", 1, 150, 30, "BUYING", "fill_change"))
		}, func(t *testing.T, f *mergeFixture) {
			f.batch(t, f.b, []ParentRecord{slotted("d", "adopted", "BUYING", 20, 4)},
				obsRecord("b-0", "d", 0, 200, 20, "BUYING", "snapshot"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			postedFirst := newMergeFixture(t)
			tc.posted(t, postedFirst)
			tc.adopted(t, postedFirst)
			adoptedFirst := newMergeFixture(t)
			tc.adopted(t, adoptedFirst)
			tc.posted(t, adoptedFirst)
			a, b := countedUUIDs(t, postedFirst), countedUUIDs(t, adoptedFirst)
			if len(a) != len(b) {
				t.Fatalf("posted first counts %v, adopted first counts %v", a, b)
			}
		})
	}
}

// TestPairingKeepsTheEarliestTimestamps: an adoption stamps a terminal
// Offer with its login time, later than the completion its posting device
// saw, so the counted Offer keeps the earliest completed_at_ms and
// posted_at_ms whichever UUID arrived first.
func TestPairingKeepsTheEarliestTimestamps(t *testing.T) {
	posted := slotted("p", "posted", "BOUGHT", 100, 4)
	posted.PostedAtMs, posted.CompletedAtMs = i64(600), i64(700)
	adopted := slotted("d", "adopted", "BOUGHT", 100, 4)
	adopted.CompletedAtMs = i64(1000)
	for _, postedFirst := range []bool{true, false} {
		f := newMergeFixture(t)
		if postedFirst {
			f.merge(t, f.a, posted)
			f.merge(t, f.b, adopted)
		} else {
			f.merge(t, f.b, adopted)
			f.merge(t, f.a, posted)
		}
		all, err := portfolioOf(t, f.u).Offers().AllOffers()
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != 1 || *all[0].CompletedAtMs != 700 || all[0].PostedAtMs == nil || *all[0].PostedAtMs != 600 {
			t.Fatalf("posted first=%v: counted %+v, want one Offer completed at 700, posted at 600", postedFirst, all)
		}
	}
}

// TestPairingKnownLimitPosterEvidenceAfterAdoption pins late evidence
// pairing cannot undo (offer_pairing.go, "Known limits"): the posting
// device's later evidence -- its departure, or progress beyond the
// adoption's first progress -- arrives in a later batch than its posted
// Observation, and an adoption lands in between. The adoption pairs on the
// evidence the server has, and the late evidence cannot dissolve that
// permanent pairing. Delivered before the adoption, the same evidence keeps
// the two apart.
func TestPairingKnownLimitPosterEvidenceAfterAdoption(t *testing.T) {
	t.Run("departure", func(t *testing.T) {
		posted := func(f *mergeFixture) {
			f.batch(t, f.a, []ParentRecord{slotted("p", "posted", "BUYING", 0, 4)},
				obsRecord("a-0", "p", 0, 100, 0, "BUYING", "posted"))
		}
		departed := func(f *mergeFixture) {
			f.batch(t, f.a, []ParentRecord{slotted("p", "posted", "BOUGHT", 100, 4)},
				obsRecord("a-1", "p", 1, 150, 100, "BOUGHT", "terminal"),
				departedRecord("a-2", "p", 2, 200, "BOUGHT", false))
		}
		adopted := func(f *mergeFixture) { f.merge(t, f.b, slotted("d", "adopted", "BOUGHT", 100, 4)) }

		t.Run("before the adoption", func(t *testing.T) {
			f := newMergeFixture(t)
			posted(f)
			departed(f)
			adopted(f)
			if p, _ := f.pairingOf(t, "d"); p != "none" {
				t.Fatalf("adopted pairing = %s, want none", p)
			}
			if got := occupantsOf(t, f, 4); !reflect.DeepEqual(got, []string{"d"}) {
				t.Fatalf("slot 4 = %v, want the adopted Offer", got)
			}
		})
		t.Run("after the adoption", func(t *testing.T) {
			f := newMergeFixture(t)
			posted(f)
			adopted(f)
			departed(f)
			if p, dup := f.pairingOf(t, "d"); p != "paired" || dup != "p" {
				t.Fatalf("adopted pairing = %s/%q, want the permanent pairing with p", p, dup)
			}
			if got := countedUUIDs(t, f); !reflect.DeepEqual(got, []string{"p"}) {
				t.Fatalf("counted = %v, want only p", got)
			}
			if got := occupantsOf(t, f, 4); len(got) != 0 {
				t.Fatalf("slot 4 = %v, want no occupant", got)
			}
		})
	})
	t.Run("progress", func(t *testing.T) {
		posted := func(f *mergeFixture) {
			f.batch(t, f.a, []ParentRecord{slotted("p", "posted", "BUYING", 0, 1)},
				obsRecord("a-0", "p", 0, 100, 0, "BUYING", "posted"))
		}
		advanced := func(f *mergeFixture) {
			f.batch(t, f.a, []ParentRecord{slotted("p", "posted", "BUYING", 30, 1)},
				obsRecord("a-1", "p", 1, 200, 30, "BUYING", "fill_change"))
		}
		adopted := func(f *mergeFixture) {
			f.batch(t, f.b, []ParentRecord{slotted("d", "adopted", "BUYING", 20, 1)},
				obsRecord("b-0", "d", 0, 300, 20, "BUYING", "snapshot"))
		}

		t.Run("before the adoption", func(t *testing.T) {
			f := newMergeFixture(t)
			posted(f)
			advanced(f)
			adopted(f)
			if p, _ := f.pairingOf(t, "d"); p != "none" {
				t.Fatalf("adopted pairing = %s, want none", p)
			}
			if got := occupantsOf(t, f, 1); !reflect.DeepEqual(got, []string{"d", "p"}) {
				t.Fatalf("slot 1 = %v, want both Offers", got)
			}
		})
		t.Run("after the adoption", func(t *testing.T) {
			f := newMergeFixture(t)
			posted(f)
			adopted(f)
			advanced(f)
			if p, dup := f.pairingOf(t, "d"); p != "paired" || dup != "p" {
				t.Fatalf("adopted pairing = %s/%q, want the permanent pairing with p", p, dup)
			}
			if got := occupantsOf(t, f, 1); !reflect.DeepEqual(got, []string{"p"}) {
				t.Fatalf("slot 1 = %v, want only p", got)
			}
		})
	})
}

// TestPairingKnownLimitLateCandidateAfterAdoption pins the other form of
// late evidence (offer_pairing.go, "Known limits"): a second posted
// candidate arriving after an adoption has already paired with the first
// cannot make that decision ambiguous. A posted p1 and later p2 into the
// same slot; only another device saw p1 leave, so p1 stays a candidate.
func TestPairingKnownLimitLateCandidateAfterAdoption(t *testing.T) {
	first := func(f *mergeFixture) {
		f.batch(t, f.a, []ParentRecord{slotted("p1", "posted", "BUYING", 0, 0)},
			obsRecord("a-0", "p1", 0, 100, 0, "BUYING", "posted"))
		f.batch(t, f.b, nil, departedRecord("b-0", "p1", 0, 200, "BUYING", true))
	}
	second := func(f *mergeFixture) {
		f.batch(t, f.a, []ParentRecord{slotted("p2", "posted", "BUYING", 0, 0)},
			obsRecord("a-1", "p2", 0, 300, 0, "BUYING", "posted"))
	}
	adopted := func(f *mergeFixture) {
		f.batch(t, f.b, []ParentRecord{slotted("d", "adopted", "BUYING", 10, 0)},
			obsRecord("b-1", "d", 0, 400, 10, "BUYING", "snapshot"))
	}

	t.Run("both candidates before the adoption", func(t *testing.T) {
		f := newMergeFixture(t)
		first(f)
		second(f)
		adopted(f)
		if p, _ := f.pairingOf(t, "d"); p != PairingAmbiguous {
			t.Fatalf("adopted pairing = %s, want ambiguous", p)
		}
	})
	t.Run("second candidate after the adoption", func(t *testing.T) {
		f := newMergeFixture(t)
		first(f)
		adopted(f)
		second(f)
		if p, dup := f.pairingOf(t, "d"); p != PairingPaired || dup != "p1" {
			t.Fatalf("adopted pairing = %s/%q, want the permanent pairing with p1", p, dup)
		}
		if p, _ := f.pairingOf(t, "p2"); p != PairingNone {
			t.Fatalf("p2 pairing = %s, want none", p)
		}
	})
}

// TestPairingAdoptedFirstProgressSurvivesLaterParent: an adoption established
// by a Parent alone records that Parent's progress, so a later Parent that
// advances its row does not change what a posted Offer is compared with. B
// first saw slot 3 at 0 and A saw its order at 30, so they are different
// orders whichever arrives first.
func TestPairingAdoptedFirstProgressSurvivesLaterParent(t *testing.T) {
	t.Run("posted before the adoption advances", func(t *testing.T) {
		f := newMergeFixture(t)
		f.merge(t, f.b, slotted("d", "adopted", "BUYING", 0, 3))
		f.merge(t, f.a, slotted("p", "posted", "BUYING", 30, 3))
		f.merge(t, f.b, slotted("d", "adopted", "BUYING", 50, 3))
		if p, _ := f.pairingOf(t, "p"); p != "none" {
			t.Fatalf("posted pairing = %s, want none", p)
		}
	})
	t.Run("posted after the adoption advances", func(t *testing.T) {
		f := newMergeFixture(t)
		f.merge(t, f.b, slotted("d", "adopted", "BUYING", 0, 3))
		f.merge(t, f.b, slotted("d", "adopted", "BUYING", 50, 3))
		f.merge(t, f.a, slotted("p", "posted", "BUYING", 30, 3))
		if p, _ := f.pairingOf(t, "p"); p != "none" {
			t.Fatalf("posted pairing = %s, want none", p)
		}
	})
}

// TestPairingLeavesEstablishingProgressUntouched: neither a later Parent nor a
// paired duplicate's evidence merged into a counted adopted Offer changes its
// stored establishing progress.
func TestPairingLeavesEstablishingProgressUntouched(t *testing.T) {
	f := newMergeFixture(t)
	f.merge(t, f.b, slotted("d", "adopted", "BUYING", 10, 3))
	f.merge(t, f.b, slotted("d", "adopted", "BUYING", 20, 3))
	// A posted Offer at 5 pairs with d as its duplicate and, later, advances it.
	f.merge(t, f.a, slotted("p", "posted", "BUYING", 5, 3))
	if p, dup := f.pairingOf(t, "p"); p != "paired" || dup != "d" {
		t.Fatalf("posted pairing = %s/%q, want paired with d", p, dup)
	}
	f.merge(t, f.a, slotted("p", "posted", "BUYING", 40, 3))
	var state string
	var qty, row int64
	if err := f.j.db.QueryRow(`SELECT first_state, first_qty_filled, qty_filled FROM ge_offers WHERE uuid = 'd'`).Scan(&state, &qty, &row); err != nil {
		t.Fatal(err)
	}
	if state != "BUYING" || qty != 10 || row != 40 {
		t.Fatalf("d first = %s/%d, row fill = %d; want BUYING/10 and 40", state, qty, row)
	}
}

// TestPairingKnownLimitRepeatedAdoption pins the second known limit
// (offer_pairing.go, "Known limits"): two adoptions of one posted order are
// three UUIDs for one order, which one-to-one pairing cannot express, so
// which two are counted depends on arrival order. Both adoptions come from
// device b here; adopted Offers never pair whichever device sent them.
func TestPairingKnownLimitRepeatedAdoption(t *testing.T) {
	posted := func(f *mergeFixture) {
		f.batch(t, f.a, []ParentRecord{slotted("p", "posted", "BUYING", 5, 2)},
			obsRecord("a-0", "p", 0, 100, 0, "BUYING", "posted"),
			obsRecord("a-1", "p", 1, 150, 5, "BUYING", "fill_change"))
	}
	adopt := func(f *mergeFixture, uuid string, seq int64) {
		f.batch(t, f.b, []ParentRecord{slotted(uuid, "adopted", "BUYING", 10, 2)},
			obsRecord("b-"+uuid, uuid, seq, 200+seq, 10, "BUYING", "snapshot"))
	}

	t.Run("posted first", func(t *testing.T) {
		f := newMergeFixture(t)
		posted(f)
		adopt(f, "d1", 0)
		adopt(f, "d2", 0)
		if p, dup := f.pairingOf(t, "d1"); p != PairingPaired || dup != "p" {
			t.Fatalf("d1 = %s/%q, want paired with p", p, dup)
		}
		if got := countedUUIDs(t, f); !reflect.DeepEqual(got, []string{"d2", "p"}) {
			t.Fatalf("counted = %v, want d2 and p", got)
		}
	})
	t.Run("adoptions first", func(t *testing.T) {
		f := newMergeFixture(t)
		adopt(f, "d1", 0)
		adopt(f, "d2", 0)
		posted(f)
		if p, _ := f.pairingOf(t, "p"); p != PairingAmbiguous {
			t.Fatalf("p = %s, want ambiguous", p)
		}
		if got := countedUUIDs(t, f); !reflect.DeepEqual(got, []string{"d1", "d2"}) {
			t.Fatalf("counted = %v, want d1 and d2", got)
		}
	})
}

// TestPairingIsOneToOneAndPermanent: an Offer already in a pair is no
// candidate for another, whichever side of the pair it is on.
func TestPairingIsOneToOneAndPermanent(t *testing.T) {
	f := newMergeFixture(t)
	f.merge(t, f.a, slotted("p1", "posted", "BUYING", 0, 5))
	f.merge(t, f.b, slotted("d1", "adopted", "BUYING", 10, 5))
	if p, dup := f.pairingOf(t, "d1"); p != "paired" || dup != "p1" {
		t.Fatalf("d1 = %s/%q", p, dup)
	}
	// p1 is now a counted Offer with a duplicate; d1 is a duplicate.
	f.merge(t, f.b, slotted("d2", "adopted", "BUYING", 20, 5))
	f.merge(t, f.a, slotted("p2", "posted", "BUYING", 0, 5))
	if p, _ := f.pairingOf(t, "d2"); p != "none" {
		t.Errorf("d2 = %s, want none: its only candidate already has a duplicate", p)
	}
	// p2 has exactly one unpaired adopted candidate left: d2.
	if p, dup := f.pairingOf(t, "p2"); p != "paired" || dup != "d2" {
		t.Errorf("p2 = %s/%q, want paired with the remaining adopted Offer", p, dup)
	}
	// A pairing never moves, even under a replayed Parent.
	f.merge(t, f.b, slotted("d1", "adopted", "BUYING", 10, 5))
	if p, dup := f.pairingOf(t, "d1"); p != "paired" || dup != "p1" {
		t.Fatalf("d1 after replay = %s/%q", p, dup)
	}
}

// TestPairingAmbiguousCandidatesAreRetainedUnresolved: a posted Offer that
// two adopted Offers could each duplicate is marked ambiguous rather than
// guessed; every Observation naming it is retained as ambiguous_duplicate and
// none advances or departs anything.
func TestPairingAmbiguousCandidatesAreRetainedUnresolved(t *testing.T) {
	f := newMergeFixture(t)
	f.merge(t, f.b, slotted("d1", "adopted", "BUYING", 10, 6), slotted("d2", "adopted", "BUYING", 20, 6))
	res, err := portfolioOf(t, f.u).Offers().MergeObservationBatch(context.Background(), f.a,
		[]ParentRecord{slotted("p", "posted", "BUYING", 5, 6)},
		[]ObservationRecord{
			obsRecord("a-0", "p", 0, 100, 0, "BUYING", "posted"),
			obsRecord("a-1", "p", 1, 200, 5, "BUYING", "fill_change"),
		}, 2_000)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.ParentReasons, []string{""}) {
		t.Fatalf("ParentReasons = %v, want the Parent accepted", res.ParentReasons)
	}
	for _, o := range res.Outcomes {
		if o.Disposition != ObservationUnresolved || o.Reason != UnresolvedAmbiguousDuplicate {
			t.Fatalf("outcome = %+v, want unresolved ambiguous_duplicate", o)
		}
	}
	if p, dup := f.pairingOf(t, "p"); p != "ambiguous" || dup != "" {
		t.Fatalf("p = %s/%q, want ambiguous with no target", p, dup)
	}
	for _, uuid := range []string{"d1", "d2"} {
		if p, _ := f.pairingOf(t, uuid); p != "none" {
			t.Errorf("%s = %s, want untouched", uuid, p)
		}
	}
	// Later evidence for it stays unresolved, including a departure.
	out := f.batch(t, f.a, nil,
		obsRecord("a-2", "p", 2, 300, 8, "BUYING", "fill_change"),
		departedRecord("a-3", "p", 3, 400, "BUYING", true))
	for _, o := range out {
		if o.Disposition != ObservationUnresolved || o.Reason != UnresolvedAmbiguousDuplicate {
			t.Fatalf("later outcome = %+v", o)
		}
	}
	if o := f.rawOffer(t, "p"); o.QtyFilled != 5 || o.Departed {
		t.Fatalf("ambiguous row = %+v, want only its Parent's facts", o)
	}
	if got := countedUUIDs(t, f); len(got) != 2 {
		t.Fatalf("counted = %v, want only the two adopted Offers", got)
	}
	if got := occupantsOf(t, f, 6); len(got) != 2 {
		t.Fatalf("slot 6 = %v, want the ambiguous Offer excluded", got)
	}
	// A retry is answered from the stored verdict.
	again := f.batch(t, f.a, nil, obsRecord("a-2", "p", 2, 300, 8, "BUYING", "fill_change"))
	if again[0].Disposition != ObservationUnresolved || again[0].Reason != UnresolvedAmbiguousDuplicate {
		t.Fatalf("retry = %+v", again[0])
	}
}

// TestPairingIsScopedToTheAccount: Bob's identical adopted Offer in the same
// slot is never a candidate for Alice's posted one.
func TestPairingIsScopedToTheAccount(t *testing.T) {
	f := newMergeFixture(t)
	bob := newTestAccount(t, f.j, "bob")
	markVerifiedActive(t, f.j, "bob")
	bobSession := authenticatedSession(t, f.j, "bob", "bob-device")
	bobWriter := ParentWriter{SessionID: bobSession.Session.ID, DeviceID: "bob-device"}
	if _, err := portfolioOf(t, bob).Offers().MergeParents(context.Background(), bobWriter,
		[]ParentRecord{slotted("d", "adopted", "BUYING", 10, 7)}, 2_000); err != nil {
		t.Fatal(err)
	}
	f.merge(t, f.a, slotted("p", "posted", "BUYING", 0, 7))
	if p, _ := f.pairingOf(t, "p"); p != "none" {
		t.Fatalf("Alice's Offer paired across Accounts: %s", p)
	}
	// Alice's own adopted Offer pairs with her posted one, not with Bob's.
	f.merge(t, f.b, slotted("d", "adopted", "BUYING", 10, 7))
	if p, dup := f.pairingOf(t, "d"); p != "paired" || dup != "p" {
		t.Fatalf("Alice's adopted Offer = %s/%q", p, dup)
	}
	var bobPairing string
	if err := f.j.db.QueryRow(`SELECT pairing FROM ge_offers WHERE user_id = 'bob' AND uuid = 'd'`).Scan(&bobPairing); err != nil || bobPairing != "none" {
		t.Fatalf("Bob's Offer pairing = %q (%v)", bobPairing, err)
	}
}

// Two Characters of one Account can place the same order in the same slot.
// Only evidence from the same Character can establish a duplicate pair.
func TestPairingIsScopedToTheCharacter(t *testing.T) {
	f := newMergeFixture(t)
	main := portfolioOf(t, f.u)
	alt := characterPortfolio(t, f.u, "alice-alt")
	posted := slotted("alt-posted", "posted", "BUYING", 0, 7)
	if _, err := alt.Offers().MergeParents(context.Background(), f.a, []ParentRecord{posted}, 2_000); err != nil {
		t.Fatal(err)
	}
	other := slotted("main-adopted", "adopted", "BUYING", 10, 7)
	if _, err := main.Offers().MergeParents(context.Background(), f.b, []ParentRecord{other}, 2_000); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ character, uuid string }{
		{"alice-main", "main-adopted"}, {"alice-alt", "alt-posted"},
	} {
		var pairing string
		if err := f.j.db.QueryRow(`SELECT pairing FROM ge_offers WHERE user_id='alice' AND character_id=? AND uuid=?`, tc.character, tc.uuid).Scan(&pairing); err != nil || pairing != "none" {
			t.Fatalf("%s/%s pairing = %q (%v), want none", tc.character, tc.uuid, pairing, err)
		}
	}
	match := slotted("alt-adopted", "adopted", "BUYING", 10, 7)
	if _, err := alt.Offers().MergeParents(context.Background(), f.b, []ParentRecord{match}, 2_000); err != nil {
		t.Fatal(err)
	}
	var pairing, duplicateOf string
	if err := f.j.db.QueryRow(`SELECT pairing, duplicate_of FROM ge_offers WHERE user_id='alice' AND character_id='alice-alt' AND uuid='alt-adopted'`).Scan(&pairing, &duplicateOf); err != nil || pairing != "paired" || duplicateOf != "alt-posted" {
		t.Fatalf("alt adoption = %q/%q (%v), want pair with alt-posted", pairing, duplicateOf, err)
	}
	if err := f.j.db.QueryRow(`SELECT pairing FROM ge_offers WHERE user_id='alice' AND character_id='alice-main' AND uuid='main-adopted'`).Scan(&pairing); err != nil || pairing != "none" {
		t.Fatalf("main adoption pairing = %q (%v), want none", pairing, err)
	}
}

// TestPairingDecisionBackfillSkipsDuplicates: a Decision attaches to the
// counted Offer, never to a duplicate of it -- whether the link is made by the
// upload that establishes the counted Offer or asked for afterwards.
func TestPairingDecisionBackfillSkipsDuplicates(t *testing.T) {
	f := newMergeFixture(t)
	runID := mustRecordRecommendation(t, f.u, mkRun(1_000))
	if err := portfolioOf(t, f.u).InsertDecision(mkDecision(runID, 561, "accept")); err != nil {
		t.Fatal(err)
	}
	f.merge(t, f.a, slotted("p", "posted", "BUYING", 0, 0))
	f.merge(t, f.b, slotted("d", "adopted", "BUYING", 10, 0))
	if got := linkedOfferUUID(t, f.u); got != "p" {
		t.Fatalf("Decision linked to %q, want the counted Offer p", got)
	}
	if updated, err := backfill(t, f.u, 561, "d"); err != nil || updated {
		t.Fatalf("backfill onto a duplicate = %v (%v), want refused", updated, err)
	}
}
