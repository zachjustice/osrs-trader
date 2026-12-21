package main

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// TestExplainJSONReportsEvaluateJointExecution: explain's joint_execution
// object and the objective fields beside it are exactly what Evaluate's
// joint-paths quote reports, and the control carries no such object.
func TestExplainJSONReportsEvaluateJointExecution(t *testing.T) {
	cfg := tickConfig()
	item := evaluate.ItemMeta{ID: freeItemID, Name: "Free", Limit: 10_000}
	in := syntheticSeries(1, 1100)

	control := evaluationToJSON(evaluate.Evaluate(item, in.S5m, in.S1h, nil, cfg, tickNow))
	if control.Best == nil || control.Best.JointExecution != nil {
		t.Fatalf("control best = %+v, want a quote with no joint_execution", control.Best)
	}

	exp, err := evaluate.ParseExperiment("joint-paths")
	if err != nil {
		t.Fatal(err)
	}
	ev := evaluate.EvaluateExperiment(exp, item, in.S5m, in.S1h, nil, cfg, tickNow)
	if ev.Best == nil {
		t.Fatal("joint-paths priced no quote on the synthetic market")
	}
	je := ev.Best.JointExecution()
	got := evaluationToJSON(ev).Best
	j := got.JointExecution
	if je == nil || j == nil {
		t.Fatalf("joint execution: Evaluate %+v, explain %+v", je, j)
	}
	if je.Support.Paths == 0 || je.Bought == 0 {
		t.Fatalf("the synthetic market exercises no paths: %+v", je)
	}
	for _, f := range []struct {
		name          string
		json, evalval float64
	}{
		{"bought", j.Bought, je.Bought}, {"sold", j.Sold, je.Sold}, {"held", j.Held, je.Held},
		{"sold_profit", j.SoldProfit, je.SoldProfit}, {"holding_valuation", j.HoldingValuation, je.HoldingValuation},
		{"economic_profit", j.EconomicProfit, je.EconomicProfit}, {"profit_sd", j.ProfitSD, je.ProfitSD},
		{"profit_lower", j.ProfitLower, je.ProfitLower},
		{"buy_slot_hours", j.BuySlotHours, je.BuySlotH}, {"sell_slot_hours", j.SellSlotHours, je.SellSlotH},
		{"mean_slot_hours", j.MeanSlotHours, je.SlotH}, {"no_buy_share", j.NoBuyShare, je.NoBuyShare},
		{"support.n_eff", j.Support.NEff, je.Support.NEff}, {"support.span_hours", j.Support.SpanHours, je.Support.SpanH},
		{"support.bucket_minutes", j.Support.BucketMinutes, je.Support.BucketH * 60},
		{"e_bought", got.EBought, je.Bought}, {"e_sold", got.ESold, je.Sold},
		{"e_profit", got.EProfit, je.ProfitLower}, {"e_profit_completed", got.EProfitCompleted, je.SoldProfit},
		{"slot_hours", got.SlotHours, je.SlotH}, {"score", got.Score, je.ProfitLower / je.SlotH},
	} {
		if f.json != f.evalval {
			t.Errorf("%s: explain %v, Evaluate %v", f.name, f.json, f.evalval)
		}
	}
	if j.Support.Paths != je.Support.Paths {
		t.Errorf("support.paths: explain %d, Evaluate %d", j.Support.Paths, je.Support.Paths)
	}
}

// TestExplainLiveAllocationReportsEvaluatesPlacedQuote: under live-rerank,
// explain's live_allocation is the placed Quote evaluate's allocation
// returns for the same item and context, every component read at the
// capped size, with the same Capacity reasons; gold capping the order
// shortens its fill time. The control and a rejected item carry none.
func TestExplainLiveAllocationReportsEvaluatesPlacedQuote(t *testing.T) {
	cfg := tickConfig()
	// A sell window the synthetic market's mean reversion fits inside, so
	// the item passes every check and reaches allocation.
	cfg.SellWindowHours = 4
	item := evaluate.ItemMeta{ID: freeItemID, Name: "Free", Limit: 10_000}
	in := syntheticSeries(1, 1100)
	exp, err := evaluate.ParseExperiment("live-rerank")
	if err != nil {
		t.Fatal(err)
	}
	ev := evaluate.EvaluateExperiment(exp, item, in.S5m, in.S1h, nil, cfg, tickNow)
	if ev.Rejected() != nil || ev.Best == nil || ev.Best.Qty < 4 || ev.Best.FillH == nil {
		t.Fatalf("the synthetic market does not quote a resizable order: rejected %v best %+v", ev.Rejected(), ev.Best)
	}
	if got := liveAllocation(evaluate.Experiment{}, evaluate.Evaluate(item, in.S5m, in.S1h, nil, cfg, tickNow), cfg); got != nil {
		t.Errorf("control live_allocation = %+v, want none", got)
	}

	capped := *cfg
	capped.AvailableGold, capped.NSlots = int64(ev.Best.Buy)*int64(ev.Best.Qty)/3, 2
	got := liveAllocation(exp, ev, &capped)
	alloc := evaluate.AllocatePersonalExperiment(exp, []evaluate.Evaluation{ev}, evaluate.ConfigProfile(&capped),
		evaluate.PersonalContext{Gold: capped.AvailableGold, Slots: capped.NSlots})
	if got == nil || got.Placed == nil || len(alloc.Picks) != 1 {
		t.Fatalf("live_allocation = %+v, allocation %+v: want one placed Quote", got, alloc)
	}
	q := alloc.Picks[0].Quote
	if !reflect.DeepEqual(got.Placed, quoteToJSON(&q)) {
		t.Errorf("placed = %+v\nwant evaluate's %+v", got.Placed, quoteToJSON(&q))
	}
	if want := alloc.Capacity[item.ID]; !reflect.DeepEqual(got.CapacityReasons, want) || !reflect.DeepEqual(want, []string{evaluate.CapacityGold}) {
		t.Errorf("capacity_reasons = %v, evaluate %v, want [gold]", got.CapacityReasons, want)
	}
	if got.Gold != capped.AvailableGold || got.Slots != 2 || got.BuyLimit != item.Limit || got.FullQty != ev.Best.Qty {
		t.Errorf("context = %+v", got)
	}
	if got.Placed.Qty >= ev.Best.Qty || *got.Placed.FillH >= *ev.Best.FillH || got.Placed.SlotHours >= ev.Best.SlotHours() {
		t.Errorf("placed qty %d fill_h %v slot_hours %v, want below the proposal's %d, %v, %v",
			got.Placed.Qty, *got.Placed.FillH, got.Placed.SlotHours, ev.Best.Qty, *ev.Best.FillH, ev.Best.SlotHours())
	}

	none := capped
	none.AvailableGold = int64(ev.Best.Buy) - 1
	if got := liveAllocation(exp, ev, &none); got == nil || got.Placed != nil || !reflect.DeepEqual(got.CapacityReasons, []string{evaluate.CapacityGold}) {
		t.Errorf("unaffordable live_allocation = %+v, want nothing placed for gold", got)
	}
	rejected := ev
	rejected.Checks = append([]evaluate.Check{{Name: "coverage", Passed: false}}, ev.Checks...)
	if got := liveAllocation(exp, rejected, &capped); got != nil {
		t.Errorf("rejected item's live_allocation = %+v, want none", got)
	}
}

// TestExplainAlternativesReportEvaluatesSet: under feasible-alternatives,
// explain's alternatives are Evaluate's retained, dominated and infeasible
// plans, the chosen one first and the runner-up second, each with the
// economic components Evaluate computes and its own Quote checks; and its
// live_allocation names the alternative and Capacity reasons the
// experiment's allocation chose for the same gold.
func TestExplainAlternativesReportEvaluatesSet(t *testing.T) {
	cfg := tickConfig()
	cfg.SellWindowHours = 4
	item := evaluate.ItemMeta{ID: freeItemID, Name: "Free", Limit: 10_000}
	in := syntheticSeries(1, 1100)
	exp, err := evaluate.ParseExperiment("feasible-alternatives")
	if err != nil {
		t.Fatal(err)
	}
	ev := evaluate.EvaluateExperiment(exp, item, in.S5m, in.S1h, nil, cfg, tickNow)
	set := ev.Alternatives
	if ev.Rejected() != nil || set == nil || len(set.Retained) < 2 {
		t.Fatalf("the synthetic market keeps no runner-up: rejected %v alternatives %+v", ev.Rejected(), set)
	}
	if got := evaluationToJSON(evaluate.Evaluate(item, in.S5m, in.S1h, nil, cfg, tickNow)); got.Alternatives != nil {
		t.Errorf("control explain reports alternatives %+v", got.Alternatives)
	}

	out := evaluationToJSON(ev)
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Best         jsonBest `json:"best"`
		Alternatives struct {
			PricedPlans int               `json:"priced_plans"`
			Retained    []jsonAlternative `json:"retained"`
			Dominated   []jsonAlternative `json:"dominated"`
			Infeasible  []jsonAlternative `json:"infeasible"`
		} `json:"alternatives"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	a := decoded.Alternatives
	if a.PricedPlans != len(set.Priced) || len(a.Retained) != len(set.Retained) ||
		len(a.Dominated) != len(set.Dominated) || len(a.Infeasible) != len(set.Infeasible) {
		t.Fatalf("explain reports %d priced, %d/%d/%d; Evaluate %d, %d/%d/%d", a.PricedPlans, len(a.Retained), len(a.Dominated),
			len(a.Infeasible), len(set.Priced), len(set.Retained), len(set.Dominated), len(set.Infeasible))
	}
	if !reflect.DeepEqual(*a.Retained[0].Quote, decoded.Best) {
		t.Error("explain's chosen alternative is not its best")
	}
	for i, alt := range a.Retained[:2] {
		want := set.Retained[i]
		q := alt.Quote
		if alt.Rank != i+1 || q.Buy != want.Quote.Buy || q.Sell != want.Quote.Sell || q.Qty != want.Quote.Qty ||
			q.EProfit != want.Quote.EProfit() || q.SlotHours != want.Quote.SlotHours() || q.Score != want.Quote.Score() ||
			q.EBought != want.Quote.Units() || q.ESold != want.Quote.SoldUnits() ||
			alt.Capital != want.Capital() || alt.ResidualHolding != want.ResidualHolding() {
			t.Errorf("alternative %d: explain %+v %+v, Evaluate %+v", i+1, alt, *q, want.Quote)
		}
		if len(alt.Checks) != len(want.Checks) {
			t.Fatalf("alternative %d: %d checks, Evaluate %d", i+1, len(alt.Checks), len(want.Checks))
		}
		for k, c := range want.Checks {
			if got := alt.Checks[k]; got.Name != c.Name || got.Passed != c.Passed || got.Detail != c.Detail {
				t.Errorf("alternative %d check %d: explain %+v, Evaluate %+v", i+1, k, got, c)
			}
		}
	}

	// Too little gold for the chosen plan whole: explain's placed plan,
	// its rank and its Capacity reasons are the allocation's.
	capped := *cfg
	capped.AvailableGold, capped.NSlots = int64(ev.Best.Buy)*int64(ev.Best.Qty)/4, 2
	got := liveAllocation(exp, ev, &capped)
	alloc := evaluate.AllocatePersonalExperiment(exp, []evaluate.Evaluation{ev}, evaluate.ConfigProfile(&capped),
		evaluate.PersonalContext{Gold: capped.AvailableGold, Slots: capped.NSlots})
	if got == nil || got.Placed == nil || len(alloc.Picks) != 1 {
		t.Fatalf("live_allocation = %+v, allocation %+v: want one placed plan", got, alloc)
	}
	q := alloc.Picks[0].Quote
	if !reflect.DeepEqual(got.Placed, quoteToJSON(&q)) || got.Alternative != alloc.Alternative[item.ID] || got.Alternative < 1 {
		t.Errorf("placed %+v alternative %d; allocation placed %+v alternative %d", got.Placed, got.Alternative, q, alloc.Alternative[item.ID])
	}
	if want := alloc.Capacity[item.ID]; !reflect.DeepEqual(got.CapacityReasons, want) || !slices.Contains(want, evaluate.CapacityGold) {
		t.Errorf("capacity_reasons = %v, allocation %v, want gold among them", got.CapacityReasons, want)
	}
}
