package estimators

import "testing"

type touchWithinCase struct {
	Name  string `json:"name"`
	Input struct {
		Series  seriesFixture `json:"series"`
		Side    string        `json:"side"`
		Level   float64       `json:"level"`
		WindowH float64       `json:"window_h"`
		Now     float64       `json:"now"`
	} `json:"input"`
	Output struct {
		P    float64 `json:"p"`
		NEff float64 `json:"n_eff"`
	} `json:"output"`
}

func TestTouchWithin(t *testing.T) {
	var cases []touchWithinCase
	loadFixture(t, "touch_within.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			s := c.Input.Series.toSeries()
			got, err := TouchWithin(s, sideOf(c.Input.Side), c.Input.Level, NewWindow(c.Input.WindowH), c.Input.Now)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			assertAlmostEqual(t, c.Name+".p", got.P, c.Output.P, epsSlope)
			assertAlmostEqual(t, c.Name+".n_eff", got.NEff, c.Output.NEff, epsSlope)
		})
	}
}
