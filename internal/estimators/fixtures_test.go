package estimators

import (
	"encoding/json"
	"math"
	"os"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/series"
)

// Tolerances per the migration plan: 1e-9 relative for plain arithmetic,
// 1e-6 where a quantile or a slope is involved (theil_sen_drift,
// vw_quantile, ou_half_life, and anything built on top of the rolling
// windows/decay weights that feed touch_within/round_trip/simulate_flip).
const (
	epsArith = 1e-9
	epsSlope = 1e-6
)

// nf is a nullable float64 that decodes a JSON `null` as math.NaN(), used
// wherever the Python side can legitimately produce NaN (as opposed to
// Optional[None], which decodes as a nil *float64 instead).
type nf float64

func (f *nf) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*f = nf(math.NaN())
		return nil
	}
	var v float64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*f = nf(v)
	return nil
}

func toF64(in []nf) []float64 {
	out := make([]float64, len(in))
	for i, v := range in {
		out[i] = float64(v)
	}
	return out
}

func loadFixture(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("unmarshal fixture %s: %v", name, err)
	}
}

// almostEqual treats NaN as equal to NaN (both mean "no data"/"undefined")
// and otherwise compares with a relative epsilon.
func almostEqual(a, b, eps float64) bool {
	if math.IsNaN(a) && math.IsNaN(b) {
		return true
	}
	if math.IsNaN(a) != math.IsNaN(b) {
		return false
	}
	if a == b {
		return true
	}
	diff := math.Abs(a - b)
	scale := math.Max(math.Abs(a), math.Abs(b))
	if scale == 0 {
		return diff < eps
	}
	return diff/scale < eps
}

func assertAlmostEqual(t *testing.T, label string, got, want, eps float64) {
	t.Helper()
	if !almostEqual(got, want, eps) {
		t.Errorf("%s: got %v want %v", label, got, want)
	}
}

// assertOptFloat compares a Go *float64 against a fixture's nullable float
// (JSON null <-> nil).
func assertOptFloat(t *testing.T, label string, got *float64, want *float64, eps float64) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Errorf("%s: nil-ness mismatch: got %v want %v", label, got, want)
		return
	}
	if got == nil {
		return
	}
	assertAlmostEqual(t, label, *got, *want, eps)
}

func assertBoolPtrEq(t *testing.T, label string, got *bool, want bool) {
	t.Helper()
	if got == nil {
		t.Errorf("%s: got nil bool", label)
		return
	}
	if *got != want {
		t.Errorf("%s: got %v want %v", label, *got, want)
	}
}

// seriesFixture mirrors gen_fixtures.py's series_to_dict output (same shape
// as internal/series's own fixtures, redefined here because it is
// unexported there).
type seriesFixture struct {
	Start   int64 `json:"start"`
	BucketS int64 `json:"bucket_s"`
	Bid     []nf  `json:"bid"`
	Ask     []nf  `json:"ask"`
	BidVol  []nf  `json:"bid_vol"`
	AskVol  []nf  `json:"ask_vol"`
}

func (f seriesFixture) toSeries() series.MarketSeries {
	return series.New(f.Start, f.BucketS, toF64(f.Bid), toF64(f.Ask), toF64(f.BidVol), toF64(f.AskVol))
}

func sideOf(s string) series.Side {
	if s == "bid" {
		return series.Bid
	}
	return series.Ask
}
