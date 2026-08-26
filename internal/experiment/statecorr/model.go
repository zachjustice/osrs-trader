package statecorr

import (
	"math"
	"sort"
)

// --- numerics ------------------------------------------------------------
//
// Hand-written for the reason the rest of this repo's numerics are (root
// CLAUDE.md): a dependency is not the way to avoid writing a solver. All of
// it is small and dense — the design deliberately caps the model at a few
// dozen columns, so an O(n^3) Cholesky on an 80x80 normal-equation matrix
// is not a bottleneck worth a library.

// solveSPD solves (A + ridge*I) x = b for a symmetric positive-definite A
// by Cholesky decomposition, and reports whether it succeeded. The ridge
// term is added to the diagonal in place of a separate regularisation step,
// which is what makes the decomposition safe on the rank-deficient matrices
// one-hot encoding routinely produces.
//
// penalizeFirst=false leaves A[0][0] unpenalized: column 0 is the
// intercept, and shrinking it toward zero would drag every prediction
// toward p=0.5 rather than toward the base rate.
func solveSPD(a [][]float64, b []float64, ridge float64, penalizeFirst bool) ([]float64, bool) {
	n := len(b)
	m := make([][]float64, n)
	for i := range m {
		m[i] = make([]float64, n)
		copy(m[i], a[i])
		if i > 0 || penalizeFirst {
			m[i][i] += ridge
		}
	}
	// Cholesky: m = L L'
	l := make([][]float64, n)
	for i := range l {
		l[i] = make([]float64, n)
	}
	for i := 0; i < n; i++ {
		for j := 0; j <= i; j++ {
			s := m[i][j]
			for k := 0; k < j; k++ {
				s -= l[i][k] * l[j][k]
			}
			if i == j {
				if s <= 1e-12 {
					return nil, false
				}
				l[i][i] = math.Sqrt(s)
			} else {
				l[i][j] = s / l[j][j]
			}
		}
	}
	// forward, then back substitution
	y := make([]float64, n)
	for i := 0; i < n; i++ {
		s := b[i]
		for k := 0; k < i; k++ {
			s -= l[i][k] * y[k]
		}
		y[i] = s / l[i][i]
	}
	x := make([]float64, n)
	for i := n - 1; i >= 0; i-- {
		s := y[i]
		for k := i + 1; k < n; k++ {
			s -= l[k][i] * x[k]
		}
		x[i] = s / l[i][i]
	}
	return x, true
}

func sigmoid(z float64) float64 {
	if z >= 0 {
		return 1 / (1 + math.Exp(-z))
	}
	e := math.Exp(z)
	return e / (1 + e)
}

const logitEps = 1e-6

func logit(p float64) float64 {
	p = math.Max(logitEps, math.Min(1-logitEps, p))
	return math.Log(p / (1 - p))
}

// --- isotonic ------------------------------------------------------------

// Isotonic is a monotone step function fit by pool-adjacent-violators. It
// is the first stage of each probability head: it re-maps the baseline
// probability onto the realized frequency without assuming any functional
// form, so the logistic stage that follows is correcting an already
// unbiased input rather than spending its capacity undoing a systematic
// level error.
type Isotonic struct {
	X []float64 // block right edges, ascending
	Y []float64 // fitted value per block, non-decreasing
}

// FitIsotonic fits y on x (both same length) by PAV. Ties in x are pooled
// before fitting, so the result is a function of x rather than of input
// order.
func FitIsotonic(x, y []float64) *Isotonic {
	type pt struct{ x, y, w float64 }
	pts := make([]pt, 0, len(x))
	for i := range x {
		if math.IsNaN(x[i]) || math.IsNaN(y[i]) {
			continue
		}
		pts = append(pts, pt{x[i], y[i], 1})
	}
	if len(pts) == 0 {
		return &Isotonic{}
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].x < pts[j].x })

	// pool exact ties in x
	merged := pts[:0:0]
	for _, p := range pts {
		if n := len(merged); n > 0 && merged[n-1].x == p.x {
			last := &merged[n-1]
			last.y = (last.y*last.w + p.y*p.w) / (last.w + p.w)
			last.w += p.w
			continue
		}
		merged = append(merged, p)
	}

	// PAV
	blocks := merged[:0:0]
	for _, p := range merged {
		blocks = append(blocks, p)
		for len(blocks) > 1 {
			a, b := blocks[len(blocks)-2], blocks[len(blocks)-1]
			if a.y <= b.y {
				break
			}
			pooled := pt{x: b.x, y: (a.y*a.w + b.y*b.w) / (a.w + b.w), w: a.w + b.w}
			blocks = blocks[:len(blocks)-2]
			blocks = append(blocks, pooled)
		}
	}
	iso := &Isotonic{X: make([]float64, len(blocks)), Y: make([]float64, len(blocks))}
	for i, b := range blocks {
		iso.X[i], iso.Y[i] = b.x, b.y
	}
	return iso
}

// Predict returns the fitted value at x, clamped to the fitted range at
// both ends (no extrapolation — a monotone fit says nothing about what
// happens beyond the data it saw).
func (iso *Isotonic) Predict(x float64) float64 {
	if len(iso.X) == 0 || math.IsNaN(x) {
		return math.NaN()
	}
	i := sort.SearchFloat64s(iso.X, x)
	if i >= len(iso.X) {
		return iso.Y[len(iso.Y)-1]
	}
	return iso.Y[i]
}

// --- bucketing -----------------------------------------------------------

// Bucketer assigns each continuous feature to one of NBuckets quantile
// bins, plus a dedicated bin for NaN.
//
// The NaN bin is not a convenience. "No recent asks traded" is a real and
// common market state, and it is systematically different from the median
// state; imputing it to a mean would tell the model that a silent book
// looks typical, which is the opposite of true.
//
// Edges are computed on the TRAINING split only and then applied unchanged
// to tune and evaluation splits — recomputing them per split would leak the
// evaluation period's distribution into its own encoding.
type Bucketer struct {
	NBuckets int
	Edges    [][]float64 // per feature, NBuckets-1 interior cut points
}

// FitBucketer computes quantile cut points per feature over rows.
func FitBucketer(rows [][]float64, nBuckets int) *Bucketer {
	if nBuckets < 2 {
		nBuckets = 2
	}
	nf := 0
	if len(rows) > 0 {
		nf = len(rows[0])
	}
	b := &Bucketer{NBuckets: nBuckets, Edges: make([][]float64, nf)}
	for j := 0; j < nf; j++ {
		col := make([]float64, 0, len(rows))
		for _, r := range rows {
			if !math.IsNaN(r[j]) {
				col = append(col, r[j])
			}
		}
		sort.Float64s(col)
		edges := make([]float64, 0, nBuckets-1)
		for k := 1; k < nBuckets; k++ {
			if len(col) == 0 {
				edges = append(edges, math.NaN())
				continue
			}
			idx := int(float64(k) / float64(nBuckets) * float64(len(col)))
			if idx >= len(col) {
				idx = len(col) - 1
			}
			edges = append(edges, col[idx])
		}
		b.Edges[j] = edges
	}
	return b
}

// Width is the number of encoded columns: an intercept, the isotonic-mapped
// baseline in logit space, then (NBuckets+1) indicators per feature.
func (b *Bucketer) Width(nFeatures int) int {
	return 2 + nFeatures*(b.NBuckets+1)
}

// Encode maps (baseline probability, raw features) to the design row.
// Column 0 is the intercept, column 1 the isotonic-corrected baseline in
// logit space, and the rest are one-hot bucket indicators.
func (b *Bucketer) Encode(basePrior float64, feat []float64) []float64 {
	row := make([]float64, b.Width(len(feat)))
	row[0] = 1
	row[1] = logit(basePrior)
	for j, v := range feat {
		off := 2 + j*(b.NBuckets+1)
		if math.IsNaN(v) {
			row[off+b.NBuckets] = 1
			continue
		}
		k := 0
		for k < len(b.Edges[j]) && !math.IsNaN(b.Edges[j][k]) && v >= b.Edges[j][k] {
			k++
		}
		if k >= b.NBuckets {
			k = b.NBuckets - 1
		}
		row[off+k] = 1
	}
	return row
}

// --- logistic regression -------------------------------------------------

// Logistic is an L2-penalised logistic regression fit by iteratively
// reweighted least squares.
type Logistic struct {
	Beta []float64
}

// FitLogistic runs IRLS to convergence or maxIter, whichever comes first.
// Rows are the encoded design matrix; y is 0/1.
//
// IRLS rather than gradient descent because the problem is tiny and
// well-conditioned once ridged: it converges in a handful of iterations
// with no step size to tune, which matters for an experiment whose whole
// claim rests on not having quietly tuned anything on the evaluation set.
func FitLogistic(rows [][]float64, y []float64, ridge float64, maxIter int) *Logistic {
	if len(rows) == 0 {
		return &Logistic{}
	}
	p := len(rows[0])
	beta := make([]float64, p)

	xtwx := make([][]float64, p)
	for i := range xtwx {
		xtwx[i] = make([]float64, p)
	}
	xtwz := make([]float64, p)

	for iter := 0; iter < maxIter; iter++ {
		for i := range xtwx {
			for j := range xtwx[i] {
				xtwx[i][j] = 0
			}
			xtwz[i] = 0
		}
		for n, row := range rows {
			eta := 0.0
			for j, v := range row {
				if v != 0 {
					eta += v * beta[j]
				}
			}
			mu := sigmoid(eta)
			w := mu * (1 - mu)
			if w < 1e-8 {
				w = 1e-8
			}
			z := eta + (y[n]-mu)/w
			wz := w * z
			// One-hot rows are overwhelmingly zero; skipping zero entries
			// turns the accumulation from O(p^2) into O(nnz^2).
			var nz []int
			for j, v := range row {
				if v != 0 {
					nz = append(nz, j)
				}
			}
			for _, j := range nz {
				xtwz[j] += row[j] * wz
				for _, k := range nz {
					xtwx[j][k] += row[j] * w * row[k]
				}
			}
		}
		next, ok := solveSPD(xtwx, xtwz, ridge, false)
		if !ok {
			break
		}
		var delta float64
		for j := range beta {
			delta = math.Max(delta, math.Abs(next[j]-beta[j]))
		}
		beta = next
		if delta < 1e-6 {
			break
		}
	}
	return &Logistic{Beta: beta}
}

// Predict returns the fitted probability for one encoded row.
func (m *Logistic) Predict(row []float64) float64 {
	eta := 0.0
	for j, v := range row {
		if v != 0 && j < len(m.Beta) {
			eta += v * m.Beta[j]
		}
	}
	return sigmoid(eta)
}

// --- ridge regression ----------------------------------------------------

// Ridge is an L2-penalised linear model, used for the two continuous heads
// (buy wait and round-trip P&L).
type Ridge struct {
	Beta []float64
}

// FitRidge solves the penalised normal equations directly.
func FitRidge(rows [][]float64, y []float64, ridge float64) *Ridge {
	if len(rows) == 0 {
		return &Ridge{}
	}
	p := len(rows[0])
	xtx := make([][]float64, p)
	for i := range xtx {
		xtx[i] = make([]float64, p)
	}
	xty := make([]float64, p)
	for n, row := range rows {
		var nz []int
		for j, v := range row {
			if v != 0 {
				nz = append(nz, j)
			}
		}
		for _, j := range nz {
			xty[j] += row[j] * y[n]
			for _, k := range nz {
				xtx[j][k] += row[j] * row[k]
			}
		}
	}
	beta, ok := solveSPD(xtx, xty, ridge, false)
	if !ok {
		return &Ridge{Beta: make([]float64, p)}
	}
	return &Ridge{Beta: beta}
}

// Predict returns the fitted value for one encoded row.
func (m *Ridge) Predict(row []float64) float64 {
	out := 0.0
	for j, v := range row {
		if v != 0 && j < len(m.Beta) {
			out += v * m.Beta[j]
		}
	}
	return out
}
