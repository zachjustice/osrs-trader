package calibrate

import (
	"math"
	"sort"
)

// Spearman is the rank correlation coefficient: Pearson's r computed on the
// rank transform of x and y instead of their raw values, with tied values
// assigned the average of the ranks they span (the standard tie-handling;
// without it, an arbitrary tie-break order would silently perturb the
// result). Hand-written rather than pulled from a dependency -- root
// AGENTS.md is explicit that this repo hand-writes its own small numeric
// routines (Hampel filter, Theil-Sen, weighted quantiles) rather than
// adding a Go module for them, and rank correlation belongs in that same
// bucket.
//
// Returns 0 if len(x) != len(y), len(x) < 2, or either series has zero
// variance in its ranks (every value tied) -- a correlation isn't defined
// there, and 0 is the least misleading placeholder (as opposed to NaN,
// which would need every caller to special-case it before formatting).
func Spearman(x, y []float64) float64 {
	if len(x) != len(y) || len(x) < 2 {
		return 0
	}
	rx := rank(x)
	ry := rank(y)
	return pearson(rx, ry)
}

// rank returns the average rank (1-based) of each element of xs, tied
// values sharing the mean of the positions they occupy in sorted order.
func rank(xs []float64) []float64 {
	n := len(xs)
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool { return xs[idx[a]] < xs[idx[b]] })

	ranks := make([]float64, n)
	i := 0
	for i < n {
		j := i
		for j+1 < n && xs[idx[j+1]] == xs[idx[i]] {
			j++
		}
		// Positions i..j (0-based) are tied; their shared rank is the mean
		// of the 1-based positions i+1..j+1.
		avgRank := float64(i+j)/2 + 1
		for k := i; k <= j; k++ {
			ranks[idx[k]] = avgRank
		}
		i = j + 1
	}
	return ranks
}

// pearson is the ordinary linear correlation coefficient. Extracted from
// Spearman rather than inlined so a future caller needing raw Pearson (none
// today) has somewhere to call directly instead of faking a rank transform.
func pearson(x, y []float64) float64 {
	n := float64(len(x))
	if n == 0 {
		return 0
	}
	var sx, sy float64
	for i := range x {
		sx += x[i]
		sy += y[i]
	}
	mx, my := sx/n, sy/n

	var cov, vx, vy float64
	for i := range x {
		dx := x[i] - mx
		dy := y[i] - my
		cov += dx * dy
		vx += dx * dx
		vy += dy * dy
	}
	if vx == 0 || vy == 0 {
		return 0
	}
	return cov / math.Sqrt(vx*vy)
}
