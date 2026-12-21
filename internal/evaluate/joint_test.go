package evaluate

import (
	"math"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
)

func near(a, b float64) bool { return math.Abs(a-b) <= 1e-9*math.Max(1, math.Abs(b)) }

// TestJointExecutionLiteralPaths aggregates five literal paths, one per
// branch, at buy 1,000 and net 50 (so a held unit marks at -12.7 gp on a
// touched ask and -24.5 on an untouched one):
//
//	w  bought sold  buyH  sellH  touched   sold profit  holding   slot
//	1  10     10    0.5   0.25   yes       500          0         0.75   cleared
//	1   0      0    1.0   0      no          0          0         1.0    no buy
//	2   4      4    1.0   0.5    yes       200          0         1.5    partial buy
//	1  10      6    0.5   1.0    yes       300        -50.8       1.5    partial sell
//	1  10      0    0.5   1.0    no          0       -245         1.5    stranded
func TestJointExecutionLiteralPaths(t *testing.T) {
	paths := []estimators.JointOutcome{
		{Weight: 1, Bought: 10, Sold: 10, BuyH: 0.5, SellH: 0.25, SellTouched: true},
		{Weight: 1, Bought: 0, Sold: 0, BuyH: 1.0, SellH: 0},
		{Weight: 2, Bought: 4, Sold: 4, BuyH: 1.0, SellH: 0.5, SellTouched: true},
		{Weight: 1, Bought: 10, Sold: 6, BuyH: 0.5, SellH: 1.0, SellTouched: true},
		{Weight: 1, Bought: 10, Sold: 0, BuyH: 0.5, SellH: 1.0},
	}
	support := estimators.JointSupport{Paths: 5, NEff: 4}
	got := jointExecution(paths, support, 1000, 50)

	// Total weight 6. Per-path economic profit: 500, 0, 200 (x2), 249.2,
	// -245, so the mean is 904.2/6 = 150.7, the weighted variance
	// 315,862.7/6 and the lower bound 150.7 - sqrt(52,643.78...)/sqrt(4).
	want := JointExecution{
		Bought: 38.0 / 6, Sold: 24.0 / 6, Held: 14.0 / 6,
		SoldProfit: 1200.0 / 6, HoldingValuation: -295.8 / 6, EconomicProfit: 904.2 / 6,
		ProfitSD: 229.44233117132796, ProfitLower: 35.978834414336035,
		BuySlotH: 4.5 / 6, SellSlotH: 3.25 / 6, SlotH: 7.75 / 6,
		NoBuyShare: 1.0 / 6, Support: support,
	}
	for _, f := range []struct {
		name      string
		got, want float64
	}{
		{"bought", got.Bought, want.Bought}, {"sold", got.Sold, want.Sold}, {"held", got.Held, want.Held},
		{"sold profit", got.SoldProfit, want.SoldProfit}, {"holding valuation", got.HoldingValuation, want.HoldingValuation},
		{"economic profit", got.EconomicProfit, want.EconomicProfit},
		{"profit sd", got.ProfitSD, want.ProfitSD}, {"profit lower", got.ProfitLower, want.ProfitLower},
		{"buy slot", got.BuySlotH, want.BuySlotH}, {"sell slot", got.SellSlotH, want.SellSlotH}, {"slot", got.SlotH, want.SlotH},
		{"no-buy share", got.NoBuyShare, want.NoBuyShare},
	} {
		if !near(f.got, f.want) {
			t.Errorf("%s = %v, want %v", f.name, f.got, f.want)
		}
	}
	if got.Support != support {
		t.Errorf("support = %+v, want %+v", got.Support, support)
	}
}

// TestJointExecutionNoBuyHasNoSellOccupancy: a path that bought nothing
// placed no sell offer, so it is charged its buy leg and nothing else, and
// adds nothing but zero units and zero money.
func TestJointExecutionNoBuyHasNoSellOccupancy(t *testing.T) {
	noBuy := estimators.JointOutcome{Weight: 1, BuyH: 2}
	alone := jointExecution([]estimators.JointOutcome{noBuy}, estimators.JointSupport{NEff: 1}, 1000, 50)
	if alone.SellSlotH != 0 || alone.SlotH != 2 || alone.Bought != 0 || alone.EconomicProfit != 0 || alone.NoBuyShare != 1 {
		t.Errorf("no-buy path alone = %+v, want 2h of buy occupancy and nothing else", alone)
	}
	sold := estimators.JointOutcome{Weight: 1, Bought: 3, Sold: 3, BuyH: 1, SellH: 1, SellTouched: true}
	mixed := jointExecution([]estimators.JointOutcome{noBuy, sold}, estimators.JointSupport{NEff: 2}, 1000, 50)
	if !near(mixed.SellSlotH, 0.5) || !near(mixed.BuySlotH, 1.5) {
		t.Errorf("mixed sell/buy occupancy = %v/%v, want 0.5/1.5", mixed.SellSlotH, mixed.BuySlotH)
	}
	if empty := jointExecution(nil, estimators.JointSupport{}, 1000, 50); empty != (JointExecution{}) {
		t.Errorf("no paths = %+v, want zero", empty)
	}
}

// jointCases evaluates every evaluate_cases.json case under the joint-paths
// experiment and returns the ones that priced a quote.
func jointCases(t *testing.T) []Evaluation {
	t.Helper()
	exp, err := ParseExperiment("joint-paths")
	if err != nil {
		t.Fatal(err)
	}
	var cases []evaluateFixtureCase
	loadFixture(t, "evaluate_cases.json", &cases)
	var out []Evaluation
	for _, c := range cases {
		item := ItemMeta{ID: c.Input.Item.ID, Name: c.Input.Item.Name, Limit: c.Input.Item.Limit, Members: c.Input.Item.Members}
		ev := EvaluateExperiment(exp, item, c.Input.S5m.toSeries(), c.Input.S1h.toSeries(), c.toLatest(), c.toConfig(), c.Input.Now)
		if ev.Best != nil {
			out = append(out, ev)
		}
	}
	if len(out) == 0 {
		t.Fatal("no evaluate_cases.json case prices a quote under joint-paths")
	}
	return out
}

// TestJointQuantityMovesCompletionTime: on the fixture, ordering a
// different size changes the modelled Slot time and not only the profit.
// The control charges the sell leg its first-touch median whatever the
// size; on the paths a larger order closes later and leaves its sell
// offer a different position and different history.
func TestJointQuantityMovesCompletionTime(t *testing.T) {
	moved := false
	for _, ev := range jointCases(t) {
		q := *ev.Best
		if q.Qty < 2 || q.Units() < 1 {
			continue
		}
		small, large := q, q
		small.Qty = max(1, q.Qty/4)
		large.Qty = q.Qty * 4
		if small.SlotHours() != large.SlotHours() && small.EProfit() != large.EProfit() {
			moved = true
			if small.SlotHours() > large.SlotHours() {
				t.Errorf("%s: %d units occupy %.4fh, more than %d units' %.4fh",
					ev.Item.Name, small.Qty, small.SlotHours(), large.Qty, large.SlotHours())
			}
		}
	}
	if !moved {
		t.Fatal("no fixture quote's Slot time and profit both move with its size")
	}
}

// TestJointQuoteAnswersFromItsPaths pins the Quote to its paths: every
// objective accessor reads the same JointExecution, CapQuoteToBudget
// re-derives it at the capped size, and the independently measured
// liquidity is untouched by the cap.
func TestJointQuoteAnswersFromItsPaths(t *testing.T) {
	for _, ev := range jointCases(t) {
		q := *ev.Best
		je := q.JointExecution()
		if je == nil {
			t.Fatalf("%s: joint-paths quote carries no paths", ev.Item.Name)
		}
		if q.Units() != je.Bought || q.SoldUnits() != je.Sold || q.StuckUnits() != je.Held ||
			q.EProfit() != je.ProfitLower || q.SlotHours() != je.SlotH {
			t.Errorf("%s: accessors disagree with JointExecution %+v", ev.Item.Name, je)
		}
		if je.SlotH > 0 && q.Score() != je.ProfitLower/je.SlotH {
			t.Errorf("%s: Score %v is not ProfitLower/SlotH", ev.Item.Name, q.Score())
		}
		if completed, stuck := q.ProfitBranches(); completed != je.SoldProfit || !near(completed+stuck, q.EProfit()) {
			t.Errorf("%s: branches %v + %v do not split EProfit %v", ev.Item.Name, completed, stuck, q.EProfit())
		}
		if q.Qty < 2 {
			continue
		}
		budget := int64(q.Buy) * int64(q.Qty/2)
		capped := CapQuoteToBudget(ev, q, budget, GlobalAdmissionProfile(), nil)
		if capped == nil {
			continue
		}
		if capped.FullFlow != q.FullFlow {
			t.Errorf("%s: capping moved FullFlow %v -> %v", ev.Item.Name, q.FullFlow, capped.FullFlow)
		}
		if want := q.jointAt(capped.Qty); capped.SlotHours() != want.SlotH || capped.EProfit() != want.ProfitLower {
			t.Errorf("%s: capped quote did not re-derive its paths at qty %d", ev.Item.Name, capped.Qty)
		}
	}
}

// TestControlQuotesCarryNoPaths: only the joint-paths experiment attaches
// paths, so the control's accessors keep their marginal-leg answers.
func TestControlQuotesCarryNoPaths(t *testing.T) {
	var cases []evaluateFixtureCase
	loadFixture(t, "evaluate_cases.json", &cases)
	for _, c := range cases {
		item := ItemMeta{ID: c.Input.Item.ID, Name: c.Input.Item.Name, Limit: c.Input.Item.Limit, Members: c.Input.Item.Members}
		for _, spec := range []string{"", "wide-grid", "relative-touch"} {
			exp, err := ParseExperiment(spec)
			if err != nil {
				t.Fatal(err)
			}
			ev := EvaluateExperiment(exp, item, c.Input.S5m.toSeries(), c.Input.S1h.toSeries(), c.toLatest(), c.toConfig(), c.Input.Now)
			if ev.Best != nil && (ev.Best.Joint != nil || ev.Best.JointExecution() != nil) {
				t.Errorf("%s under %q carries joint paths", c.Name, spec)
			}
		}
	}
}
