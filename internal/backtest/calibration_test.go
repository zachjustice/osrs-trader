package backtest

import (
	"math"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// approxFinite fails a NaN or infinite mean, which approxEqual's tolerance
// comparison would otherwise accept.
func approxFinite(t *testing.T, got, want float64, msg string) {
	t.Helper()
	if math.IsNaN(got) || math.IsInf(got, 0) {
		t.Errorf("%s: got %v, want finite %v", msg, got, want)
		return
	}
	approxEqual(t, got, want, 1e-12, msg)
}

// A selection whose buy never touched says nothing about the conditional
// sell-touch probability, so its quote must not move the predicted sell mean.
// Two buy-touched selections with different sell quotes make the mean depend
// on every eligible quote, not just the first.
func TestTouchCalibrationConditionsSellOnBuyTouch(t *testing.T) {
	var c touchCalibration
	c.observe(0.60, 0.90, false, false) // no buy touch
	c.observe(0.40, 0.20, true, false)  // bought, sell never touched
	c.observe(0.20, 0.40, true, true)   // bought and sold

	var res Result
	c.report(&res)
	if !res.HasBuyTouch || !res.HasSellTouch {
		t.Fatalf("HasBuyTouch=%v HasSellTouch=%v, want both true", res.HasBuyTouch, res.HasSellTouch)
	}
	approxFinite(t, res.PredBuyTouch, (0.60+0.40+0.20)/3, "PredBuyTouch")
	approxFinite(t, res.RealBuyTouch, 2.0/3, "RealBuyTouch")
	approxFinite(t, res.PredSellTouch, (0.20+0.40)/2, "PredSellTouch")
	approxFinite(t, res.RealSellTouch, 0.5, "RealSellTouch")
	if res.sellTouchN != 2 {
		t.Errorf("sell denominator: got %d, want 2", res.sellTouchN)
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
	approxFinite(t, res.PredBuyTouch, 0.45, "PredBuyTouch")
	approxFinite(t, res.RealBuyTouch, 0, "RealBuyTouch")
	if res.HasSellTouch {
		t.Errorf("HasSellTouch: got true with no buy touch (PredSellTouch=%v)", res.PredSellTouch)
	}
	if res.sellTouchN != 0 {
		t.Errorf("sell denominator: got %d, want 0", res.sellTouchN)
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
