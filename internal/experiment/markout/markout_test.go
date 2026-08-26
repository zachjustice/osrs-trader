package markout

import (
	"math"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/experiment/panel"
)

// Hermetic unit tests for the charge arithmetic. They run in the ordinary
// `go test ./internal/...` suite: the drivers that read the operator's
// real databases are gated, but the arithmetic an experiment's verdict
// rests on is checked every run.

func stuckSample(buy int, bought int, markFrac, flow float64) panel.Sample {
	return panel.Sample{
		Buy: buy, Bought: bought, FullFlow: flow,
		MarkPnL:  markFrac * float64(buy) * float64(bought),
		Labelled: true, YBuy: true, YSellOK: true, YSell: false,
	}
}

func TestFitChargeTakesMedianOfStuckRowsOnly(t *testing.T) {
	train := []panel.Sample{
		stuckSample(100, 10, -0.02, 5),
		stuckSample(100, 10, -0.03, 5),
		stuckSample(100, 10, -0.04, 5),
		// A completed flip must NOT contribute: it has no mark-out, and
		// counting it would drag the estimate toward zero.
		{Buy: 100, Bought: 10, Sold: 10, FullFlow: 5, Labelled: true, YBuy: true, YSellOK: true, YSell: true},
		// A no_fill row has no position at all.
		{Buy: 100, FullFlow: 5, Labelled: true},
	}
	c := FitCharge(train)
	if math.Abs(c.Flat-(-0.03)) > 1e-9 {
		t.Errorf("Flat = %v, want -0.03 (median of the three stuck rows)", c.Flat)
	}
}

func TestFitChargeFallsBackOnThinQuintiles(t *testing.T) {
	// One quintile gets plenty of stuck rows; the rest get almost none.
	var train []panel.Sample
	for i := 0; i < 200; i++ {
		train = append(train, stuckSample(100, 10, -0.10, 1000))
	}
	for i := 0; i < 3; i++ {
		train = append(train, stuckSample(100, 10, -0.99, 1))
	}
	c := FitCharge(train)
	for q := range c.ByFlow {
		if c.NStuck[q] < MinStuckRows && c.ByFlow[q] != c.Flat {
			t.Errorf("quintile %d had %d stuck rows but used its own estimate %v instead of the flat %v",
				q, c.NStuck[q], c.ByFlow[q], c.Flat)
		}
	}
}

func TestScoreReducesToBaselineWhenChargeIsZero(t *testing.T) {
	// The charge is strictly additive: with no mark-out the arm must
	// reproduce the control exactly, or the experiment is measuring an
	// unrelated change to the objective.
	s := panel.Sample{
		Buy: 100, Qty: 50, NetUnit: 7, SlotHours: 2.0,
		PBuyLCB: 0.8, PSellLCB: 0.6, FullFlow: 10,
	}
	zero := Charge{ByFlow: make([]float64, NQuintiles), NStuck: make([]int, NQuintiles)}
	if got, want := zero.Score(s, false), panel.BaselineScore(s); math.Abs(got-want) > 1e-9 {
		t.Errorf("Score with a zero charge = %v, want the baseline %v", got, want)
	}
}

func TestScoreIsLowerThanBaselineWhenStuckCostsMoney(t *testing.T) {
	s := panel.Sample{
		Buy: 100, Qty: 50, NetUnit: 7, SlotHours: 2.0,
		PBuyLCB: 0.8, PSellLCB: 0.6, FullFlow: 10,
	}
	c := Charge{Flat: -0.0233, ByFlow: make([]float64, NQuintiles), NStuck: make([]int, NQuintiles)}
	got, base := c.Score(s, false), panel.BaselineScore(s)
	if got >= base {
		t.Errorf("charged score %v should sit below the baseline %v", got, base)
	}
	// Charge = qty * p_buy * (1-p_sell) * mark_frac * buy / slot_hours
	wantDrop := 50 * 0.8 * 0.4 * 0.0233 * 100 / 2.0
	if math.Abs((base-got)-wantDrop) > 1e-6 {
		t.Errorf("drop = %v, want %v", base-got, wantDrop)
	}
}

func TestScoreHitsLowSellProbabilityHardest(t *testing.T) {
	// The whole point: two candidates identical but for p_sell must be
	// separated by the charge, and the flimsier one must fall further.
	mk := func(pSell float64) panel.Sample {
		return panel.Sample{Buy: 100, Qty: 50, NetUnit: 7, SlotHours: 2.0,
			PBuyLCB: 0.9, PSellLCB: pSell, FullFlow: 10}
	}
	c := Charge{Flat: -0.05, ByFlow: make([]float64, NQuintiles), NStuck: make([]int, NQuintiles)}
	safe, risky := mk(0.9), mk(0.3)
	dropSafe := panel.BaselineScore(safe) - c.Score(safe, false)
	dropRisky := panel.BaselineScore(risky) - c.Score(risky, false)
	if dropRisky <= dropSafe {
		t.Errorf("low-p_sell candidate dropped %v, should exceed the safe one's %v", dropRisky, dropSafe)
	}
}

func TestPerUnitUsesQuintileEstimateWhenByFlow(t *testing.T) {
	c := Charge{
		Flat:   -0.01,
		Edges:  []float64{10, 20, 30, 40},
		ByFlow: []float64{-0.09, -0.07, -0.05, -0.03, -0.01},
		NStuck: []int{99, 99, 99, 99, 99},
	}
	thin := panel.Sample{Buy: 100, FullFlow: 1}
	thick := panel.Sample{Buy: 100, FullFlow: 100}
	if got := c.PerUnit(thin, true); math.Abs(got-(-9)) > 1e-9 {
		t.Errorf("thin PerUnit = %v, want -9", got)
	}
	if got := c.PerUnit(thick, true); math.Abs(got-(-1)) > 1e-9 {
		t.Errorf("thick PerUnit = %v, want -1", got)
	}
	if got := c.PerUnit(thin, false); math.Abs(got-(-1)) > 1e-9 {
		t.Errorf("flat arm PerUnit = %v, want -1", got)
	}
}
