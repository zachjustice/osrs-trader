package series

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

// epsilon is the relative tolerance used for all fixture comparisons in
// this package. This package is plain arithmetic and medians, so results
// are expected to agree with the fixtures to 1e-9 relative error throughout
// — no quantile or slope math lives here (that starts in
// internal/estimators).
const epsilon = 1e-9

// nf is a nullable float64 that decodes a JSON `null` as math.NaN(), used
// throughout the fixtures because NaN is not valid JSON.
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

func toF64Slice(in []nf) []float64 {
	out := make([]float64, len(in))
	for i, v := range in {
		out[i] = float64(v)
	}
	return out
}

// seriesFixture mirrors a MarketSeries's fields as JSON.
type seriesFixture struct {
	Start   int64 `json:"start"`
	BucketS int64 `json:"bucket_s"`
	Bid     []nf  `json:"bid"`
	Ask     []nf  `json:"ask"`
	BidVol  []nf  `json:"bid_vol"`
	AskVol  []nf  `json:"ask_vol"`
}

func (f seriesFixture) toSeries() MarketSeries {
	return New(f.Start, f.BucketS, toF64Slice(f.Bid), toF64Slice(f.Ask), toF64Slice(f.BidVol), toF64Slice(f.AskVol))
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

// almostEqual compares two floats with NaN treated as equal to NaN (both
// "no trade"), and a relative-epsilon comparison otherwise.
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

func assertSliceAlmostEqual(t *testing.T, label string, got, want []float64, eps float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: length mismatch: got %d want %d", label, len(got), len(want))
	}
	for i := range got {
		if !almostEqual(got[i], want[i], eps) {
			t.Errorf("%s[%d]: got %v want %v", label, i, got[i], want[i])
		}
	}
}

func assertSeriesAlmostEqual(t *testing.T, label string, got MarketSeries, want seriesFixture, eps float64) {
	t.Helper()
	if got.Start != want.Start {
		t.Errorf("%s: Start got %d want %d", label, got.Start, want.Start)
	}
	if got.BucketS != want.BucketS {
		t.Errorf("%s: BucketS got %d want %d", label, got.BucketS, want.BucketS)
	}
	assertSliceAlmostEqual(t, label+".bid", got.Bid(), toF64Slice(want.Bid), eps)
	assertSliceAlmostEqual(t, label+".ask", got.Ask(), toF64Slice(want.Ask), eps)
	assertSliceAlmostEqual(t, label+".bidVol", got.BidVol(), toF64Slice(want.BidVol), eps)
	assertSliceAlmostEqual(t, label+".askVol", got.AskVol(), toF64Slice(want.AskVol), eps)
}
