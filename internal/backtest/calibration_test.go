package backtest

import (
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/series"
)

// A selection whose buy never touched says nothing about the conditional
// sell-touch probability, so its quote must not move the predicted sell mean.
func TestTouchCalibrationConditionsSellOnBuyTouch(t *testing.T) {
	var c touchCalibration
	c.observe(0.60, 0.90, false, false) // no buy touch
	c.observe(0.40, 0.20, true, false)  // bought, sell never touched

	if got := len(c.predBuy); got != 2 {
		t.Errorf("buy observations: got %d, want 2", got)
	}
	if got := len(c.realBuy); got != 2 {
		t.Errorf("realized buy observations: got %d, want 2", got)
	}
	if got := len(c.predSell); got != 1 {
		t.Fatalf("sell observations: got %d, want 1", got)
	}
	if got := len(c.realSell); got != 1 {
		t.Fatalf("realized sell observations: got %d, want 1", got)
	}

	var res Result
	c.report(&res)
	if !res.HasBuyTouch || !res.HasSellTouch {
		t.Fatalf("HasBuyTouch=%v HasSellTouch=%v, want both true", res.HasBuyTouch, res.HasSellTouch)
	}
	approxEqual(t, res.PredBuyTouch, 0.50, 1e-12, "PredBuyTouch")
	approxEqual(t, res.RealBuyTouch, 0.50, 1e-12, "RealBuyTouch")
	approxEqual(t, res.PredSellTouch, 0.20, 1e-12, "PredSellTouch")
	approxEqual(t, res.RealSellTouch, 0.0, 1e-12, "RealSellTouch")
	if res.sellTouchN != 1 {
		t.Errorf("sell denominator: got %d, want 1", res.sellTouchN)
	}
}

func TestTouchCalibrationNoBuyTouchHasNoSellTouch(t *testing.T) {
	var c touchCalibration
	c.observe(0.60, 0.90, false, false)
	c.observe(0.30, 0.70, false, false)

	var res Result
	c.report(&res)
	if !res.HasBuyTouch {
		t.Error("HasBuyTouch: got false, want true")
	}
	if res.HasSellTouch {
		t.Errorf("HasSellTouch: got true with no buy touch (PredSellTouch=%v)", res.PredSellTouch)
	}
}

// On the frozen real-data trace, the sell-calibration denominator must equal
// a count of buy-touched selections taken straight from the input buckets:
// some 5-minute bucket after the decision and within the buy window traded
// at or below the quoted buy.
func TestReplaySellCalibrationDenominatorCountsBuyTouches(t *testing.T) {
	var cases []replayCoreCase
	loadFixture(t, "replay_core_parity.json", &cases)
	var c *replayCoreCase
	for i := range cases {
		if cases[i].Name == "db_real_fixture" {
			c = &cases[i]
		}
	}
	if c == nil {
		t.Fatal("db_real_fixture case missing")
	}
	cfg := &config.Config{
		AvailableGold:    c.Cfg.AvailableGold,
		NSlots:           c.Cfg.NSlots,
		HorizonHours:     c.Cfg.HorizonHours,
		SellWindowHours:  c.Cfg.SellWindowHours,
		MinProfitPerSlot: c.Cfg.MinProfitPerSlot,
		MinNetMargin:     c.Cfg.MinNetMargin,
	}
	items := make([]itemSeries, len(c.Items))
	byID := map[int64]fixtureItem{}
	for i, it := range c.Items {
		byID[it.ID] = it
		b5 := make([]series.Row, len(it.Buckets5m))
		for j, r := range it.Buckets5m {
			b5[j] = r.toRow()
		}
		b1 := make([]series.Row, len(it.Buckets1h))
		for j, r := range it.Buckets1h {
			b1[j] = r.toRow()
		}
		items[i] = itemSeries{
			Meta:      evaluate.ItemMeta{ID: it.ID, Name: it.Name, Limit: it.Limit, Members: it.Members},
			Buckets5m: b5,
			Buckets1h: b1,
		}
	}

	res, err := replay(items, cfg, c.EndTS, true, "", evaluate.Experiment{}, false)
	if err != nil {
		t.Fatal(err)
	}

	horizonS := int64(cfg.HorizonHours * 3600)
	touched := 0
	for _, tl := range res.Trace {
		for _, r := range byID[tl.ItemID].Buckets5m {
			if r.Timestamp <= tl.CycleTS || r.Timestamp > tl.CycleTS+horizonS {
				continue
			}
			if r.AvgLowPrice != nil && r.LowPriceVolume != nil && *r.LowPriceVolume >= 1 && *r.AvgLowPrice <= float64(tl.Buy) {
				touched++
				break
			}
		}
	}
	if touched == 0 || touched == len(res.Trace) {
		t.Fatalf("trace has %d of %d selections buy-touched; the check needs both kinds", touched, len(res.Trace))
	}
	if res.sellTouchN != touched {
		t.Errorf("sell-calibration denominator: got %d, want %d buy-touched selections", res.sellTouchN, touched)
	}
}
