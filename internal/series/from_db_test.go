package series

import "testing"

type fromDBCase struct {
	Name  string `json:"name"`
	Input struct {
		Rows    []jsonRow `json:"rows"`
		Start   int64     `json:"start"`
		End     int64     `json:"end"`
		BucketS int64     `json:"bucket_s"`
	} `json:"input"`
	Output seriesFixture `json:"output"`
}

func TestFromDBParity(t *testing.T) {
	var cases []fromDBCase
	loadFixture(t, "from_db.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := FromDB(toRows(c.Input.Rows), c.Input.Start, c.Input.End, c.Input.BucketS)
			assertSeriesAlmostEqual(t, c.Name, got, c.Output, epsilon)
		})
	}
}
