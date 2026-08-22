package estimators

import "testing"

type hampelMaskCase struct {
	Name  string `json:"name"`
	Input struct {
		Values []nf    `json:"values"`
		Window int     `json:"window"`
		K      float64 `json:"k"`
	} `json:"input"`
	Output []bool `json:"output"`
}

func TestHampelMaskParity(t *testing.T) {
	var cases []hampelMaskCase
	loadFixture(t, "hampel_mask.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := HampelMask(toF64(c.Input.Values), c.Input.Window, c.Input.K)
			if len(got) != len(c.Output) {
				t.Fatalf("length mismatch: got %d want %d", len(got), len(c.Output))
			}
			for i := range got {
				if got[i] != c.Output[i] {
					t.Errorf("[%d]: got %v want %v", i, got[i], c.Output[i])
				}
			}
		})
	}
}
