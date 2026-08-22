package series

import "testing"

func TestConstantsParity(t *testing.T) {
	var want struct {
		HampelWindow int     `json:"HAMPEL_WINDOW"`
		HampelK      float64 `json:"HAMPEL_K"`
		MADScale     float64 `json:"MAD_SCALE"`
	}
	loadFixture(t, "constants.json", &want)

	if HampelWindow != want.HampelWindow {
		t.Errorf("HampelWindow: got %d want %d", HampelWindow, want.HampelWindow)
	}
	if HampelK != want.HampelK {
		t.Errorf("HampelK: got %v want %v", HampelK, want.HampelK)
	}
	if MADScale != want.MADScale {
		t.Errorf("MADScale: got %v want %v", MADScale, want.MADScale)
	}
}
