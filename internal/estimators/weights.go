package estimators

import (
	"math"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// decay is the reference's decay_weights evaluated on an explicit
// timestamp array: 1.0 at now, halving every halfLifeH hours further back.
// halfLifeH <= 0 returns uniform weights of 1.0.
func decay(ts []float64, now, halfLifeH float64) []float64 {
	n := len(ts)
	out := make([]float64, n)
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

// spanHoursOf is the reference's start_span_hours: hours spanned by a start
// population. 0.0 for fewer than 2 points.
func spanHoursOf(starts []float64) float64 {
	if len(starts) < 2 {
		return 0.0
	}
	mn, mx := starts[0], starts[0]
	for _, v := range starts {
		if v < mn {
			mn = v
		}
		if v > mx {
			mx = v
		}
	}
	return (mx - mn) / 3600.0
}

// overlapCapped is the reference's overlap_capped_n_eff: min(Kish ESS,
// span/window).
func overlapCapped(weights []float64, spanH, windowH float64) float64 {
	kish := EffectiveSampleSize(weights)
	if windowH <= 0 {
		return kish
	}
	r := spanH / windowH
	if kish < r {
		return kish
	}
	return r
}

// weightedMedian is the reference's _weighted_median: the smallest value
// whose cumulative weight reaches half. Falls back to the plain median when
// total weight is <= 0.
func weightedMedian(values, weights []float64) float64 {
	n := len(values)
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return values[idx[a]] < values[idx[b]] })

	var total float64
	for _, w := range weights {
		total += w
	}
	if total <= 0 {
		return median(values)
	}
	cum := make([]float64, n)
	var running float64
	for i, j := range idx {
		running += weights[j]
		cum[i] = running / total
	}
	pos := sort.Search(n, func(i int) bool { return cum[i] >= 0.5 })
	if pos >= n {
		pos = n - 1
	}
	return values[idx[pos]]
}

// lastValidTs is the timestamp of the last non-NaN entry of arr on s's
// grid — the reference's ask_ts.max() (or the equivalent for whichever side
// arr represents). nil if arr has no non-NaN entry.
func lastValidTs(s series.MarketSeries, arr []float64) *float64 {
	lastIdx := -1
	for i, v := range arr {
		if !math.IsNaN(v) {
			lastIdx = i
		}
	}
	if lastIdx == -1 {
		return nil
	}
	t := float64(s.Start + int64(lastIdx)*s.BucketS)
	return &t
}
