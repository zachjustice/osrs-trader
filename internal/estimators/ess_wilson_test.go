package estimators

import "testing"

type essCase struct {
	Name  string `json:"name"`
	Input struct {
		Weights *[]nf `json:"weights"`
	} `json:"input"`
	Output float64 `json:"output"`
}

func TestEffectiveSampleSizeParity(t *testing.T) {
	var cases []essCase
	loadFixture(t, "effective_sample_size.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			var w []float64
			if c.Input.Weights != nil {
				w = toF64(*c.Input.Weights)
			}
			got := EffectiveSampleSize(w)
			assertAlmostEqual(t, c.Name, got, c.Output, epsArith)
		})
	}
}

type wilsonCase struct {
	Name  string `json:"name"`
	Input struct {
		PHat float64 `json:"p_hat"`
		NEff float64 `json:"n_eff"`
		Z    float64 `json:"z"`
	} `json:"input"`
	Output float64 `json:"output"`
}

func TestWilsonLowerBoundParity(t *testing.T) {
	var cases []wilsonCase
	loadFixture(t, "wilson_lower_bound.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := WilsonLowerBound(c.Input.PHat, c.Input.NEff, c.Input.Z)
			assertAlmostEqual(t, c.Name, got, c.Output, epsArith)
		})
	}
}

// TestWilsonLowerBoundFrozenInvariant pins the documented invariant
// directly, independent of the fixture: LCB(1.0, 5) == 0.833 at the frozen
// WilsonZ. If this ever fails, WilsonZ or the formula drifted.
func TestWilsonLowerBoundFrozenInvariant(t *testing.T) {
	got := WilsonLowerBound(1.0, 5.0, WilsonZ)
	want := 0.833
	if diff := got - want; diff > 5e-4 || diff < -5e-4 {
		t.Errorf("LCB(1.0, 5) = %v, want ~%v", got, want)
	}
}
