package evaluate

import "testing"

// sizeQtyFixture mirrors gen_fixtures.py's gen_size_qty() output: a shared
// per-item cleaned-series map (avoids repeating the same series JSON per
// case) plus a list of cases referencing it by item_id.
type sizeQtyFixture struct {
	Series map[string]seriesFixture `json:"series"`
	Cases  []struct {
		Name  string `json:"name"`
		Input struct {
			ItemID  string   `json:"item_id"`
			Buy     int      `json:"buy"`
			Sell    int      `json:"sell"`
			WindowH float64  `json:"window_h"`
			Limit   *float64 `json:"limit"`
			Now     float64  `json:"now"`
		} `json:"input"`
		Output struct {
			Qty      int     `json:"qty"`
			FullFlow float64 `json:"full_flow"`
		} `json:"output"`
	} `json:"cases"`
}

// TestSizeQtyParity exercises SizeQty (the ONLY producer of Quote.Qty) on
// real cleaned market series at several rounding boundaries: unlimited,
// limit=1 (Python's int(min(limit, flow_qty)) truncation vs Go's), a large
// limit that never binds, and an extreme price level with zero capturable
// flow (qty must floor to exactly 0, not a small positive residue).
func TestSizeQtyParity(t *testing.T) {
	var fx sizeQtyFixture
	loadFixture(t, "size_qty.json", &fx)
	if len(fx.Cases) == 0 {
		t.Fatal("no cases loaded")
	}

	for _, c := range fx.Cases {
		t.Run(c.Name, func(t *testing.T) {
			sf, ok := fx.Series[c.Input.ItemID]
			if !ok {
				t.Fatalf("no series fixture for item_id %q", c.Input.ItemID)
			}
			s := sf.toSeries()

			var limit *int64
			if c.Input.Limit != nil {
				l := int64(*c.Input.Limit)
				limit = &l
			}

			got := SizeQty(s, c.Input.Buy, c.Input.Sell, c.Input.WindowH, c.Input.Now, limit)
			if got.Qty != c.Output.Qty {
				t.Errorf("Qty: got %d want %d", got.Qty, c.Output.Qty)
			}
			assertAlmostEqual(t, "FullFlow", got.FullFlow, c.Output.FullFlow, epsArith)
		})
	}
}
