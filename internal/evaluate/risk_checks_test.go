package evaluate

import (
	"math"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
)

func TestVolumeConcentrationBoundary(t *testing.T) {
	cases := []struct {
		name    string
		maxFrac float64
		want    bool
	}{
		{name: "below", maxFrac: math.Nextafter(MaxBucketVolumeFrac, math.Inf(-1)), want: true},
		{name: "at", maxFrac: MaxBucketVolumeFrac, want: true},
		{name: "above", maxFrac: math.Nextafter(MaxBucketVolumeFrac, math.Inf(1)), want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertBoundaryCheck(t, "volume_concentration", volumeConcentrationPasses(tc.maxFrac), tc.want)
		})
	}
}

func TestMinQtyBoundary(t *testing.T) {
	cases := []struct {
		name string
		qty  int
		want bool
	}{
		{name: "below", qty: 0, want: false},
		{name: "at", qty: 1, want: true},
		{name: "above", qty: 2, want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertBoundaryCheck(t, "min_qty", minQtyPasses(tc.qty), tc.want)
		})
	}
}

func TestHalfLifeBoundary(t *testing.T) {
	cfg := config.Config{SellWindowHours: 1.5}
	cases := []struct {
		name      string
		halfLifeH float64
		want      bool
	}{
		{name: "below", halfLifeH: math.Nextafter(cfg.SellWindowHours, math.Inf(-1)), want: true},
		{name: "at", halfLifeH: cfg.SellWindowHours, want: true},
		{name: "above", halfLifeH: math.Nextafter(cfg.SellWindowHours, math.Inf(1)), want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertBoundaryCheck(t, "half_life", halfLifePasses(tc.halfLifeH, cfg.SellWindowHours), tc.want)
		})
	}
}

func assertBoundaryCheck(t *testing.T, name string, got, want bool) {
	t.Helper()

	evaluation := Evaluation{Checks: []Check{{Name: name, Passed: got}}}
	check := evaluation.Checks[0]
	if check.Name != name {
		t.Fatalf("check name: got %q want %q", check.Name, name)
	}
	if check.Passed != want {
		t.Errorf("%s.Passed: got %v want %v", name, check.Passed, want)
	}

	if !want {
		rejected := evaluation.Rejected()
		if rejected == nil || *rejected != name {
			t.Errorf("first rejection: got %v want %q", rejected, name)
		}
	}
}
