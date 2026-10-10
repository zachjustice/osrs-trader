package journal

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"runtime"
	"sort"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/tradelog/matching"
)

// offer_order_property_test.go is issue #123's order-independence property,
// the epic's central proof: one physical history, observed by two Linked
// devices of one Account and cut into upload batches, is delivered in many
// orders. Every order must leave the same merged progress, outcomes,
// departures, occupancy, Flip totals and unresolved set. Only which UUID of
// the adopted/posted pair is the counted one may differ.

// deliveryBatch is one upload: the device that sent it and its envelope.
type deliveryBatch struct {
	name         string
	device       string // "a" or "b"
	parents      []ParentRecord
	observations []ObservationRecord
}

// physicalHistory is the shared timeline. Device A posts buy "cr" in slot 3
// and uploads it open, posts buy "pa" in slot 0, sees cr fill, finish and be
// collected and pa fill to 30, then crashes with everything but its first
// batch queued. Device B logs in: slot 3 is empty, so it reports cr's
// departure; slot 0 holds an order it cannot continue, so it adopts it as
// "db" at 40, sees it finish and be collected, sells into slot 2 ("sb") until
// it cancels at 150, and leaves a buy ("ob") open in slot 5.
//
// Separately, A sees a buy of another item ("pc", slot 6) fill and be
// collected, all in one batch; an identical order is later placed outside
// the Plugin and B, logging in, finds it complete in slot 6 and adopts it as
// "dc". A's own departure proves pc left before that login, so the two are
// different orders whichever batch arrives first. pc's posted and departed
// Observations share one batch deliberately, as do pe's posted and progress
// Observations below: the posting device's evidence in a later batch than
// the adoption is offer_pairing.go's first known limit, pinned separately by
// TestPairingKnownLimitPosterEvidenceAfterAdoption. For the same reason no
// ambiguous candidate set is built here; see
// TestPairingKnownLimitLateCandidateAfterAdoption. DF0 and DF1 exercise a
// Parent-only adoption: DF0 establishes the adopted Offer at zero progress,
// and DF1 advances that Parent to 50 without any Observation. Its pairing
// still uses the progress first established by DF0.
//
// Last, B finds a law rune buy in slot 7 at 20 and uploads it as "de" only
// once it has reached 60, with both Observations in that batch, while A
// reports its own identical buy "pe" at 30. A saw pe further along than B
// first saw de, so they are different orders: the adopted batch's own first
// Observation, not its later Parent, decides that whichever arrives first.
//
// The batches add a lost-response retry (A2r), a stale Parent with a retried
// event (B5), an identity contradiction (A4's second Parent for pa, which
// taints that batch's pa Observation) and a progress contradiction (B4's
// SOLD event against the batch's own CANCELLED_SELL Parent). Both
// contradictions are against facts in the same envelope, so they are
// contradictions whatever arrives first.
func physicalHistory() []deliveryBatch {
	buy := func(uuid, origin, state string, filled, slot int64, opts ...func(*ParentRecord)) ParentRecord {
		p := slotted(uuid, origin, state, filled, slot)
		for _, o := range opts {
			o(&p)
		}
		return p
	}
	posted := func(ms int64) func(*ParentRecord) { return func(p *ParentRecord) { p.PostedAtMs = i64(ms) } }
	done := func(ms int64) func(*ParentRecord) { return func(p *ParentRecord) { p.CompletedAtMs = i64(ms) } }
	spent := func(gp int64) func(*ParentRecord) { return func(p *ParentRecord) { p.Spent = i64(gp) } }
	sell := func(p *ParentRecord) { p.IsBuy, p.Price, p.QtyTotal = false, 160, 200 }
	cosmic := func(p *ParentRecord) { p.ItemID, p.ItemName = 564, "Cosmic rune" }
	law := func(p *ParentRecord) { p.ItemID, p.ItemName = 563, "Law rune" }
	nature := func(p *ParentRecord) { p.ItemID, p.ItemName = 561, "Nature rune" }
	withSpent := func(o ObservationRecord, gp int64) ObservationRecord { o.Spent = i64(gp); return o }

	a2 := deliveryBatch{"A2", "a",
		[]ParentRecord{buy("pa", "posted", "BUYING", 0, 0, posted(150))},
		[]ObservationRecord{obsRecord("a-pa-0", "pa", 0, 150, 0, "BUYING", "posted")}}
	a2r := a2
	a2r.name = "A2r"
	wrongPa := buy("pa", "posted", "BUYING", 30, 0, posted(150), spent(4350))
	wrongPa.Price = 1

	return []deliveryBatch{
		{"A1", "a",
			[]ParentRecord{buy("cr", "posted", "BUYING", 0, 3, posted(100))},
			[]ObservationRecord{obsRecord("a-cr-0", "cr", 0, 100, 0, "BUYING", "posted")}},
		a2, a2r,
		{"A3", "a",
			[]ParentRecord{buy("cr", "posted", "BOUGHT", 100, 3, posted(100), done(400), spent(14500))},
			[]ObservationRecord{
				withSpent(obsRecord("a-cr-1", "cr", 1, 300, 60, "BUYING", "fill_change"), 8700),
				withSpent(obsRecord("a-cr-2", "cr", 2, 400, 100, "BOUGHT", "terminal"), 14500),
				departedRecord("a-cr-3", "cr", 3, 450, "BOUGHT", true),
			}},
		{"A4", "a",
			[]ParentRecord{buy("pa", "posted", "BUYING", 30, 0, posted(150), spent(4350)), wrongPa},
			[]ObservationRecord{withSpent(obsRecord("a-pa-1", "pa", 1, 500, 30, "BUYING", "fill_change"), 4350)}},
		{"B0", "b",
			[]ParentRecord{buy("cr", "posted", "BUYING", 0, 3, posted(100))},
			[]ObservationRecord{departedRecord("b-cr-0", "cr", 0, 1000, "BUYING", true)}},
		{"B1", "b",
			[]ParentRecord{buy("db", "adopted", "BUYING", 40, 0, spent(5800))},
			[]ObservationRecord{withSpent(obsRecord("b-db-0", "db", 0, 1000, 40, "BUYING", "snapshot"), 5800)}},
		{"B2", "b",
			[]ParentRecord{buy("db", "adopted", "BOUGHT", 100, 0, done(2000), spent(14500))},
			[]ObservationRecord{
				withSpent(obsRecord("b-db-1", "db", 1, 2000, 100, "BOUGHT", "terminal"), 14500),
				withSpent(departedRecord("b-db-2", "db", 2, 2100, "BOUGHT", false), 14500),
			}},
		{"B3", "b",
			[]ParentRecord{buy("sb", "posted", "SELLING", 0, 2, sell, posted(2200))},
			[]ObservationRecord{obsRecord("b-sb-0", "sb", 0, 2200, 0, "SELLING", "posted")}},
		{"B4", "b",
			[]ParentRecord{buy("sb", "posted", "CANCELLED_SELL", 150, 2, sell, posted(2200), done(3000), spent(24000))},
			[]ObservationRecord{
				withSpent(obsRecord("b-sb-1", "sb", 1, 2500, 150, "SELLING", "fill_change"), 24000),
				withSpent(obsRecord("b-sb-2", "sb", 2, 3000, 150, "CANCELLED_SELL", "terminal"), 24000),
				withSpent(obsRecord("b-sb-x", "sb", 3, 3001, 200, "SOLD", "terminal"), 32000),
				departedRecord("b-sb-3", "sb", 4, 3100, "CANCELLED_SELL", true),
			}},
		{"B5", "b",
			[]ParentRecord{buy("db", "adopted", "BUYING", 40, 0, spent(5800))},
			[]ObservationRecord{withSpent(obsRecord("b-db-0", "db", 0, 1000, 40, "BUYING", "snapshot"), 5800)}},
		{"A5", "a",
			[]ParentRecord{buy("pc", "posted", "BOUGHT", 100, 6, cosmic, posted(600), done(700), spent(14500))},
			[]ObservationRecord{
				obsRecord("a-pc-0", "pc", 0, 600, 0, "BUYING", "posted"),
				withSpent(obsRecord("a-pc-1", "pc", 1, 700, 100, "BOUGHT", "terminal"), 14500),
				withSpent(departedRecord("a-pc-2", "pc", 2, 800, "BOUGHT", false), 14500),
			}},
		{"B7", "b",
			[]ParentRecord{buy("dc", "adopted", "BOUGHT", 100, 6, cosmic, done(1000), spent(14500))},
			[]ObservationRecord{withSpent(obsRecord("b-dc-0", "dc", 0, 1000, 100, "BOUGHT", "snapshot"), 14500)}},
		{"A6", "a",
			[]ParentRecord{buy("pe", "posted", "BUYING", 30, 7, law, posted(3400), spent(4350))},
			[]ObservationRecord{
				obsRecord("a-pe-0", "pe", 0, 3400, 0, "BUYING", "posted"),
				withSpent(obsRecord("a-pe-1", "pe", 1, 3500, 30, "BUYING", "fill_change"), 4350),
			}},
		{"B8", "b",
			[]ParentRecord{buy("de", "adopted", "BUYING", 60, 7, law, spent(8700))},
			[]ObservationRecord{
				withSpent(obsRecord("b-de-0", "de", 0, 3600, 20, "BUYING", "snapshot"), 2900),
				withSpent(obsRecord("b-de-1", "de", 1, 3700, 60, "BUYING", "fill_change"), 8700),
			}},
		{"DF0", "b", []ParentRecord{buy("df", "adopted", "BUYING", 0, 4, nature)}, nil},
		{"DF1", "b", []ParentRecord{buy("df", "adopted", "BUYING", 50, 4, nature)}, nil},
		{"A7", "a", []ParentRecord{buy("pf", "posted", "BUYING", 30, 4, nature, posted(3800))}, nil},
		{"B6", "b",
			[]ParentRecord{buy("ob", "posted", "BUYING", 20, 5, posted(3200), spent(2900))},
			[]ObservationRecord{
				obsRecord("b-ob-0", "ob", 0, 3200, 0, "BUYING", "posted"),
				withSpent(obsRecord("b-ob-1", "ob", 1, 3300, 20, "BUYING", "fill_change"), 2900),
			}},
	}
}

// physicalOrder names the order each UUID records: pa and db are one.
var physicalOrder = map[string]string{"cr": "cr", "pa": "X", "db": "X", "sb": "sb", "ob": "ob", "pc": "pc", "dc": "dc", "pe": "pe", "de": "de", "df": "df", "pf": "pf"}

// orderOutcome is everything a delivery order must not change.
type orderOutcome struct {
	Offers     map[string]Offer // physical order -> counted row, UUID and receipt stamp cleared
	Occupancy  [][]string
	Totals     matching.Totals
	Unmatched  [2]int64 // unmatched buy and sell quantity
	Unresolved map[string]string
}

func deliverInOrder(t *testing.T, f *mergeFixture, batches []deliveryBatch, order []int) orderOutcome {
	t.Helper()
	// Reuse the schema and authenticated devices, but start every permutation
	// with an empty offer history. Deleting all Offers also cascades their
	// Observations, including unresolved evidence and retry identities. Each
	// batch still runs and commits through the production merge transaction.
	if _, err := f.j.db.Exec(`DELETE FROM ge_offers WHERE user_id = 'alice'`); err != nil {
		t.Fatalf("clear offer history: %v", err)
	}
	for _, idx := range order {
		b := batches[idx]
		w := f.a
		if b.device == "b" {
			w = f.b
		}
		res, err := f.u.Offers().MergeObservationBatch(context.Background(), w, b.parents, b.observations, 5_000)
		if err != nil {
			t.Fatalf("order %v batch %s: %v", order, b.name, err)
		}
		for i, o := range res.Outcomes {
			if o.Disposition == ObservationRejected {
				t.Fatalf("order %v batch %s rejected %s: %s", order, b.name, b.observations[i].EventID, o.Reason)
			}
		}
	}

	out := orderOutcome{Offers: map[string]Offer{}, Unresolved: map[string]string{}}
	counted, err := f.u.Offers().AllOffers()
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]matching.OfferRow, 0, len(counted))
	for _, o := range counted {
		label := physicalOrder[o.UUID]
		if _, twice := out.Offers[label]; twice {
			t.Fatalf("order %v counts physical order %s twice", order, label)
		}
		rows = append(rows, matching.OfferRow{UUID: label, ItemID: int(o.ItemID), ItemName: o.ItemName, IsBuy: o.IsBuy,
			Price: o.Price, QtyFilled: o.QtyFilled, State: o.State,
			CompletedAtMs: o.CompletedAtMs, PostedAtMs: o.PostedAtMs, Spent: o.Spent})
		o.UUID, o.ImportedAtMs = label, 0
		if label == "X" {
			o.Origin = "" // which UUID of the pair is counted may differ
		}
		out.Offers[label] = o
	}

	// The uncounted UUID of the pair is a duplicate of the counted one.
	countedX := map[bool]string{true: "pa", false: "db"}[f.rawOffer(t, "pa").Pairing == PairingNone]
	dupX := map[string]string{"pa": "db", "db": "pa"}[countedX]
	if p, dup := f.pairingOf(t, dupX); p != PairingPaired || dup != countedX {
		t.Fatalf("order %v: %s = %s/%q, want the duplicate of %s", order, dupX, p, dup, countedX)
	}

	slots, err := f.u.Offers().SlotOccupants()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range slots {
		labels := []string{}
		for _, o := range s {
			labels = append(labels, physicalOrder[o.UUID])
		}
		sort.Strings(labels)
		out.Occupancy = append(out.Occupancy, labels)
	}

	result := matching.MatchOffers(rows, nil, nil, matching.DefaultTaxRules)
	out.Totals = matching.Summarize(result.Lots).Totals
	for _, u := range result.UnmatchedBuys {
		out.Unmatched[0] += u.Qty
	}
	for _, u := range result.UnmatchedSells {
		out.Unmatched[1] += u.Qty
	}

	for id, r := range f.observationRows(t, "alice") {
		if r.Reason != "" {
			out.Unresolved[id] = r.Reason
		}
	}
	return out
}

// TestOfferEvidenceIsOrderIndependentAcrossDevices delivers physicalHistory
// in its natural order, reversed, and a seeded sample of other permutations.
func TestOfferEvidenceIsOrderIndependentAcrossDevices(t *testing.T) {
	batches := physicalHistory()
	natural := make([]int, len(batches))
	reversed := make([]int, len(batches))
	for i := range natural {
		natural[i], reversed[len(batches)-1-i] = i, i
	}
	orders := [][]int{keepAdoptionOrder(batches, natural), keepAdoptionOrder(batches, reversed)}
	samples := 500
	if testing.Short() {
		samples = 20
	}
	rng := rand.New(rand.NewSource(123))
	for range samples {
		orders = append(orders, keepAdoptionOrder(batches, rng.Perm(len(batches))))
	}

	f := newMergeFixture(t)
	want := deliverInOrder(t, f, batches, orders[0])

	// Pin the natural order's result itself, so agreement is agreement on
	// the right answer.
	x := want.Offers["X"]
	if x.State != "BOUGHT" || x.QtyFilled != 100 || *x.Spent != 14500 || *x.CompletedAtMs != 2000 ||
		*x.PostedAtMs != 150 || !x.Departed || *x.Slot != 0 {
		t.Fatalf("adopted/posted pair = %+v, want one terminal, fully filled, departed order", x)
	}
	if cr := want.Offers["cr"]; cr.State != "BOUGHT" || cr.QtyFilled != 100 || !cr.Departed {
		t.Fatalf("crash-and-return order = %+v", cr)
	}
	if sb := want.Offers["sb"]; sb.State != "CANCELLED_SELL" || sb.QtyFilled != 150 || !sb.Departed {
		t.Fatalf("sell = %+v", sb)
	}
	for _, uuid := range []string{"pc", "dc"} {
		if o, ok := want.Offers[uuid]; !ok || o.State != "BOUGHT" || o.QtyFilled != 100 || o.Departed != (uuid == "pc") {
			t.Fatalf("%s = %+v (counted %v), want its own counted order", uuid, o, ok)
		}
	}
	for _, uuid := range []string{"pe", "de", "df", "pf"} {
		if o, ok := want.Offers[uuid]; !ok || o.State != "BUYING" {
			t.Fatalf("%s = %+v (counted %v), want its own counted order", uuid, o, ok)
		}
	}
	if !reflect.DeepEqual(want.Occupancy, [][]string{{}, {}, {}, {}, {"df", "pf"}, {"ob"}, {"dc"}, {"de", "pe"}}) {
		t.Fatalf("occupancy = %v, want the open buys and the uncollected adoption", want.Occupancy)
	}
	// The cancelled sell of 150 consumes cr's 100 and 50 of the pair's 100,
	// which counts once: the other 50 stay unmatched, as do both cosmic
	// buys (open ob never takes part in FIFO).
	if want.Totals.Qty != 150 || want.Totals.LotCount != 2 || want.Unmatched != [2]int64{250, 0} {
		t.Fatalf("flip totals = %+v unmatched %v", want.Totals, want.Unmatched)
	}
	if !reflect.DeepEqual(want.Unresolved, map[string]string{
		"a-pa-1": UnresolvedIdentityMismatch, "b-sb-x": UnresolvedInconsistentProgress,
	}) {
		t.Fatalf("unresolved = %v", want.Unresolved)
	}

	// Two independent file-backed journals let hosted runners use both CPUs
	// without creating a database (and retaining its pool) for every order.
	// Each worker resets only its own history; all permutations and production
	// transaction boundaries are retained. Respect a single-CPU environment and
	// testing's -parallel limit rather than starting unbounded goroutines.
	workers := min(2, runtime.GOMAXPROCS(0))
	for worker := range workers {
		t.Run(fmt.Sprintf("worker-%d", worker), func(t *testing.T) {
			t.Parallel()
			f := newMergeFixture(t)
			for idx := worker + 1; idx < len(orders); idx += workers {
				order := orders[idx]
				got := deliverInOrder(t, f, batches, order)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("order %v diverged:\n got %s\nwant %s", order, describe(got), describe(want))
				}
			}
		})
	}
}

// keepAdoptionOrder returns order with batch DF0 (the Parent establishing
// adopted Offer df) delivered before DF1 (its later advance), swapping their
// positions when they are not.
func keepAdoptionOrder(batches []deliveryBatch, order []int) []int {
	out := append([]int(nil), order...)
	at0, at1 := -1, -1
	for pos, idx := range out {
		switch batches[idx].name {
		case "DF0":
			at0 = pos
		case "DF1":
			at1 = pos
		}
	}
	if at0 > at1 {
		out[at0], out[at1] = out[at1], out[at0]
	}
	return out
}

func describe(o orderOutcome) string {
	s := ""
	labels := make([]string, 0, len(o.Offers))
	for l := range o.Offers {
		labels = append(labels, l)
	}
	sort.Strings(labels)
	for _, l := range labels {
		r := o.Offers[l]
		s += fmt.Sprintf("%s:%s/%d dep=%v; ", l, r.State, r.QtyFilled, r.Departed)
	}
	return fmt.Sprintf("%s occ=%v totals=%+v unmatched=%v unresolved=%v", s, o.Occupancy, o.Totals, o.Unmatched, o.Unresolved)
}
