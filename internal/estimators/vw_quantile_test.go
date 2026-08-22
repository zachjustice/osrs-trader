package estimators

import "testing"

type vwQuantileCase struct {
	Name  string `json:"name"`
	Input struct {
		Prices  []nf    `json:"prices"`
		Weights []nf    `json:"weights"`
		Q       float64 `json:"q"`
	} `json:"input"`
	Output float64 `json:"output"`
}

func TestVWQuantileParity(t *testing.T) {
	var cases []vwQuantileCase
	loadFixture(t, "vw_quantile.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := VWQuantile(toF64(c.Input.Prices), toF64(c.Input.Weights), c.Input.Q)
			assertAlmostEqual(t, c.Name, got, c.Output, epsSlope)
		})
	}
}
