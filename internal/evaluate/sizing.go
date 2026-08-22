package evaluate

import (
	"math"

	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/series"
)

// conservativeFlow is the conservative capturable volume over the buy
// window on one side. It takes a LOW quantile (VolumeQuantile ~ Q25) of
// the recency-weighted per-bucket volume that traded at-or-better than
// level — a per-bucket level the market beats in most active buckets —
// then scales it to the horizon by the recency-weighted count of active
// buckets expected there (freq * bucketsInHorizon, where freq is the
// capturable weight as a fraction of the full decayed grid wGrid). This is
// the mean flow's capturable_weight/wGrid*bucketsInHorizon with the
// per-bucket MEAN replaced by its Q25 — a conservative haircut (the
// Wilson-lower-bound idea), not the mean the fill probabilities never
// assume. No flow at level -> 0.0 (the liquidity gate then drops it).
func conservativeFlow(prices, vols, weights []float64, level float64, side series.Side, wGrid, bucketsInHorizon float64) float64 {
	var v, w []float64
	for i, p := range prices {
		var hit bool
		if side == series.Bid {
			hit = p <= level
		} else {
			hit = p >= level
		}
		if hit {
			v = append(v, vols[i])
			w = append(w, weights[i])
		}
	}
	var vsum, wsum float64
	for _, x := range v {
		vsum += x
	}
	for _, x := range w {
		wsum += x
	}
	if vsum <= 0 || wsum <= 0 {
		return 0.0
	}
	q := estimators.VWQuantile(v, w, VolumeQuantile) // low per-active-bucket volume
	freq := wsum / wGrid                             // recency-weighted active fraction
	return q * freq * bucketsInHorizon
}

// SizeQty sizes a quote from a CONSERVATIVE volume — the ONLY producer of
// Quote.Qty (see the package doc comment, "Sizing is conservative on
// purpose").
//
// s must be the CLEANED, lookback-sliced 5m series (callers pass
// s5m.Clean() after slicing to the lookback window). windowH is the buy
// window (cfg.HorizonHours). limit is the buy-limit cap (nil means
// unlimited).
//
// conservativeFlow runs per side on the cleaned data with vol*recency
// (VolumeHalfLifeH, matched to the buy window) weights: a low quantile
// (VolumeQuantile ~ Q25) of per-bucket capturable volume scaled to the
// horizon -> min(capBuy, capSell) (the thinner side) = FullFlow -> qty =
// min(limit, max(QueueShare*FullFlow, min(FullFlow, ImpactFreeUnits))),
// then gold caps happen later in CapQuoteToBudget/Allocate.
func SizeQty(s series.MarketSeries, buy, sell int, windowH, now float64, limit *int64) Sizing {
	totalBuckets := int(LookbackHours / Bucket5mHours)
	if totalBuckets < 1 {
		totalBuckets = 1
	}
	bucketsInHorizon := windowH / Bucket5mHours
	// Volume flow and its grid normalizer share VolumeHalfLifeH: both
	// weight per-bucket volume over the buy window, not the 1h price
	// half-life.
	wGrid := gridDecayTotal(totalBuckets, Bucket5mHours, VolumeHalfLifeH)

	ts := s.Ts()
	bidP, bidV, bidTs := observed(s.Bid(), s.BidVol(), ts)
	askP, askV, askTs := observed(s.Ask(), s.AskVol(), ts)
	wBid := decayWeights(toFloat64(bidTs), now, VolumeHalfLifeH)
	wAsk := decayWeights(toFloat64(askTs), now, VolumeHalfLifeH)

	capBuy := conservativeFlow(bidP, bidV, wBid, float64(buy), series.Bid, wGrid, bucketsInHorizon)
	capSell := conservativeFlow(askP, askV, wAsk, float64(sell), series.Ask, wGrid, bucketsInHorizon)
	fullFlow := math.Min(capBuy, capSell)

	// Below ImpactFreeUnits, size to the thinner side's FULL conservative
	// flow; the queue-share fraction only binds beyond that. No flow -> 0.
	flowQty := math.Max(estimators.QueueShare*fullFlow, math.Min(fullFlow, ImpactFreeUnits))

	var qty int
	if limit != nil {
		qty = int(math.Min(float64(*limit), flowQty))
	} else {
		qty = int(flowQty)
	}
	return Sizing{Qty: qty, FullFlow: fullFlow}
}
