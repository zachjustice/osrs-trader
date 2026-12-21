package backtest

import (
	"reflect"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// rerankReplay replays the personal fixture's one decision under exp from
// ctx, exporting the decision.
func rerankReplay(t *testing.T, items []itemSeries, cfg *config.Config, ctx *PersonalContext, exp evaluate.Experiment) DecisionRecord {
	t.Helper()
	grid, err := controlledGrid(Schedule{Decisions: []int64{personalDecision}, CutoffTS: personalCutoff},
		personalDecision-int64(evaluate.LookbackHours*3600), personalCutoff, nil)
	if err != nil {
		t.Fatal(err)
	}
	admitted := func(int64) []DecisionItem {
		rows := make([]DecisionItem, len(items))
		for i, it := range items {
			rows[i] = DecisionItem{ItemID: it.Meta.ID, Admission: AdmissionAdmitted}
		}
		return rows
	}
	res, _, err := replayOnGridPortfolio(items, cfg, grid, false, "", exp, true, nil, nil, len(items),
		&dbEvidence{admissionAt: admitted, personal: ctx})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Decisions) != 1 {
		t.Fatalf("%d decisions exported, want 1", len(res.Decisions))
	}
	return res.Decisions[0]
}

// TestReplayLiveRerankExportsItsAllocation: under live-rerank a decision
// allocates exactly what evaluate.AllocatePersonalExperiment allocates for
// the same Evaluations and Personal context, each allocated row carries the
// plan it placed, and the Capacity reasons sit on exactly the rows a
// Personal constraint shrank or left out -- never on a rejected or
// ineligible row. The control exports neither and allocates as before.
func TestReplayLiveRerankExportsItsAllocation(t *testing.T) {
	items, cfg := personalFixture(t)
	exp, err := evaluate.NewExperiment("live-rerank", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := &PersonalContext{Gold: 3_000_000, Slots: 4, Holdings: []ContextHolding{{ItemID: personalHeldItem, Units: 10}}}

	control := rerankReplay(t, items, cfg, ctx, evaluate.Experiment{})
	controlAllocated, _ := orders(control)
	if len(controlAllocated) == 0 {
		t.Fatal("the control allocates nothing from this context, so the fixture proves nothing")
	}
	for _, row := range control.Items {
		if row.CapacityReasons != nil || row.Plan != nil {
			t.Errorf("control row %d reports capacity %v plan %+v", row.ItemID, row.CapacityReasons, row.Plan)
		}
	}

	d := rerankReplay(t, items, cfg, ctx, exp)
	var evals []evaluate.Evaluation
	for i := range items {
		if ev, ok := evaluateAt(&items[i], personalDecision, cfg, exp); ok {
			evals = append(evals, ev)
		}
	}
	live := evaluate.PersonalContext{Gold: ctx.Gold, Slots: ctx.Slots, Holdings: map[int64]int64{personalHeldItem: 10},
		ActiveOffers: map[int64]struct{}{}, RecentBuys: map[int64]int64{}}
	want := evaluate.AllocatePersonalExperiment(exp, evals, evaluate.ConfigProfile(cfg), live)
	if len(want.Capacity) == 0 {
		t.Fatal("no Personal constraint binds at this context, so the fixture proves nothing")
	}

	var spent int64
	allocated := 0
	for _, row := range d.Items {
		if reasons, ok := want.Capacity[row.ItemID]; !reflect.DeepEqual(row.CapacityReasons, reasons) || ok != (row.CapacityReasons != nil) {
			t.Errorf("item %d: capacity_reasons %v, want %v", row.ItemID, row.CapacityReasons, reasons)
		}
		if row.CapacityReasons != nil && (row.Evaluation != "quoted" || row.Allocation == AllocationIneligible) {
			t.Errorf("item %d: Capacity reasons %v on a %s/%s row", row.ItemID, row.CapacityReasons, row.Evaluation, row.Allocation)
		}
		if row.Allocation != "allocated" {
			if row.Plan != nil {
				t.Errorf("item %d: plan %+v on an unallocated row", row.ItemID, row.Plan)
			}
			if row.Allocation == "not-allocated" && row.CapacityReasons == nil {
				t.Errorf("item %d: quoted, eligible and not allocated with no Capacity reason", row.ItemID)
			}
			continue
		}
		allocated++
		p := row.Plan
		if p == nil {
			t.Fatalf("item %d: allocated with no plan", row.ItemID)
		}
		if p.Pick < 1 || p.Pick > len(want.Picks) {
			t.Fatalf("item %d: pick %d of %d", row.ItemID, p.Pick, len(want.Picks))
		}
		pick := want.Picks[p.Pick-1]
		q := pick.Quote
		if pick.Eval.Item.ID != row.ItemID || p.Qty != q.Qty || p.FullQty != pick.Eval.Best.Qty || p.Qty != row.Outcome.Qty ||
			p.EProfit != q.EProfit() || p.SlotHours != q.SlotHours() || p.Score != q.Score() {
			t.Errorf("item %d: plan %+v outcome qty %d, want pick %d (item %d) qty %d of %d", row.ItemID, p, row.Outcome.Qty,
				p.Pick, pick.Eval.Item.ID, q.Qty, pick.Eval.Best.Qty)
		}
		if (p.Qty < p.FullQty) != (row.CapacityReasons != nil) {
			t.Errorf("item %d: placed %d of %d with Capacity reasons %v", row.ItemID, p.Qty, p.FullQty, row.CapacityReasons)
		}
		// Priced from the exported Offer itself, never the allocator's Quote,
		// so an export at the wrong side's price or size shows here.
		spent += int64(row.Outcome.Buy) * int64(row.Outcome.Qty)
	}
	if allocated != len(want.Picks) || allocated > ctx.Slots {
		t.Errorf("allocated %d (want %d) in %d Slots", allocated, len(want.Picks), ctx.Slots)
	}
	// The four Offers this fixture exports: 49,355 of 554 at 4 gp and of 555
	// at 5 gp, one 562 at 104 gp and 15,973 of 12934 at 160 gp.
	if want := int64(4*49_355 + 5*49_355 + 104 + 160*15_973); spent != want || spent > ctx.Gold {
		t.Errorf("exported Offers cost %d gp, want %d within %d", spent, want, ctx.Gold)
	}
}

// TestReplayFeasibleAlternativesExportsTheAlternativePlaced: under
// feasible-alternatives a decision allocates what
// evaluate.AllocatePersonalExperiment allocates for the same Evaluations
// and Personal context, and each allocated row names the rank of the
// retained alternative it placed, with that alternative's prices.
func TestReplayFeasibleAlternativesExportsTheAlternativePlaced(t *testing.T) {
	items, cfg := personalFixture(t)
	exp, err := evaluate.NewExperiment("feasible-alternatives", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := &PersonalContext{Gold: 3_000_000, Slots: 4, Holdings: []ContextHolding{{ItemID: personalHeldItem, Units: 10}}}
	d := rerankReplay(t, items, cfg, ctx, exp)

	var evals []evaluate.Evaluation
	for i := range items {
		if ev, ok := evaluateAt(&items[i], personalDecision, cfg, exp); ok {
			evals = append(evals, ev)
		}
	}
	live := evaluate.PersonalContext{Gold: ctx.Gold, Slots: ctx.Slots, Holdings: map[int64]int64{personalHeldItem: 10},
		ActiveOffers: map[int64]struct{}{}, RecentBuys: map[int64]int64{}}
	want := evaluate.AllocatePersonalExperiment(exp, evals, evaluate.ConfigProfile(cfg), live)
	if len(want.Picks) == 0 {
		t.Fatal("the experiment allocates nothing from this context, so the fixture proves nothing")
	}
	allocated := 0
	for _, row := range d.Items {
		if row.Allocation != "allocated" {
			if row.Plan != nil {
				t.Errorf("item %d: plan %+v on an unallocated row", row.ItemID, row.Plan)
			}
			continue
		}
		allocated++
		p := row.Plan
		if p == nil || p.Pick < 1 || p.Pick > len(want.Picks) {
			t.Fatalf("item %d: plan %+v", row.ItemID, p)
		}
		pick := want.Picks[p.Pick-1]
		k := want.Alternative[row.ItemID]
		retained := pick.Eval.Alternatives.Retained
		if pick.Eval.Item.ID != row.ItemID || p.Alternative != k || k < 1 || k > len(retained) ||
			retained[k-1].Quote.Buy != row.Outcome.Buy || retained[k-1].Quote.Sell != row.Outcome.Sell ||
			p.Qty != pick.Quote.Qty || p.Score != pick.Quote.Score() || p.FullQty != pick.Eval.Best.Qty {
			t.Errorf("item %d: plan %+v outcome %+v, want pick %d alternative %d of %d at qty %d",
				row.ItemID, p, row.Outcome, p.Pick, k, len(retained), pick.Quote.Qty)
		}
		if !reflect.DeepEqual(row.CapacityReasons, want.Capacity[row.ItemID]) {
			t.Errorf("item %d: capacity_reasons %v, want %v", row.ItemID, row.CapacityReasons, want.Capacity[row.ItemID])
		}
	}
	if allocated != len(want.Picks) {
		t.Errorf("allocated %d, want %d", allocated, len(want.Picks))
	}
}

// The decision whose item 562 (Chaos rune) history the alternative-order
// test replays: there Evaluate retains two alternatives, both selling at
// 106 gp -- the first bidding 103 gp, the second 102 gp -- each proposing
// the item's 18,000 limit.
const chaosRuneDecision = int64(1787239800)

// chaosRuneAt is item 562's fixture history moved, every bucket by the same
// offset, so that chaosRuneDecision falls on personalDecision.
func chaosRuneAt(t *testing.T, items []itemSeries) itemSeries {
	t.Helper()
	for _, it := range items {
		if it.Meta.ID != personalOpenItem {
			continue
		}
		shift := personalDecision - chaosRuneDecision
		b5 := make([]series.Row, len(it.Buckets5m))
		for i, r := range it.Buckets5m {
			r.Timestamp += shift
			b5[i] = r
		}
		return itemSeries{Meta: it.Meta, Buckets5m: b5}
	}
	t.Fatalf("item %d is not in the fixture", personalOpenItem)
	return itemSeries{}
}

// TestReplayExportsTheAffordableAlternativeOrder: with one Slot and gold
// for at most one unit, feasible-alternatives places the alternative that
// gold affords -- the second bid at 102 gp, the first at 103 gp -- at the
// single unit, and nothing at 101 gp; live-rerank, which only has the first
// bid, places nothing at 102 gp. The plan names the rank placed and the
// outcome the Offer's own price, size, fills and profit.
func TestReplayExportsTheAffordableAlternativeOrder(t *testing.T) {
	items, cfg := personalFixture(t)
	chaos := []itemSeries{chaosRuneAt(t, items)}
	alts, err := evaluate.NewExperiment("feasible-alternatives", nil)
	if err != nil {
		t.Fatal(err)
	}
	live, err := evaluate.NewExperiment("live-rerank", nil)
	if err != nil {
		t.Fatal(err)
	}
	// A sale at 106 gp loses floor(2% of 106) = 2 gp to tax.
	const sell, proceeds = 106, 104
	for _, c := range []struct {
		name string
		exp  evaluate.Experiment
		gold int64
		// rank is the alternative placed; 0 places nothing.
		rank, buy int
	}{
		{"alternatives at 101 gp", alts, 101, 0, 0},
		{"alternatives at 102 gp", alts, 102, 2, 102},
		{"alternatives at 103 gp", alts, 103, 1, 103},
		{"live-rerank at 102 gp", live, 102, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := rerankReplay(t, chaos, cfg, &PersonalContext{Gold: c.gold, Slots: 1}, c.exp)
			row := d.Items[0]
			if row.Evaluation != "quoted" {
				t.Fatalf("item %d %s (%s), want quoted", row.ItemID, row.Evaluation, row.EvaluationReason)
			}
			if c.rank == 0 {
				if row.Allocation != "not-allocated" || row.Plan != nil || row.Outcome != nil {
					t.Errorf("%s with plan %+v outcome %+v, want not-allocated with neither", row.Allocation, row.Plan, row.Outcome)
				}
				return
			}
			p, o := row.Plan, row.Outcome
			if row.Allocation != "allocated" || p == nil || o == nil {
				t.Fatalf("%s with plan %+v outcome %+v, want an allocated Offer", row.Allocation, p, o)
			}
			if p.Alternative != c.rank {
				t.Errorf("plan placed alternative %d, want %d", p.Alternative, c.rank)
			}
			if p.Qty != 1 || o.Qty != 1 {
				t.Errorf("plan qty %d, outcome qty %d of a %d proposal, want the 1 unit %d gp affords", p.Qty, o.Qty, p.FullQty, c.gold)
			}
			if o.Buy != c.buy || o.Sell != sell {
				t.Errorf("Offer buys at %d and sells at %d, want %d and %d", o.Buy, o.Sell, c.buy, sell)
			}
			if o.Bought != 1 || o.Sold != 1 {
				t.Errorf("filled %d bought, %d sold, want 1 and 1", o.Bought, o.Sold)
			}
			if want := float64(proceeds - c.buy); o.PnL != want {
				t.Errorf("profit %v, want %v", o.PnL, want)
			}
		})
	}
}
