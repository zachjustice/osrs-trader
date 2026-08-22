package estimators

import "math"

// windowBuckets converts a window length in hours to a whole number of
// buckets, matching the reference implementation's
// max(1, int(round(window_hours * 3600 / bucket_seconds))).
//
// Python's round() is banker's rounding (half-to-even); Go's math.Round is
// half-away-from-zero. They disagree exactly at a .5-bucket boundary (e.g.
// a 1.5-bucket window), which is common enough with real horizon/bucket
// combinations to matter. roundHalfToEven wraps math.RoundToEven, which
// implements the same half-to-even rule as Python's round() for floats, so
// this function agrees with the reference at every boundary, not just most
// of them.
func windowBuckets(windowH float64, bucketS int64) int {
	raw := windowH * 3600.0 / float64(bucketS)
	w := int(roundHalfToEven(raw))
	if w < 1 {
		return 1
	}
	return w
}

// roundHalfToEven rounds x to the nearest integer, ties toward even —
// Python's round() semantics for floats.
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
