package markout

import (
	"math"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/experiment/panel"
)

// Hermetic unit tests for the charge arithmetic. They run in the ordinary
// `go test ./internal/...` suite: the drivers that read the operator's
// real databases are gated, but the arithmetic an experiment's verdict
// rests on is checked every run.

// est builds a probability head whose point estimate is p. nEff is large
// enough that the Wilson lower bound is p to within ~1e-4, which is all
// these tests need; nothing below asserts an exact LCB, they read it back
// off the sample instead.
func est(p float64) estimators.Estimate { return estimators.Estimate{P: p, NEff: 1e6} }

// deepFill is a fill ladder that supplies any order these tests place, so
// Quote.Units() is exactly Qty. Saturation is real and is what
// internal/estimators tests; here it would only obscure the objective
// arithmetic under test.
func deepFill() estimators.FillLadder {
	c := make([]float64, estimators.FillLadderPoints)
	for i := range c {
		c[i] = 1e9
	}
	return estimators.FillLadder{Captured: c}
}

// sample builds a candidate around a real evaluate.Quote. Tests construct
// the QUOTE, not a bag of loose numbers, for the same reason panel.Sample
// carries one: the objective under test is the Quote's own.
func sample(q evaluate.Quote) panel.Sample {
	return panel.Sample{Quote: q, Labelled: true}
}

func scored(buy, qty int, netUnit, slotHours, pBuy, pSell, flow float64) panel.Sample {
	return sample(evaluate.Quote{
		Buy: buy, Sell: buy + int(netUnit), Qty: qty, NetUnit: netUnit,
		// Both ladders abundant. With a sell side that absorbs the whole
		// position the per-unit sold/stuck split reduces to the old
		// all-or-nothing one, so the stuck share is exactly 1 - p_sell_lcb
		// and these tests' algebra reads as it always did. A zero SellFill
		// would mean "no conditioning start ever sold", i.e. the whole
		// position stuck, which is a different fixture entirely.
		Fill:     deepFill(),
		SellFill: deepFill(),
		PBuy:     est(pBuy),
		RT:       estimators.RoundTripResult{Est: est(pSell)},
		HorizonH: slotHours / 2, SellWindowH: slotHours / 2, FullFlow: flow,
	})
}

func stuckSample(buy int, bought int, markFrac, flow float64) panel.Sample {
	s := sample(evaluate.Quote{Buy: buy, FullFlow: flow})
	s.Bought = bought
	s.MarkPnL = markFrac * float64(buy) * float64(bought)
	s.YBuy, s.YSellOK, s.YSell = true, true, false
	return s
}

// completedSample and noFillSample are the two outcome shapes FitCharge
// must NOT learn a mark-out from.
func completedSample(buy, bought int, flow float64) panel.Sample {
	s := sample(evaluate.Quote{Buy: buy, FullFlow: flow})
	s.Bought, s.Sold = bought, bought
	s.YBuy, s.YSellOK, s.YSell = true, true, true
	return s
}

func noFillSample(buy int, flow float64) panel.Sample {
	return sample(evaluate.Quote{Buy: buy, FullFlow: flow})
}

func TestFitChargeTakesMedianOfStuckRowsOnly(t *testing.T) {
	train := []panel.Sample{
		stuckSample(100, 10, -0.02, 5),
		stuckSample(100, 10, -0.03, 5),
		stuckSample(100, 10, -0.04, 5),
		// A completed flip must NOT contribute: it has no mark-out, and
		// counting it would drag the estimate toward zero.
		completedSample(100, 10, 5),
		// A no_fill row has no position at all.
		noFillSample(100, 5),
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

func TestScoreReducesToBaselineWhenChargeMatchesShipped(t *testing.T) {
	// The arm is a DELTA against the shipped charge, not a replacement
	// objective. An arm that fits exactly the constant the tool already
	// ships must therefore be the control, bit for bit. This is the
	// property the old hand-rolled copy of the formula could not offer:
	// when evaluate.StuckMarkoutFrac shipped, the copy silently stopped
	// agreeing with it.
	s := scored(100, 50, 7, 2.0, 0.8, 0.6, 10)
	same := Charge{
		Flat:   evaluate.StuckMarkoutFrac,
		ByFlow: make([]float64, NQuintiles),
		NStuck: make([]int, NQuintiles),
	}
	if got, want := same.Score(s, false), panel.BaselineScore(s); math.Abs(got-want) > 1e-9 {
		t.Errorf("Score at the shipped charge = %v, want the baseline %v", got, want)
	}
}

func TestScoreIsLowerThanBaselineWhenStuckCostsMore(t *testing.T) {
	s := scored(100, 50, 7, 2.0, 0.8, 0.6, 10)
	const frac = -0.05 // heavier than the shipped evaluate.StuckMarkoutFrac
	c := Charge{Flat: frac, ByFlow: make([]float64, NQuintiles), NStuck: make([]int, NQuintiles)}
	got, base := c.Score(s, false), panel.BaselineScore(s)
	if got >= base {
		t.Errorf("charged score %v should sit below the baseline %v", got, base)
	}
	// The drop is the EXTRA mark-out only, over the shipped one:
	// qty * p_buy_lcb * (1-p_sell_lcb) * (shipped_frac - arm_frac) * buy
	// / slot_hours.
	wantDrop := float64(s.Qty()) * s.PBuyLCB() * (1 - s.PSellLCB()) *
		(evaluate.StuckMarkoutFrac - frac) * float64(s.Buy()) / s.SlotHours()
	if math.Abs((base-got)-wantDrop) > 1e-6 {
		t.Errorf("drop = %v, want %v", base-got, wantDrop)
	}
}

func TestScoreHitsLowSellProbabilityHardest(t *testing.T) {
	// The whole point: two candidates identical but for p_sell must be
	// separated by the charge, and the flimsier one must fall further.
	c := Charge{Flat: -0.05, ByFlow: make([]float64, NQuintiles), NStuck: make([]int, NQuintiles)}
	safe := scored(100, 50, 7, 2.0, 0.9, 0.9, 10)
	risky := scored(100, 50, 7, 2.0, 0.9, 0.3, 10)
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
	thin := sample(evaluate.Quote{Buy: 100, FullFlow: 1})
	thick := sample(evaluate.Quote{Buy: 100, FullFlow: 100})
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
