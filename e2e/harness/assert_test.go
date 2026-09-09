package harness

import (
	"math"
	"testing"
)

// TestApproximatelyEqual pins the pure predicate ApproxEqual reports
// through: every non-finite input (NaN or +/-Inf, in got, want, or eps)
// must be false, and a negative eps must be false, even when got == want.
func TestApproximatelyEqual(t *testing.T) {
	inf := math.Inf(1)
	negInf := math.Inf(-1)
	nan := math.NaN()

	cases := []struct {
		name           string
		got, want, eps float64
		wantOK         bool
	}{
		{"equal finite values", 5.0, 5.0, 0.01, true},
		{"finite value inside tolerance", 5.04, 5.0, 0.05, true},
		{"finite value outside tolerance", 5.06, 5.0, 0.05, false},
		{"one-sided NaN, got", nan, 5.0, 0.05, false},
		{"one-sided NaN, want", 5.0, nan, 0.05, false},
		{"two NaNs", nan, nan, 0.05, false},
		{"finite vs positive infinity", 5.0, inf, 0.05, false},
		{"same-signed infinity", inf, inf, 0.05, false},
		{"opposite infinities", inf, negInf, 0.05, false},
		{"negative epsilon", 5.0, 5.0, -0.01, false},
		{"NaN epsilon", 5.0, 5.0, nan, false},
		{"infinite epsilon", 5.0, 500.0, inf, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := approximatelyEqual(c.got, c.want, c.eps)
			if got != c.wantOK {
				t.Errorf("approximatelyEqual(%v, %v, %v) = %v, want %v", c.got, c.want, c.eps, got, c.wantOK)
			}
		})
	}
}
