package series

import "testing"

type to1hCase struct {
	Name   string        `json:"name"`
	Input  seriesFixture `json:"input"`
	Output seriesFixture `json:"output"`
}

func TestTo1hParity(t *testing.T) {
	var cases []to1hCase
	loadFixture(t, "to_1h.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := c.Input.toSeries().To1h()
			assertSeriesAlmostEqual(t, c.Name, got, c.Output, epsilon)
		})
	}
}
