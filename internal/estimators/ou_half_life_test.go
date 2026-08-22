package estimators

import "testing"

type ouHalfLifeCase struct {
	Name  string `json:"name"`
	Input struct {
		Mid         []nf    `json:"mid"`
		BucketHours float64 `json:"bucket_hours"`
	} `json:"input"`
	Output *float64 `json:"output"`
}

func TestOUHalfLifeParity(t *testing.T) {
	var cases []ouHalfLifeCase
	loadFixture(t, "ou_half_life.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got, ok := OUHalfLife(toF64(c.Input.Mid), c.Input.BucketHours)
			if (c.Output == nil) != !ok {
				t.Fatalf("presence mismatch: got ok=%v (value %v), want present=%v", ok, got, c.Output != nil)
			}
			if c.Output != nil {
				assertAlmostEqual(t, c.Name, got, *c.Output, epsSlope)
			}
		})
	}
}
