package estimators

import (
	"math"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// TouchWithin estimates P(a passive offer at level on side is touched
// within win.H), recency-weighted, censor-safe.
//
// It reproduces the reference's window_touch_fraction (the fraction of
// censor-safe start-grid points whose forward window touches level) paired
// with the overlap-capped effective sample size of that same start
// population.
//
// Touches are measured on RAW buckets with volume >= 1 (package doc, Rule
// 3): s must be a raw, un-cleaned series. side names which offer is being
// placed: series.Bid means a buy offer, touched when a bucket's bid <=
// level; series.Ask means a sell offer, touched when a bucket's ask >=
// level. Any other side is an error.
//
// This is the probability-only face of TouchStats, kept because most
// callers (and the brute-force fixture test) want exactly that; the two
// share one body, so the wait estimate can never be derived from a
// different start population than the probability.
func TouchWithin(s series.MarketSeries, side series.Side, level float64, win Window, now float64) (Estimate, error) {
	r, err := TouchStats(s, side, level, win, now)
	return r.Est, err
}

// TouchStats is TouchWithin plus the recency-weighted median wait until the
// touch, over that same censor-safe start population — see TouchResult.
//
// The wait is read off the FIRST touching bucket in each start's forward
// window, using the identical touch predicate the probability uses (a raw
// bucket with volume >= 1 whose price crosses level), so a start counted as
// a hit always has a wait and vice versa. No second fill walker is
// introduced (package doc): the rolling extreme still decides the hit; the
// forward scan only dates it.
//
// Both are read off startGrid, the population FillCurve also reads (see
// fill.go). Sharing it is what lets "how often does this fill", "how long
// until the first unit" and "how long until the LAST unit" be answers
// about the same set of historical moments rather than three estimates
// that happen to be near each other.
func TouchStats(s series.MarketSeries, side series.Side, level float64, win Window, now float64) (TouchResult, error) {
	g, err := newStartGrid(s, side, level, win, now)
	if err != nil {
		return TouchResult{}, err
	}
	return g.touchResult(), nil
}

// RelativeTouchStats estimates a touch after expressing level as a ratio of
// the latest observed price on its side. Each historical start is then
// re-centred on its own observed price before its forward window is scored.
// This answers the forward question a passive order needs: from the market
// now, how often does it move far enough to reach this relative level?
//
// As with TouchStats, touches use raw buckets with volume >= 1. Starts with
// no observed price on the relevant side have no usable centre and are
// excluded rather than treated as a zero-price market.
func RelativeTouchStats(s series.MarketSeries, side series.Side, level float64, win Window, now float64) (TouchResult, error) {
	w := windowBuckets(win.H, s.BucketS)
	n := s.Len()
	if n <= w {
		return TouchResult{Est: Estimate{0, 0}}, nil
	}

	var prices []float64
	switch side {
	case series.Bid:
		prices = append([]float64(nil), s.Bid()...)
		for i, v := range s.BidVol() {
			if v < 1 {
				prices[i] = math.NaN()
			}
		}
	case series.Ask:
		prices = append([]float64(nil), s.Ask()...)
		for i, v := range s.AskVol() {
			if v < 1 {
				prices[i] = math.NaN()
			}
		}
	default:
		return TouchResult{}, unknownSideErr(side)
	}

	spot := math.NaN()
	for i := n - 1; i >= 0; i-- {
		if !math.IsNaN(prices[i]) && prices[i] > 0 {
			spot = prices[i]
			break
		}
	}
	if math.IsNaN(spot) || spot <= 0 {
		return TouchResult{Est: Estimate{0, 0}}, nil
	}
	ratio := level / spot

	firstObs, lastObs := -1, -1
	for i, v := range prices {
		if !math.IsNaN(v) && v > 0 {
			if firstObs == -1 {
				firstObs = i
			}
			lastObs = i
		}
	}
	if firstObs == -1 {
		return TouchResult{Est: Estimate{0, 0}}, nil
	}
	lo, hi := firstObs, lastObs-w
	if hi < lo {
		return TouchResult{Est: Estimate{0, 0}}, nil
	}

	var outcomes, startTs, waits, hitWaits, hitW []float64
	for k := lo; k <= hi; k++ {
		if math.IsNaN(prices[k]) || prices[k] <= 0 {
			continue
		}
		startTs = append(startTs, float64(s.Start+int64(k)*s.BucketS))
		threshold := prices[k] * ratio
		for j := k + 1; j <= k+w; j++ {
			if math.IsNaN(prices[j]) {
				continue
			}
			hit := prices[j] <= threshold
			if side == series.Ask {
				hit = prices[j] >= threshold
			}
			if hit {
				outcomes = append(outcomes, 1)
				waits = append(waits, float64(j-k)*float64(s.BucketS)/3600.0)
				break
			}
		}
		if len(outcomes) < len(startTs) {
			outcomes = append(outcomes, 0)
			waits = append(waits, 0)
		}
	}
	if len(startTs) == 0 {
		return TouchResult{Est: Estimate{0, 0}}, nil
	}
	wStarts := decay(startTs, now, win.HalfLifeH)
	var denom, num float64
	for i, weight := range wStarts {
		denom += weight
		num += outcomes[i] * weight
		if outcomes[i] == 1 {
			hitWaits = append(hitWaits, waits[i])
			hitW = append(hitW, weight)
		}
	}
	p := 0.0
	if denom > 0 {
		p = num / denom
	}
	nEff := overlapCapped(wStarts, spanHoursOf(startTs), win.H)
	var waitH *float64
	if len(hitWaits) > 0 {
		v := weightedMedian(hitWaits, hitW)
		waitH = &v
	}
	return TouchResult{Est: Estimate{p, nEff}, WaitH: waitH}, nil
}

// RoundTrip estimates P(ask touches sell within the sell window | bid
// touched buy) — the canonical sequential event — plus the recency-weighted
// median hold time.
//
// It reproduces the reference's round_trip_fraction / expected_hold_hours:
// the conditioning set is censor-safe RAW bid buckets (vol >= 1) with bid <=
// buy; the outcome is any ask bucket (vol >= 1) with ask >= sell in the
// forward sell window. buyWin is accepted for signature symmetry with
// SimulateFlip and is not used in the conditional — the reference scores the
// sell-touch conditional over the sell window off each bid touch, not off a
// separate buy window.
func RoundTrip(s series.MarketSeries, buy, sell int, buyWin, sellWin Window, now float64) RoundTripResult {
	_ = buyWin // symmetry with SimulateFlip; unused (matches the reference)

	// The conditioning population is built by newSellConditioning (fill.go),
	// the SAME builder SellFillCurve reads. That sharing is the point: this
	// function answers p_sell and hold_h, the curve answers E[sold] and
	// t_sell, and all four have to be statements about one set of
	// historical moments rather than four estimates that happen to be near
	// each other. TestSellFillCurveSharesRoundTripConditioning pins it, and
	// testdata/round_trip.json staying green across the extraction is the
	// proof that pulling the builder out moved no number here.
	c := newSellConditioning(s, buy, sellWin, now)
	if c.empty {
		return RoundTripResult{Estimate{0, 0}, nil, 0}
	}
	n := s.Len()
	w := c.w
	ask := c.ask
	horizonS := float64(w) * float64(s.BucketS)
	gridTs := s.Ts()
	sellF := float64(sell)

	condTs := c.ts
	condW := c.weights
	nCond := len(c.idx)

	var sellHitTs []float64
	for i := 0; i < n; i++ {
		if ask[i] >= sellF { // NaN >= sellF is false
			sellHitTs = append(sellHitTs, float64(gridTs[i]))
		}
	}

	outcomes := make([]float64, nCond)
	var holds, holdW []float64
	for j := 0; j < nCond; j++ {
		t := condTs[j]
		wt := condW[j]
		found := false
		minAfter := math.Inf(1)
		for _, st := range sellHitTs {
			if st > t && st <= t+horizonS {
				found = true
				if st < minAfter {
					minAfter = st
				}
			}
		}
		if found {
			outcomes[j] = 1.0
			holds = append(holds, (minAfter-t)/3600.0)
			holdW = append(holdW, wt)
		}
	}

	var denom float64
	for _, v := range condW {
		denom += v
	}
	var p float64
	if denom > 0 {
		var num float64
		for i := range outcomes {
			num += outcomes[i] * condW[i]
		}
		p = num / denom
	}
	spanH := spanHoursOf(condTs)
	nEff := overlapCapped(condW, spanH, sellWin.H)

	var holdH *float64
	if len(holds) > 0 {
		h := weightedMedian(holds, holdW)
		holdH = &h
	}

	return RoundTripResult{Estimate{p, nEff}, holdH, nCond}
}
