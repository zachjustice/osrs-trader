package backtest

import (
	"reflect"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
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
		spent += int64(q.Buy) * int64(q.Qty)
	}
	if allocated != len(want.Picks) || allocated > ctx.Slots || spent > ctx.Gold {
		t.Errorf("allocated %d (want %d) spending %d of %d gold in %d Slots", allocated, len(want.Picks), spent, ctx.Gold, ctx.Slots)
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
