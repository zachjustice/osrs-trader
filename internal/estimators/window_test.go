package estimators

import "testing"

type windowBucketsCase struct {
	Name  string `json:"name"`
	Input struct {
		WindowH float64 `json:"window_h"`
		BucketS int64   `json:"bucket_s"`
	} `json:"input"`
	Output int `json:"output"`
}

// TestWindowBucketsParity pins _window_buckets, including the
// banker's-rounding boundaries (1.5, 2.5, 3.5 buckets) where Python's
// round() and Go's math.Round disagree. windowBuckets must use
// math.RoundToEven, not math.Round, or these cases fail.
func TestWindowBucketsParity(t *testing.T) {
	var cases []windowBucketsCase
	loadFixture(t, "window_buckets.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := windowBuckets(c.Input.WindowH, c.Input.BucketS)
			if got != c.Output {
				t.Errorf("got %d want %d", got, c.Output)
			}
		})
	}
}

type nanRollingCase struct {
	Name  string `json:"name"`
	Input struct {
		A    []nf   `json:"a"`
		W    int    `json:"w"`
		Kind string `json:"kind"`
	} `json:"input"`
	Output []nf `json:"output"`
}

func TestNanRollingParity(t *testing.T) {
	var cases []nanRollingCase
	loadFixture(t, "nan_rolling.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := nanRolling(toF64(c.Input.A), c.Input.W, c.Input.Kind)
			want := toF64(c.Output)
			if len(got) != len(want) {
				t.Fatalf("length mismatch: got %d want %d", len(got), len(want))
			}
			for i := range got {
				if !almostEqual(got[i], want[i], epsArith) {
					t.Errorf("[%d]: got %v want %v", i, got[i], want[i])
				}
			}
		})
	}
}
