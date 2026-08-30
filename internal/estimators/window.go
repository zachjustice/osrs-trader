package estimators

import "math"

// Window is a fill/touch window and the recency half-life the start
// population inside it is weighted by. They are two different
// statements -- the window is the operator's deadline, the half-life is
// how fast this market goes stale -- and they were one variable until
// a horizon sweep needed to hold one fixed while varying the other.
//
// NewWindow sets both to h, which is the shipped coupling. The
// independence cap keeps reading the window and only the window: how
// many non-overlapping windows fit in the span is a fact about the
// window, not about the weighting.
type Window struct{ H, HalfLifeH float64 }

// NewWindow is the coupled constructor every shipped caller uses: the
// deadline is also the half-life, which is the behaviour every frozen
// fixture in testdata/ was measured under. A caller that wants them apart
// builds the struct literally, and by doing so says so.
func NewWindow(h float64) Window { return Window{H: h, HalfLifeH: h} }

// windowBuckets converts a window length in hours to a whole number of
// buckets: max(1, round(window_hours * 3600 / bucket_seconds)).
//
// The rounding here MUST be half-to-even (banker's rounding), not Go's
// math.Round (half-away-from-zero) -- they disagree exactly at a .5-bucket
// boundary (e.g. a 1.5-bucket window), which is common enough with real
// horizon/bucket combinations to matter. roundHalfToEven wraps
// math.RoundToEven so every boundary rounds consistently, not just most of
// them.
func windowBuckets(windowH float64, bucketS int64) int {
	raw := windowH * 3600.0 / float64(bucketS)
	w := int(roundHalfToEven(raw))
	if w < 1 {
		return 1
	}
	return w
}

// WindowBuckets is the canonical conversion used by all fill/touch windows.
// Exported for consumers that must inspect the same collector grid without
// reimplementing the rounding policy.
func WindowBuckets(windowH float64, bucketS int64) int { return windowBuckets(windowH, bucketS) }

// roundHalfToEven rounds x to the nearest integer, ties toward even.
func roundHalfToEven(x float64) float64 {
	return math.RoundToEven(x)
}

// nanRolling is a NaN-aware rolling extreme (kind = "min"/"max") over the
// forward window that starts at index 1: entry k is the extreme over raw
// indices k+1..k+w — the half-open forward window (t_k, t_k + w*bucket].
// Returns a slice of length len(a)-w (empty if len(a) <= w).
//
// A window that is entirely NaN yields NaN, never a fabricated touch. This
// is the load-bearing property the reference implementation calls out
// explicitly (it fills with ±Inf, takes the extreme, then overwrites
// all-NaN positions with NaN) — reproduced here the same way rather than by
// skipping NaN entries, which would silently narrow the window instead of
// reporting "no data".
func nanRolling(a []float64, w int, kind string) []float64 {
	n := len(a)
	if n <= w {
		return []float64{}
	}
	res := make([]float64, n-w)
	for k := 0; k < n-w; k++ {
		allNaN := true
		var extreme float64
		if kind == "min" {
			extreme = math.Inf(1)
		} else {
			extreme = math.Inf(-1)
		}
		for j := 1; j <= w; j++ {
			v := a[k+j]
			if math.IsNaN(v) {
				continue
			}
			allNaN = false
			if kind == "min" {
				if v < extreme {
					extreme = v
				}
			} else {
				if v > extreme {
					extreme = v
				}
			}
		}
		if allNaN {
			res[k] = math.NaN()
		} else {
			res[k] = extreme
		}
	}
	return res
}
