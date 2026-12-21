package estimators

import (
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

type capturableVolumeCase struct {
	Name  string `json:"name"`
	Input struct {
		Prices []nf    `json:"prices"`
		Vols   []nf    `json:"vols"`
		Level  float64 `json:"level"`
		Side   string  `json:"side"`
	} `json:"input"`
	Output float64 `json:"output"`
}

func TestCapturableVolumeParity(t *testing.T) {
	var cases []capturableVolumeCase
	loadFixture(t, "capturable_volume.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got, err := CapturableVolume(toF64(c.Input.Prices), toF64(c.Input.Vols), c.Input.Level, sideOf(c.Input.Side))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			assertAlmostEqual(t, c.Name, got, c.Output, epsArith)
		})
	}
}

func TestCapturableVolumeUnknownSideErrors(t *testing.T) {
	_, err := CapturableVolume([]float64{1, 2}, []float64{1, 2}, 1.0, series.Side("neither"))
	if err == nil {
		t.Fatal("expected an error for an unknown side, got nil")
	}
}
