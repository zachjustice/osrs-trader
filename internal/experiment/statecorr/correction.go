package statecorr

import (
	"math"

	"github.com/zachjustice/osrs-trader/internal/experiment/panel"
)

// Correction is the fitted state-conditional correction: four small heads
// sharing one bucket encoding.
//
// Each probability head is isotonic-then-logistic. The isotonic stage
// removes the baseline's systematic level error (the control predicts 81%
// sell against a realized 59%); the logistic stage then asks what the
// market state adds on top of an already-unbiased input. Splitting it that
// way keeps the two failure modes separable in the results: if the isotonic
// stage does all the work, the finding is "the baseline is miscalibrated",
// not "market state predicts fills".
type Correction struct {
	Buckets  *Bucketer
	IsoBuy   *Isotonic
	IsoSell  *Isotonic
	LogBuy   *Logistic
	LogSell  *Logistic
	Wait     *Ridge
	PnL      *Ridge
	WaitMean float64
	NFeat    int
}

// Corrected is one candidate's corrected view.
type Corrected struct {
	// PBuy/PSell are the corrected point probabilities.
	PBuy  float64
	PSell float64
	// PBuyLCB/PSellLCB are those probabilities carried back through the
	// SAME uncertainty haircut the control applied to its own estimate —
	// the Wilson shrink ratio p_lcb/p. The correction's job is to fix the
	// LEVEL of a probability, not to decide how much evidence stands
	// behind it; reusing the ratio keeps the effective sample size
	// discipline intact and stops a confident correction on three
	// observations from outranking a modest one on three hundred.
	PBuyLCB  float64
	PSellLCB float64
	// WaitH is the corrected expected buy wait, floored at zero and capped
	// at the horizon (a wait is conditional on filling inside the window,
	// so it cannot exceed it).
	WaitH float64
	// SlotHours is recomputed from the corrected quantities, exactly as
	// evaluate.quoteAt builds it.
	SlotHours float64
	// Score is the corrected gp/slot-hr, the experiment arm's ranking key.
	Score float64
	// Factor is the multiplicative correction applied to each probability,
	// carried for `flip explain`-style reporting.
	FactorBuy  float64
	FactorSell float64
}

// FitCorrectionIsotonicOnly fits the isotonic stage but omits the logistic
// state stage entirely, so Apply returns the recalibrated baseline and
// nothing more. It is the experiment's ablation: it separates "the baseline
// probability is miscalibrated" from "the market state at the quote carries
// extra information", which are different findings with different fixes.
func FitCorrectionIsotonicOnly(train []panel.Sample, nBuckets int, ridge float64) *Correction {
	c := FitCorrection(train, nBuckets, ridge)
	c.LogBuy, c.LogSell = nil, nil
	return c
}

// FitCorrection fits all four heads on train. Only labelled rows are used;
// the sell head additionally uses only rows whose buy actually filled,
// matching how P(sell|buy) is consumed.
func FitCorrection(train []panel.Sample, nBuckets int, ridge float64) *Correction {
	featRows := make([][]float64, 0, len(train))
	for _, s := range train {
		if s.Labelled {
			featRows = append(featRows, s.Feat.Values())
		}
	}
	b := FitBucketer(featRows, nBuckets)
	c := &Correction{Buckets: b, NFeat: len(panel.Names)}

	var basePBuy, yBuy []float64
	var basePSell, ySell []float64
	for _, s := range train {
		if !s.Labelled {
			continue
		}
		basePBuy = append(basePBuy, s.PBuy)
		yBuy = append(yBuy, b2f(s.YBuy))
		if s.YSellOK {
			basePSell = append(basePSell, s.PSell)
			ySell = append(ySell, b2f(s.YSell))
		}
	}
	c.IsoBuy = FitIsotonic(basePBuy, yBuy)
	c.IsoSell = FitIsotonic(basePSell, ySell)

	var rowsBuy [][]float64
	var rowsSell [][]float64
	var rowsWait [][]float64
	var yWait []float64
	var rowsPnL [][]float64
	var yPnL []float64
	for _, s := range train {
		if !s.Labelled {
			continue
		}
		f := s.Feat.Values()
		rowsBuy = append(rowsBuy, b.Encode(c.IsoBuy.Predict(s.PBuy), f))
		rowsPnL = append(rowsPnL, b.Encode(s.PBuy, f))
		yPnL = append(yPnL, s.PnL)
		if s.YSellOK {
			rowsSell = append(rowsSell, b.Encode(c.IsoSell.Predict(s.PSell), f))
		}
		if s.YBuy && !math.IsNaN(s.TBuyH) {
			rowsWait = append(rowsWait, b.Encode(s.PBuy, f))
			yWait = append(yWait, s.TBuyH)
			c.WaitMean += s.TBuyH
		}
	}
	if len(yWait) > 0 {
		c.WaitMean /= float64(len(yWait))
	}

	c.LogBuy = FitLogistic(rowsBuy, yBuy, ridge, 40)
	c.LogSell = FitLogistic(rowsSell, ySell, ridge, 40)
	c.Wait = FitRidge(rowsWait, yWait, ridge)
	c.PnL = FitRidge(rowsPnL, yPnL, ridge)
	return c
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// shrinkRatio is the control's own Wilson haircut, p_lcb/p, defaulting to 1
// when the point estimate is zero (nothing to shrink).
func shrinkRatio(p, lcb float64) float64 {
	if p <= 0 {
		return 1
	}
	r := lcb / p
	if r < 0 {
		return 0
	}
	if r > 1 {
		return 1
	}
	return r
}

// Apply corrects one candidate and recomputes its score. horizonH and
// sellWindowH must be the same operator windows the control was run under.
func (c *Correction) Apply(s panel.Sample, horizonH, sellWindowH float64) Corrected {
	f := s.Feat.Values()

	// A nil logistic head is the ablation: recalibrate the baseline and
	// stop, without consulting the market state at all.
	pBuy := c.IsoBuy.Predict(s.PBuy)
	if c.LogBuy != nil {
		pBuy = c.LogBuy.Predict(c.Buckets.Encode(pBuy, f))
	}
	pSell := c.IsoSell.Predict(s.PSell)
	if c.LogSell != nil {
		pSell = c.LogSell.Predict(c.Buckets.Encode(pSell, f))
	}
	if math.IsNaN(pBuy) {
		pBuy = s.PBuy
	}
	if math.IsNaN(pSell) {
		pSell = s.PSell
	}

	wait := c.Wait.Predict(c.Buckets.Encode(s.PBuy, f))
	if math.IsNaN(wait) || wait <= 0 {
		wait = c.WaitMean
	}
	if wait > horizonH {
		wait = horizonH
	}
	if wait < 0 {
		wait = 0
	}

	out := Corrected{
		PBuy: pBuy, PSell: pSell, WaitH: wait,
		PBuyLCB:  pBuy * shrinkRatio(s.PBuy, s.PBuyLCB),
		PSellLCB: pSell * shrinkRatio(s.PSell, s.PSellLCB),
	}
	if s.PBuy > 0 {
		out.FactorBuy = pBuy / s.PBuy
	}
	if s.PSell > 0 {
		out.FactorSell = pSell / s.PSell
	}

	// Slot cost, built exactly as evaluate.quoteAt builds it: each leg
	// charged its completion time when it completes and its full window
	// when it does not. The control's own hold estimate is reused for the
	// sell leg — this experiment corrects the buy wait, not the hold, and
	// substituting a second new estimate would confound the two.
	effHold := sellWindowH
	if base := s.SlotHours; base > 0 {
		// Recover the control's effective hold from its slot cost:
		// slot = buyLeg + pSellLCB*hold + (1-pSellLCB)*sellWindow.
		buyLegBase := s.PBuyLCB*panel.WaitOrHorizon(s, horizonH) + (1-s.PBuyLCB)*horizonH
		if s.PSellLCB > 0 {
			h := (base - buyLegBase - (1-s.PSellLCB)*sellWindowH) / s.PSellLCB
			if h > 0 && h <= sellWindowH {
				effHold = h
			}
		}
	}
	buyLeg := out.PBuyLCB*wait + (1-out.PBuyLCB)*horizonH
	out.SlotHours = buyLeg + out.PSellLCB*effHold + (1-out.PSellLCB)*sellWindowH
	if out.SlotHours > 0 {
		out.Score = s.NetUnit * float64(s.Qty) * out.PBuyLCB * out.PSellLCB / out.SlotHours
	}
	return out
}
