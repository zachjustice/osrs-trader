package panel_test

import (
	"math"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/experiment/panel"
)

// This file is the guard that was missing. The harness's control arm is
// supposed to BE the shipped strategy; for a long time it was a hand-written
// copy of the shipped objective, and when evaluate started charging the
// stuck branch the copy kept compiling, kept multiplying the same fields
// together, and quietly went on scoring a strategy the tool no longer
// shipped. Nothing failed, because nothing checked.
//
// These tests are hermetic and run in the ordinary `go test ./internal/...`
// suite, unlike the drivers beside them.

func est(p, nEff float64) estimators.Estimate {
	return estimators.Estimate{P: p, NEff: nEff}
}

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

// quotes is a deliberate spread, including the cases where an objective
// and a copy of it are most likely to disagree: a quote with zero expected
// profit, one with NEGATIVE expected profit (a thin margin and weak sell
// evidence, which the mark-out charge makes a losing trade), and one with
// no slot time at all.
func quotes() map[string]evaluate.Quote {
	return map[string]evaluate.Quote{
		"ordinary": {
			Buy: 100, Sell: 110, NetUnit: 8, Qty: 50,
			Fill: deepFill(),
			PBuy: est(0.8, 40), RT: estimators.RoundTripResult{Est: est(0.7, 30)},
			HorizonH: 1.2, SellWindowH: 1.0, FullFlow: 400,
		},
		"thin margin, weak sell": {
			Buy: 5_000, Sell: 5_060, NetUnit: 5, Qty: 20,
			Fill: deepFill(),
			PBuy: est(0.9, 60), RT: estimators.RoundTripResult{Est: est(0.15, 8)},
			HorizonH: 2.0, SellWindowH: 1.5, FullFlow: 60,
		},
		"certain sell": {
			Buy: 30, Sell: 34, NetUnit: 4, Qty: 1_000,
			Fill: deepFill(),
			PBuy: est(1.0, 200), RT: estimators.RoundTripResult{Est: est(1.0, 200)},
			HorizonH: 0.2, SellWindowH: 0.2, FullFlow: 9_000,
		},
		"zero qty": {
			Buy: 100, Sell: 110, NetUnit: 8, Qty: 0,
			Fill: deepFill(),
			PBuy: est(0.8, 40), RT: estimators.RoundTripResult{Est: est(0.7, 30)},
			HorizonH: 1.2, SellWindowH: 1.0, FullFlow: 400,
		},
		"no evidence either side": {
			Buy: 100, Sell: 110, NetUnit: 8, Qty: 50,
			Fill: deepFill(),
			PBuy: est(0, 0), RT: estimators.RoundTripResult{Est: est(0, 0)},
			HorizonH: 1.2, SellWindowH: 1.0, FullFlow: 400,
		},
		"no slot time": {
			Buy: 100, Sell: 110, NetUnit: 8, Qty: 50,
			Fill: deepFill(),
			PBuy: est(0.8, 40), RT: estimators.RoundTripResult{Est: est(0.7, 30)},
			HorizonH: 0, SellWindowH: 0, FullFlow: 400,
		},
	}
}

// TestBaselineScoreIsShippedScore is the pin. It fails the moment the
// harness's control stops being the shipped strategy.
func TestBaselineScoreIsShippedScore(t *testing.T) {
	for name, q := range quotes() {
		s := panel.Sample{Quote: q}
		if got, want := panel.BaselineScore(s), q.Score(); got != want {
			t.Errorf("%s: BaselineScore = %v, evaluate.Quote.Score = %v", name, got, want)
		}
	}
}

// TestNegativeProfitSurvivesTheBaseline checks the spread actually contains
// the case it claims to. A quote whose expected profit is negative is the
// one an objective-copy is most likely to get wrong (the pre-mark-out
// formula could not produce one at all), so if the fixture stopped
// containing one the pin above would be weaker than it reads.
func TestNegativeProfitSurvivesTheBaseline(t *testing.T) {
	q := quotes()["thin margin, weak sell"]
	if ep := q.EProfit(); ep >= 0 {
		t.Fatalf("fixture no longer has a negative-profit quote: EProfit = %v", ep)
	}
	got := panel.BaselineScore(panel.Sample{Quote: q})
	if math.IsNaN(got) || got >= 0 {
		t.Fatalf("BaselineScore = %v, want a negative gp/slot-hr", got)
	}
}

// TestScoreWithPerUnitDeltaIsAdditive pins the harness's one seam: at a
// zero delta it must be the shipped objective exactly, and a delta must
// move the score by that delta applied to the SAME unit count and P(buy)
// the shipped EProfit uses, over the same slot hours.
func TestScoreWithPerUnitDeltaIsAdditive(t *testing.T) {
	for name, q := range quotes() {
		if got, want := panel.ScoreWithPerUnitDelta(q, 0), q.Score(); got != want {
			t.Errorf("%s: zero delta = %v, want the shipped score %v", name, got, want)
		}
		if q.SlotHours() <= 0 {
			if got := panel.ScoreWithPerUnitDelta(q, -3); got != 0 {
				t.Errorf("%s: no slot time should score 0, got %v", name, got)
			}
			continue
		}
		const delta = -3.0
		want := q.Score() + delta*q.Units()*q.PBuy.LCB()/q.SlotHours()
		if got := panel.ScoreWithPerUnitDelta(q, delta); math.Abs(got-want) > 1e-12 {
			t.Errorf("%s: delta score = %v, want %v", name, got, want)
		}
	}
}

// A joint-paths Quote has no P(buy) factor for a per-unit delta to be
// weighted by, so the seam refuses it; the control is untouched.
func TestScoreWithPerUnitDeltaRejectsJoint(t *testing.T) {
	q := quotes()["ordinary"]
	before := panel.ScoreWithPerUnitDelta(q, -3)
	q.Joint = &estimators.JointPaths{}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("ScoreWithPerUnitDelta on a joint quote did not panic")
			}
		}()
		panel.ScoreWithPerUnitDelta(q, -3)
	}()
	q.Joint = nil
	if got := panel.ScoreWithPerUnitDelta(q, -3); got != before {
		t.Errorf("control quote changed: %v != %v", got, before)
	}
}
