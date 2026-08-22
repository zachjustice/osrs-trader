package estimators

import (
	"math"
	"testing"
)

type theilSenDriftCase struct {
	Name  string `json:"name"`
	Input struct {
		Mid        []nf `json:"mid"`
		TimesHours []nf `json:"times_hours"`
	} `json:"input"`
	Output      *float64 `json:"output"`
	OutputIsNaN bool     `json:"output_is_nan"`
}

func TestTheilSenDriftParity(t *testing.T) {
	var cases []theilSenDriftCase
	loadFixture(t, "theil_sen_drift.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := TheilSenDrift(toF64(c.Input.Mid), toF64(c.Input.TimesHours))
			if c.OutputIsNaN {
				if !math.IsNaN(got) {
					t.Errorf("got %v, want NaN", got)
				}
				return
			}
			assertAlmostEqual(t, c.Name, got, *c.Output, epsSlope)
		})
	}
}
