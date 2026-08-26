package estimators

import (
	"math"

	"github.com/zachjustice/osrs-trader/internal/series"
)

// TouchWithin estimates P(a passive offer at level on side is touched
// within windowH), recency-weighted, censor-safe.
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
func TouchWithin(s series.MarketSeries, side series.Side, level, windowH, now float64) (Estimate, error) {
	r, err := TouchStats(s, side, level, windowH, now)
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
func TouchStats(s series.MarketSeries, side series.Side, level, windowH, now float64) (TouchResult, error) {
	w := windowBuckets(windowH, s.BucketS)
	n := s.Len()
	if n <= w {
		return TouchResult{Est: Estimate{0, 0}}, nil
	}

	var prices []float64
	var kind string
	switch side {
	case series.Bid:
		bid, bidVol := s.Bid(), s.BidVol()
		prices = make([]float64, n)
		for i := 0; i < n; i++ {
			if bidVol[i] >= 1 {
				prices[i] = bid[i]
			} else {
				prices[i] = math.NaN()
			}
		}
		kind = "min"
	case series.Ask:
		ask, askVol := s.Ask(), s.AskVol()
		prices = make([]float64, n)
		for i := 0; i < n; i++ {
			if askVol[i] >= 1 {
				prices[i] = ask[i]
			} else {
				prices[i] = math.NaN()
			}
		}
		kind = "max"
	default:
		return TouchResult{}, unknownSideErr(side)
	}

	ext := nanRolling(prices, w, kind)

	// Censor-safe start population, bounded by THIS side's own observed
	// span. The dense grid may start before the side's first trade and end
	// after its last; the reference lays the grid on the side's own
	// extent, so starts outside [first_obs, last_obs-w] don't exist.
	// ext[k] covers raw indices k+1..k+w.
	firstObs, lastObs := -1, -1
	for i, v := range prices {
		if !math.IsNaN(v) {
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

	// nextTouch[i] is the first index >= i whose bucket touches level, or n
	// when none does. One backward pass, so dating a start's touch is O(1)
	// below instead of a rescan of its window.
	nextTouch := make([]int, n+1)
	nextTouch[n] = n
	for i := n - 1; i >= 0; i-- {
		touched := prices[i] <= level // NaN comparisons are false either way
		if side == series.Ask {
			touched = prices[i] >= level
		}
		if touched {
			nextTouch[i] = i
		} else {
			nextTouch[i] = nextTouch[i+1]
		}
	}

	outcomes := make([]float64, hi-lo+1)
	startTs := make([]float64, hi-lo+1)
	waits := make([]float64, hi-lo+1)
	for k := lo; k <= hi; k++ {
		v := ext[k]
		var hit bool
		if side == series.Bid {
			hit = v <= level // NaN <= level is false: no fabricated touch.
		} else {
			hit = v >= level
		}
		if hit {
			outcomes[k-lo] = 1.0
			// ext[k] covers raw indices k+1..k+w, so the first touch is
			// nextTouch[k+1] and is guaranteed to land inside the window.
			waits[k-lo] = float64(nextTouch[k+1]-k) * float64(s.BucketS) / 3600.0
		}
		startTs[k-lo] = float64(s.Start + int64(k)*s.BucketS)
	}

	// Recency half-life = window length (internal; matches the reference's
	// start-grid weighting).
	wStarts := decay(startTs, now, windowH)
	var denom float64
	for _, v := range wStarts {
		denom += v
	}
	var p float64
	if denom > 0 {
		var num float64
		for i := range outcomes {
			num += outcomes[i] * wStarts[i]
		}
		p = num / denom
	}
	spanH := spanHoursOf(startTs)
	nEff := overlapCapped(wStarts, spanH, windowH)

	var hitWaits, hitW []float64
	for i := range outcomes {
		if outcomes[i] == 1.0 {
			hitWaits = append(hitWaits, waits[i])
			hitW = append(hitW, wStarts[i])
		}
	}
	var waitH *float64
	if len(hitWaits) > 0 {
		v := weightedMedian(hitWaits, hitW)
		waitH = &v
	}
	return TouchResult{Est: Estimate{p, nEff}, WaitH: waitH}, nil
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
func RelativeTouchStats(s series.MarketSeries, side series.Side, level, windowH, now float64) (TouchResult, error) {
	w := windowBuckets(windowH, s.BucketS)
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
	wStarts := decay(startTs, now, windowH)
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
	nEff := overlapCapped(wStarts, spanHoursOf(startTs), windowH)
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
// forward sell window. buyWindowH is accepted for signature symmetry with
// SimulateFlip and is not used in the conditional — the reference scores the
// sell-touch conditional over the sell window off each bid touch, not off a
// separate buy window.
func RoundTrip(s series.MarketSeries, buy, sell int, buyWindowH, sellWindowH, now float64) RoundTripResult {
	_ = buyWindowH // symmetry with SimulateFlip; unused (matches the reference)

	w := windowBuckets(sellWindowH, s.BucketS)
	n := s.Len()
	if n == 0 {
		return RoundTripResult{Estimate{0, 0}, nil, 0}
	}

	bidP, bidVol := s.Bid(), s.BidVol()
	askP, askVol := s.Ask(), s.AskVol()
	bid := make([]float64, n)
	ask := make([]float64, n)
	for i := 0; i < n; i++ {
		if bidVol[i] >= 1 {
			bid[i] = bidP[i]
		} else {
			bid[i] = math.NaN()
		}
		if askVol[i] >= 1 {
			ask[i] = askP[i]
		} else {
			ask[i] = math.NaN()
		}
	}

	askSpanEnd := lastValidTs(s, ask)
	if askSpanEnd == nil {
		return RoundTripResult{Estimate{0, 0}, nil, 0}
	}

	horizonS := float64(w) * float64(s.BucketS)
	gridTs := s.Ts()
	buyF := float64(buy)
	sellF := float64(sell)

	var condIdx []int
	for i := 0; i < n; i++ {
		if bid[i] <= buyF { // NaN <= buyF is false
			condIdx = append(condIdx, i)
		}
	}
	condTs := make([]float64, 0, len(condIdx))
	safeIdx := make([]int, 0, len(condIdx))
	for _, i := range condIdx {
		t := float64(gridTs[i])
		if t+horizonS <= *askSpanEnd+1e-6 {
			safeIdx = append(safeIdx, i)
			condTs = append(condTs, t)
		}
	}
	nCond := len(safeIdx)
	if nCond == 0 {
		return RoundTripResult{Estimate{0, 0}, nil, 0}
	}

	condW := decay(condTs, now, sellWindowH)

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
	nEff := overlapCapped(condW, spanH, sellWindowH)

	var holdH *float64
	if len(holds) > 0 {
		h := weightedMedian(holds, holdW)
		holdH = &h
	}

	return RoundTripResult{Estimate{p, nEff}, holdH, nCond}
}
