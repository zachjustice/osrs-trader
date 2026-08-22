package series

import "testing"

// jsonRow mirrors the wiki API's timeseries row shape used by gen_fixtures.py
// (and, going forward, by internal/wiki's own decoding). encoding/json
// leaves a pointer nil on a JSON null or a missing key, which is exactly the
// "no trade" / "or 0" semantics series.py's from_api and from_db apply.
type jsonRow struct {
	Timestamp       int64    `json:"timestamp"`
	AvgLowPrice     *float64 `json:"avgLowPrice"`
	AvgHighPrice    *float64 `json:"avgHighPrice"`
	LowPriceVolume  *float64 `json:"lowPriceVolume"`
	HighPriceVolume *float64 `json:"highPriceVolume"`
}

func (r jsonRow) toRow() Row {
	return Row{
		Timestamp:       r.Timestamp,
		AvgLowPrice:     r.AvgLowPrice,
		AvgHighPrice:    r.AvgHighPrice,
		LowPriceVolume:  r.LowPriceVolume,
		HighPriceVolume: r.HighPriceVolume,
	}
}

func toRows(in []jsonRow) []Row {
	out := make([]Row, len(in))
	for i, r := range in {
		out[i] = r.toRow()
	}
	return out
}

type fromAPICase struct {
	Name  string `json:"name"`
	Input struct {
		Buckets []jsonRow `json:"buckets"`
		BucketS int64     `json:"bucket_s"`
	} `json:"input"`
	Output seriesFixture `json:"output"`
}

func TestFromAPIParity(t *testing.T) {
	var cases []fromAPICase
	loadFixture(t, "from_api.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := FromAPI(toRows(c.Input.Buckets), c.Input.BucketS)
			assertSeriesAlmostEqual(t, c.Name, got, c.Output, epsilon)
		})
	}
}
