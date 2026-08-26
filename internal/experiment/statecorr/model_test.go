package statecorr

import (
	"math"
	"math/rand"
	"testing"
)

// These run in the ordinary `go test ./internal/...` suite: they are
// hermetic and fast. The experiment DRIVERS are gated on an env var
// (driver_test.go) because they touch the operator's real databases, but
// the numerics those drivers rest on must be checked every run — an
// experiment whose solver is wrong produces a confident wrong answer.

func TestSolveSPDRecoversKnownSolution(t *testing.T) {
	// A = [[4,1],[1,3]], x = [1,2] => b = [6,7]
	a := [][]float64{{4, 1}, {1, 3}}
	b := []float64{6, 7}
	x, ok := solveSPD(a, b, 0, false)
	if !ok {
		t.Fatal("decomposition failed on a positive-definite matrix")
	}
	for i, want := range []float64{1, 2} {
		if math.Abs(x[i]-want) > 1e-9 {
			t.Errorf("x[%d] = %v, want %v", i, x[i], want)
		}
	}
}

func TestSolveSPDRejectsSingularMatrix(t *testing.T) {
	// Rank-1: without a ridge there is no Cholesky factor.
	a := [][]float64{{1, 1}, {1, 1}}
	if _, ok := solveSPD(a, []float64{1, 1}, 0, false); ok {
		t.Error("expected failure on a singular matrix")
	}
	// The ridge is what makes one-hot designs solvable at all; if this ever
	// stops holding, every fit in this package silently loses its
	// regularisation.
	if _, ok := solveSPD(a, []float64{1, 1}, 1e-3, true); !ok {
		t.Error("ridge should have made the singular matrix solvable")
	}
}

func TestFitIsotonicPoolsAdjacentViolators(t *testing.T) {
	// Textbook PAV: the decreasing middle pair pools to its mean.
	x := []float64{1, 2, 3, 4}
	y := []float64{1, 3, 2, 4}
	iso := FitIsotonic(x, y)
	got := []float64{iso.Predict(1), iso.Predict(2), iso.Predict(3), iso.Predict(4)}
	want := []float64{1, 2.5, 2.5, 4}
	for i := range want {
		if math.Abs(got[i]-want[i]) > 1e-9 {
			t.Errorf("Predict(%v) = %v, want %v", x[i], got[i], want[i])
		}
	}
}

func TestFitIsotonicIsMonotoneAndClamps(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	var x, y []float64
	for i := 0; i < 500; i++ {
		xi := rng.Float64()
		x = append(x, xi)
		// noisy but increasing
		if rng.Float64() < xi {
			y = append(y, 1)
		} else {
			y = append(y, 0)
		}
	}
	iso := FitIsotonic(x, y)
	prev := math.Inf(-1)
	for i := 0; i <= 100; i++ {
		v := iso.Predict(float64(i) / 100)
		if v < prev-1e-12 {
			t.Fatalf("isotonic fit decreased at %v: %v < %v", float64(i)/100, v, prev)
		}
		prev = v
	}
	// No extrapolation past the fitted range.
	if lo, hi := iso.Predict(-5), iso.Predict(5); lo != iso.Y[0] || hi != iso.Y[len(iso.Y)-1] {
		t.Errorf("expected clamping outside the fitted range, got %v / %v", lo, hi)
	}
}

func TestFitLogisticRecoversCoefficients(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	trueBeta := []float64{-0.5, 1.8}
	var rows [][]float64
	var y []float64
	for i := 0; i < 8000; i++ {
		x := rng.NormFloat64()
		row := []float64{1, x}
		p := sigmoid(trueBeta[0] + trueBeta[1]*x)
		label := 0.0
		if rng.Float64() < p {
			label = 1
		}
		rows = append(rows, row)
		y = append(y, label)
	}
	m := FitLogistic(rows, y, 1e-6, 50)
	for j, want := range trueBeta {
		if math.Abs(m.Beta[j]-want) > 0.12 {
			t.Errorf("beta[%d] = %.3f, want ~%.3f", j, m.Beta[j], want)
		}
	}
}

func TestFitRidgeRecoversCoefficients(t *testing.T) {
	rng := rand.New(rand.NewSource(13))
	var rows [][]float64
	var y []float64
	for i := 0; i < 2000; i++ {
		a, b := rng.NormFloat64(), rng.NormFloat64()
		rows = append(rows, []float64{1, a, b})
		y = append(y, 2.0-1.5*a+0.75*b+0.01*rng.NormFloat64())
	}
	m := FitRidge(rows, y, 1e-8)
	for j, want := range []float64{2.0, -1.5, 0.75} {
		if math.Abs(m.Beta[j]-want) > 0.02 {
			t.Errorf("beta[%d] = %.4f, want ~%.4f", j, m.Beta[j], want)
		}
	}
}

func TestBucketerAssignsNaNItsOwnColumn(t *testing.T) {
	rows := [][]float64{{1}, {2}, {3}, {4}, {5}, {6}, {7}, {8}, {9}, {10}}
	b := FitBucketer(rows, 5)
	if w := b.Width(1); w != 2+6 {
		t.Fatalf("Width = %d, want %d", w, 2+6)
	}
	nan := b.Encode(0.5, []float64{math.NaN()})
	if nan[2+5] != 1 {
		t.Error("NaN should land in the dedicated final bucket")
	}
	low := b.Encode(0.5, []float64{1})
	if low[2+0] != 1 {
		t.Error("the smallest value should land in bucket 0")
	}
	high := b.Encode(0.5, []float64{10})
	if high[2+4] != 1 {
		t.Error("the largest value should land in the last non-NaN bucket")
	}
	// Exactly one indicator per feature, always.
	for _, row := range [][]float64{nan, low, high} {
		sum := 0.0
		for _, v := range row[2:] {
			sum += v
		}
		if sum != 1 {
			t.Errorf("expected exactly one active indicator, got %v", sum)
		}
	}
}

func TestBucketerEdgesComeFromTrainingOnly(t *testing.T) {
	// A bucketer fit on one distribution must encode a shifted
	// distribution with the ORIGINAL cut points; if it silently re-fit,
	// every value below would land mid-range instead of in bucket 0.
	train := [][]float64{{10}, {20}, {30}, {40}, {50}}
	b := FitBucketer(train, 5)
	shifted := b.Encode(0.5, []float64{-100})
	if shifted[2+0] != 1 {
		t.Error("out-of-sample low value should fall in the lowest training bucket")
	}
}
