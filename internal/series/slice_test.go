package series

import "testing"

type sliceCase struct {
	Name  string `json:"name"`
	Input struct {
		Series seriesFixture `json:"series"`
		T0     int64         `json:"t0"`
		T1     int64         `json:"t1"`
	} `json:"input"`
	Output seriesFixture `json:"output"`
}

func TestSliceParity(t *testing.T) {
	var cases []sliceCase
	loadFixture(t, "slice.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := c.Input.Series.toSeries().Slice(c.Input.T0, c.Input.T1)
			assertSeriesAlmostEqual(t, c.Name, got, c.Output, epsilon)
		})
	}
}
