package main

import (
	"testing"

	"github.com/zachjustice/osrs-trader/internal/evaluate"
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
