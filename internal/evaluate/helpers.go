package evaluate

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/series"
)

// observed is the sparse observed subsequence (non-NaN price AND vol >= 1)
// of a dense per-side (price, vol, ts) triple — exactly the per-side arrays
// MarketSeries.Clean's output carries. The three inputs must have equal
// length.
func observed(price, vol []float64, ts []int64) (op, ov []float64, ots []int64) {
	for i := range price {
		if !math.IsNaN(price[i]) && vol[i] >= 1 {
			op = append(op, price[i])
			ov = append(ov, vol[i])
			ots = append(ots, ts[i])
		}
	}
	return
}

// toFloat64 converts a unix-second []int64 timestamp slice to []float64,
// for feeding decayWeights / TheilSenDrift.
func toFloat64(a []int64) []float64 {
	out := make([]float64, len(a))
	for i, v := range a {
		out[i] = float64(v)
	}
	return out
}

// filterNaN drops NaN entries, preserving order.
func filterNaN(a []float64) []float64 {
	out := make([]float64, 0, len(a))
	for _, v := range a {
		if !math.IsNaN(v) {
			out = append(out, v)
		}
	}
	return out
}

// countNonNaN counts non-NaN entries.
func countNonNaN(a []float64) int {
	n := 0
	for _, v := range a {
		if !math.IsNaN(v) {
			n++
		}
	}
	return n
}

// decayWeights is the reference's decay_weights (flip.estimators._decay)
// re-implemented locally: 1.0 at now, halving every halfLifeH hours
// further back. halfLifeH <= 0 returns uniform weights of 1.0. The
// estimators package's own equivalent (decay) is unexported, so this
// package carries its own copy of the same three-line formula rather than
// reaching across the package boundary for it.
func decayWeights(ts []float64, now, halfLifeH float64) []float64 {
	out := make([]float64, len(ts))
	if halfLifeH <= 0 {
		for i := range out {
			out[i] = 1.0
		}
		return out
	}
	for i, t := range ts {
		ageH := (now - t) / 3600.0
		if ageH < 0 {
			ageH = 0
		}
		out[i] = math.Pow(0.5, ageH/halfLifeH)
	}
	return out
}

// gridDecayTotal is the reference's model.grid_decay_total: the total
// decay weight of a full regular bucket grid ending at now — the sizing
// normalizer SizeQty's conservativeFlow divides by.
func gridDecayTotal(totalBuckets int, bucketHours, halfLifeHours float64) float64 {
	if halfLifeHours <= 0 {
		return float64(totalBuckets)
	}
	r := math.Pow(0.5, bucketHours/halfLifeHours)
	return (1 - math.Pow(r, float64(totalBuckets))) / (1 - r)
}

// cleanLevel is a volume-weighted quantile on the CLEANED side with
// vol*recency weights (half-life LevelHalfLifeH). side == series.Bid uses
// quantile q (buy); series.Ask uses 1-q (sell) — the caller passes the
// already-adjusted q. Matches the reference's
// vw_quantile(prices, vols*decay_weights(ts, now, hl), q) exactly (levels
// are cleaned in both). Returns nil if the side has no observed buckets.
func cleanLevel(sClean series.MarketSeries, now, q float64, side series.Side) *float64 {
	ts := sClean.Ts()
	var price, vol []float64
	var ots []int64
	if side == series.Bid {
		price, vol, ots = observed(sClean.Bid(), sClean.BidVol(), ts)
	} else {
		price, vol, ots = observed(sClean.Ask(), sClean.AskVol(), ts)
	}
	if len(price) == 0 {
		return nil
	}
	w := decayWeights(toFloat64(ots), now, LevelHalfLifeH)
	weighted := make([]float64, len(vol))
	for i := range vol {
		weighted[i] = vol[i] * w[i]
	}
	v := estimators.VWQuantile(price, weighted, q)
	return &v
}

// rawQuantile is the reference's unweighted volume-weighted quantile on a
// cleaned side (vw_quantile(prices, vols, q), no recency) — used for the
// divergence band. Returns 0.0 if the side has no observed buckets,
// matching the reference.
func rawQuantile(sClean series.MarketSeries, side series.Side, q float64) float64 {
	ts := sClean.Ts()
	var price, vol []float64
	if side == series.Bid {
		price, vol, _ = observed(sClean.Bid(), sClean.BidVol(), ts)
	} else {
		price, vol, _ = observed(sClean.Ask(), sClean.AskVol(), ts)
	}
	if len(price) == 0 {
		return 0.0
	}
	return estimators.VWQuantile(price, vol, q)
}

// coverage is the reference's _coverage: observed buckets / expected
// buckets over the lookback window. The dense grid may be shorter than the
// full lookback (the item's data starts partway in), so the denominator is
// the FULL lookback bucket count, not the grid's own length.
func coverage(sClean series.MarketSeries, side series.Side) float64 {
	totalBuckets := int(LookbackHours / Bucket5mHours)
	if totalBuckets < 1 {
		totalBuckets = 1
	}
	var arr, vol []float64
	if side == series.Bid {
		arr, vol = sClean.Bid(), sClean.BidVol()
	} else {
		arr, vol = sClean.Ask(), sClean.AskVol()
	}
	n := 0
	for i := range arr {
		if !math.IsNaN(arr[i]) && vol[i] >= 1 {
			n++
		}
	}
	return float64(n) / float64(totalBuckets)
}

// maxBucketVolFrac is the reference's _max_bucket_vol_frac: the largest
// single-bucket share of total (bid+ask) cleaned volume.
func maxBucketVolFrac(sClean series.MarketSeries) float64 {
	ts := sClean.Ts()
	_, bidV, bidT := observed(sClean.Bid(), sClean.BidVol(), ts)
	_, askV, askT := observed(sClean.Ask(), sClean.AskVol(), ts)

	var totalVol float64
	for _, v := range bidV {
		totalVol += v
	}
	for _, v := range askV {
		totalVol += v
	}
	if totalVol <= 0 {
		return 0.0
	}
	byBucket := make(map[int64]float64)
	for i, t := range bidT {
		byBucket[t] += bidV[i]
	}
	for i, t := range askT {
		byBucket[t] += askV[i]
	}
	if len(byBucket) == 0 {
		return 0.0
	}
	var maxV float64
	for _, v := range byBucket {
		if v > maxV {
			maxV = v
		}
	}
	return maxV / totalVol
}

// median is numpy.median: sorts a copy and, for an even-length input,
// averages the two middle elements. NaN for an empty input.
func median(vals []float64) float64 {
	n := len(vals)
	if n == 0 {
		return math.NaN()
	}
	sorted := make([]float64, n)
	copy(sorted, vals)
	sort.Float64s(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2.0
}

// spreadPlan is one integer (buy, sell) candidate spreadPlans derived from
// a single SpreadAlphas fraction.
type spreadPlan struct {
	Buy, Sell int
	Alpha     float64
}

// spreadPlans derives SpreadAlphas' price levels around the item's own
// bid-ask spread. bidRef and askRef are the median (q=0.5) cleaned bid/ask
// levels — cleanLevel is reused for BOTH anchors rather than re-derived,
// so the wide grid is priced by the same quoter QGrid uses, anchored
// differently, not a second quoting mechanism.
//
// Returns no plans when either anchor is missing (the side has no cleaned
// buckets at all — cleanLevel returns nil) or when the spread is <= 0 (a
// crossed or zero-width book has nothing to search around). A returned
// plan's Buy < Sell is NOT guaranteed — see the SpreadAlphas doc comment
// for why the levels can round onto each other or cross, and for why the
// net > 0 screen, not the alpha cap, is what actually removes a bad one.
// These diagonal plans are also not priced directly; candidatePlans folds
// their Buy/Sell into a level union it crosses with QGrid's own levels —
// see candidatePlans.
func spreadPlans(sClean series.MarketSeries, now float64) []spreadPlan {
	bidRef := cleanLevel(sClean, now, 0.5, series.Bid)
	askRef := cleanLevel(sClean, now, 0.5, series.Ask)
	if bidRef == nil || askRef == nil {
		return nil
	}
	spread := *askRef - *bidRef
	if spread <= 0 {
		return nil
	}
	plans := make([]spreadPlan, 0, len(SpreadAlphas))
	for _, a := range SpreadAlphas {
		plans = append(plans, spreadPlan{
			Buy:   int(math.Round(*bidRef + a*spread)),
			Sell:  int(math.Round(*askRef - a*spread)),
			Alpha: a,
		})
	}
	return plans
}

// --- explain detail-string formatting -----------------------------------
//
// A handful of Check.Detail strings embed a bare code constant. Those
// strings must always carry a decimal point on a float value (1.0, never
// just 1); Go's %g does not do this on its own. floatDetail renders a float
// that way. It is not a general-purpose formatter — only good enough for
// the finite, low-precision values evaluate.go actually formats with it.

func floatDetail(v float64) string {
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

// floatDetailG is the shortest round-trip representation of v, WITHOUT
// floatDetail's forced trailing ".0" for integer-valued floats.
func floatDetailG(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// tupleDetail renders a 2-tuple of floats as "(a, b)".
func tupleDetail(a, b float64) string {
	return "(" + floatDetail(a) + ", " + floatDetail(b) + ")"
}

// commaInt formats an int64 with thousands separators (e.g. "1,234,567").
func commaInt(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n, 10)
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

// commaFloat0 formats a float rounded to the nearest integer (half-to-even)
// with thousands separators (e.g. "1,234,567").
func commaFloat0(v float64) string {
	return commaInt(int64(math.RoundToEven(v)))
}
