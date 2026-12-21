package evaluate

import (
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
)

type adviseHoldingFixtureCase struct {
	Name  string `json:"name"`
	Input struct {
		Item struct {
			ID      int64  `json:"id"`
			Name    string `json:"name"`
			Limit   int64  `json:"limit"`
			Members bool   `json:"members"`
		} `json:"item"`
		S5m     seriesFixture `json:"s5m"`
		S1h     seriesFixture `json:"s1h"`
		Holding struct {
			ID      int     `json:"id"`
			Qty     int     `json:"qty"`
			AvgCost float64 `json:"avg_cost"`
		} `json:"holding"`
		Now float64 `json:"now"`
	} `json:"input"`
	Output struct {
		ID         int64   `json:"id"`
		Name       string  `json:"name"`
		Qty        int64   `json:"qty"`
		AvgCost    float64 `json:"avg_cost"`
		Ask        int64   `json:"ask"`
		NetUnit    float64 `json:"net_unit"`
		PFillSell  float64 `json:"p_fill_sell"`
		Underwater bool    `json:"underwater"`
		NoData     bool    `json:"no_data"`
	} `json:"output"`
}

// TestAdviseHoldingParity covers an underwater position (avg_cost far above
// current levels), a profitable one (avg_cost far below), and a fully
// empty series (NoData=True, every sale field left at its zero value) --
// the three states advise_holding's SellAdvice.no_data flag distinguishes.
func TestAdviseHoldingParity(t *testing.T) {
	var cases []adviseHoldingFixtureCase
	loadFixture(t, "advise_holding.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	cfg := &config.Config{HorizonHours: 4.0, SellWindowHours: 36.0}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			item := ItemMeta{
				ID: c.Input.Item.ID, Name: c.Input.Item.Name,
				Limit: c.Input.Item.Limit, Members: c.Input.Item.Members,
			}
			holding := config.Holding{
				ID: c.Input.Holding.ID, Qty: c.Input.Holding.Qty, AvgCost: c.Input.Holding.AvgCost,
			}
			s5m := c.Input.S5m.toSeries()
			s1h := c.Input.S1h.toSeries()

			got := AdviseHolding(item, s5m, s1h, holding, cfg, cfg.HorizonHours, c.Input.Now)

			if got.NoData != c.Output.NoData {
				t.Fatalf("NoData: got %v want %v", got.NoData, c.Output.NoData)
			}
			if got.ID != c.Output.ID {
				t.Errorf("ID: got %d want %d", got.ID, c.Output.ID)
			}
			if got.Name != c.Output.Name {
				t.Errorf("Name: got %q want %q", got.Name, c.Output.Name)
			}
			if got.Qty != c.Output.Qty {
				t.Errorf("Qty: got %d want %d", got.Qty, c.Output.Qty)
			}
			assertAlmostEqual(t, "AvgCost", got.AvgCost, c.Output.AvgCost, epsArith)
			// The no-data case records zeros here: an empty history must not
			// invent an ask or a profitable sale.
			if got.Ask != c.Output.Ask {
				t.Errorf("Ask: got %d want %d", got.Ask, c.Output.Ask)
			}
			assertAlmostEqual(t, "NetUnit", got.NetUnit, c.Output.NetUnit, epsArith)
			assertAlmostEqual(t, "PFillSell", got.PFillSell, c.Output.PFillSell, epsSlope)
			if got.Underwater != c.Output.Underwater {
				t.Errorf("Underwater: got %v want %v", got.Underwater, c.Output.Underwater)
			}
		})
	}
}
