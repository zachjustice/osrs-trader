package estimators

import (
	"math"
	"testing"
)

// The three-state buy leg crossed with both sell states, plus the two
// denominator guards. NaN is passed for every leg value the rule must NOT
// read, so a collapsed branch shows up as a NaN result rather than as a
// number that happens to be close.
func TestRealizedSlotHours(t *testing.T) {
	const (
		horizonH    = 1.5
		sellWindowH = 4.0
		tBuyH       = 0.5
		holdH       = 1.25
	)
	nan := math.NaN()

	cases := []struct {
		name         string
		buyTouched   bool
		buyComplete  bool
		tBuyH        float64
		sellComplete bool
		holdH        float64
		want         float64
	}{
		// Row 1: never touched — the horizon, and NO sell leg at all.
		{"untouched/sell-incomplete", false, false, nan, false, nan, 1.5},
		{"untouched/sell-complete", false, false, nan, true, nan, 1.5},
		// Row 2: touched but the order never filled — still the whole
		// horizon, but the partial position does hold a sell leg.
		{"partial-buy/sell-incomplete", true, false, nan, false, nan, 5.5},
		{"partial-buy/sell-complete", true, false, nan, true, holdH, 2.75},
		// Row 3: order complete — charged at its first touch.
		{"complete-buy/sell-incomplete", true, true, tBuyH, false, nan, 4.5},
		{"complete-buy/sell-complete", true, true, tBuyH, true, holdH, 1.75},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := RealizedSlotHours(c.buyTouched, c.buyComplete, c.tBuyH,
				c.sellComplete, c.holdH, horizonH, sellWindowH)
			assertAlmostEqual(t, c.name, got, c.want, epsArith)
		})
	}
}

func TestOutcomeRealizedSlotHours(t *testing.T) {
	const (
		t0          = 1_700_000_000.0
		horizonH    = 1.5
		sellWindowH = 4.0
	)
	buyTS := int64(t0) + 1800 // tBuyH = 0.5
	hold := 1.25

	touched := func(bought, sold int, holdH *float64) Outcome {
		ts := buyTS
		o := Outcome{BuyTouchTS: &ts, Bought: bought, Sold: sold, HoldH: holdH}
		if holdH != nil {
			sellTS := ts + int64(*holdH*3600)
			o.SellTouchTS = &sellTS
		}
		return o
	}

	cases := []struct {
		name string
		o    Outcome
		qty  int
		want float64
	}{
		// The same six rows, derived from an Outcome instead of asserted.
		{"untouched", Outcome{}, 10, 1.5},
		{"partial-buy/no-sell", touched(4, 0, nil), 10, 5.5},
		{"partial-buy/sell-complete", touched(4, 4, &hold), 10, 2.75},
		{"complete-buy/no-sell", touched(10, 0, nil), 10, 4.5},
		{"complete-buy/sell-complete", touched(10, 10, &hold), 10, 1.75},
		// A sell that touched and moved some units is NOT complete: the
		// leg is charged the whole sell window, not the hold.
		{"complete-buy/partial-sell", touched(10, 4, &hold), 10, 4.5},

		// Guard 1: qty == 0 makes the buy fill fraction undefined (panel's
		// BuyFrac is NaN), so the leg gets the full horizon even though
		// Bought >= qty is trivially true. The sell side is unaffected.
		{"guard/qty-zero", touched(5, 5, &hold), 0, 2.75},
		// Guard 2: Bought == 0 makes the sell fill fraction undefined
		// (panel's SellFrac is NaN), so the leg gets the full sell window
		// even though Sold >= Bought is trivially true. HoldH is set to an
		// absurd value here: if it is read, the case fails loudly.
		{"guard/bought-zero", touched(0, 0, ptrF(99)), 10, 5.5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.o.RealizedSlotHours(t0, c.qty, horizonH, sellWindowH)
			assertAlmostEqual(t, c.name, got, c.want, epsArith)
		})
	}
}

func ptrF(v float64) *float64 { return &v }
