package series

import "testing"

type cleanCase struct {
	Name   string        `json:"name"`
	Input  seriesFixture `json:"input"`
	Output seriesFixture `json:"output"`
}

func TestCleanParity(t *testing.T) {
	var cases []cleanCase
	loadFixture(t, "clean.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := c.Input.toSeries().Clean()
			assertSeriesAlmostEqual(t, c.Name, got, c.Output, epsilon)
		})
	}
}
