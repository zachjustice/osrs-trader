package backtest

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

func loadFixture(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("parse fixture %s: %v", name, err)
	}
}

func approxEqual(t *testing.T, got, want, tol float64, msg string) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s: got %v, want %v (tol %v)", msg, got, want, tol)
	}
}

func TestRemainingBuyLimitUsesStrictFourHourWindow(t *testing.T) {
	const decision = int64(100000)
	fills := []estimators.BuyFill{
		{Timestamp: decision - int64(evaluate.BuyLimitWindowHours*3600), Quantity: 7}, // expired
		{Timestamp: decision - int64(evaluate.BuyLimitWindowHours*3600) + 1, Quantity: 11},
		{Timestamp: decision, Quantity: 13},
		{Timestamp: decision + 1, Quantity: 17}, // future: not yet counted
	}
	if got := remainingBuyLimit(50, fills, decision); got != 26 {
		t.Fatalf("remaining limit: got %d, want 26", got)
	}
}

// -- aggregate1h parity ----------------------------------------------------

type fixtureRow struct {
	Timestamp       int64    `json:"timestamp"`
	AvgHighPrice    *float64 `json:"avgHighPrice"`
	AvgLowPrice     *float64 `json:"avgLowPrice"`
	HighPriceVolume *float64 `json:"highPriceVolume"`
	LowPriceVolume  *float64 `json:"lowPriceVolume"`
}

func (r fixtureRow) toRow() series.Row {
	return series.Row{
		Timestamp: r.Timestamp, AvgHighPrice: r.AvgHighPrice, AvgLowPrice: r.AvgLowPrice,
		HighPriceVolume: r.HighPriceVolume, LowPriceVolume: r.LowPriceVolume,
	}
}

func rowFromSeries(r series.Row) fixtureRow {
	return fixtureRow{
		Timestamp: r.Timestamp, AvgHighPrice: r.AvgHighPrice, AvgLowPrice: r.AvgLowPrice,
		HighPriceVolume: r.HighPriceVolume, LowPriceVolume: r.LowPriceVolume,
	}
}

func floatPtrClose(a, b *float64) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	if a == nil {
		return true
	}
	return math.Abs(*a-*b) <= 1e-9*math.Max(1, math.Abs(*b))
}

type aggregate1hCase struct {
	Name   string       `json:"name"`
	Input  []fixtureRow `json:"input"`
	Output []fixtureRow `json:"output"`
}

func TestAggregate1H(t *testing.T) {
	var cases []aggregate1hCase
	loadFixture(t, "aggregate_1h_parity.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			input := make([]series.Row, len(c.Input))
			for i, r := range c.Input {
				input[i] = r.toRow()
			}
			got := aggregate1h(input)
			if len(got) != len(c.Output) {
				t.Fatalf("length: got %d, want %d (got=%+v want=%+v)", len(got), len(c.Output), got, c.Output)
			}
			for i, want := range c.Output {
				g := rowFromSeries(got[i])
				if g.Timestamp != want.Timestamp {
					t.Errorf("row %d timestamp: got %d, want %d", i, g.Timestamp, want.Timestamp)
				}
				if !floatPtrClose(g.AvgHighPrice, want.AvgHighPrice) {
					t.Errorf("row %d avgHighPrice: got %v, want %v", i, derefF(g.AvgHighPrice), derefF(want.AvgHighPrice))
				}
				if !floatPtrClose(g.AvgLowPrice, want.AvgLowPrice) {
					t.Errorf("row %d avgLowPrice: got %v, want %v", i, derefF(g.AvgLowPrice), derefF(want.AvgLowPrice))
				}
				if !floatPtrClose(g.HighPriceVolume, want.HighPriceVolume) {
					t.Errorf("row %d highPriceVolume: got %v, want %v", i, derefF(g.HighPriceVolume), derefF(want.HighPriceVolume))
				}
				if !floatPtrClose(g.LowPriceVolume, want.LowPriceVolume) {
					t.Errorf("row %d lowPriceVolume: got %v, want %v", i, derefF(g.LowPriceVolume), derefF(want.LowPriceVolume))
				}
			}
		})
	}
}

func derefF(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// -- applyPnL parity --------------------------------------------------------

type applyPnLCase struct {
	Name    string   `json:"name"`
	ItemID  int64    `json:"item_id"`
	Buy     int      `json:"buy"`
	Sell    int      `json:"sell"`
	Bought  int      `json:"bought"`
	Sold    int      `json:"sold"`
	ExitBid *float64 `json:"exit_bid"`
	WantPnL float64  `json:"want_pnl"`
}

func TestApplyPnL(t *testing.T) {
	var cases []applyPnLCase
	loadFixture(t, "apply_pnl_parity.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			outcome := estimators.Outcome{Bought: c.Bought, Sold: c.Sold, ExitBid: c.ExitBid}
			got := applyPnL(c.ItemID, c.Buy, c.Sell, outcome)
			approxEqual(t, got, c.WantPnL, 1e-6*math.Max(1, math.Abs(c.WantPnL)), c.Name)
		})
	}
}

// -- replay core parity -----------------------------------------------------

type fixtureItem struct {
	ID        int64        `json:"id"`
	Name      string       `json:"name"`
	Limit     int64        `json:"limit"`
	Members   bool         `json:"members"`
	Buckets5m []fixtureRow `json:"buckets5m"`
	Buckets1h []fixtureRow `json:"buckets1h"`
}

type fixtureCfg struct {
	AvailableGold    int64   `json:"available_gold"`
	NSlots           int     `json:"n_slots"`
	Members          bool    `json:"members"`
	HorizonHours     float64 `json:"horizon_hours"`
	SellWindowHours  float64 `json:"sell_window_hours"`
	MinProfitPerSlot int64   `json:"min_profit_per_slot"`
	MinNetMargin     float64 `json:"min_net_margin"`
}

type fixtureTraceLine struct {
	CycleTS int64   `json:"cycle_ts"`
	ItemID  int64   `json:"item_id"`
	Buy     int     `json:"buy"`
	Sell    int     `json:"sell"`
	Bought  int     `json:"bought"`
	Sold    int     `json:"sold"`
	PnL     float64 `json:"pnl"`
}

type fixtureWant struct {
	ErrorLines []string `json:"error_lines"`

	Cycles        int   `json:"cycles"`
	GPCycle       int64 `json:"gp_cycle"`
	GPHour        int64 `json:"gp_hour"`
	ProfitablePct int   `json:"profitable_pct"`
	Total         int64 `json:"total"`
	MaxDrawdown   int64 `json:"max_drawdown"`

	HasBuyTouch      bool `json:"has_buy_touch"`
	PredBuyTouchPct  *int `json:"pred_buy_touch_pct"`
	RealBuyTouchPct  *int `json:"real_buy_touch_pct"`
	HasBuyFrac       bool `json:"has_buy_frac"`
	MeanBuyFracPct   *int `json:"mean_buy_frac_pct"`
	HasSellTouch     bool `json:"has_sell_touch"`
	PredSellTouchPct *int `json:"pred_sell_touch_pct"`
	RealSellTouchPct *int `json:"real_sell_touch_pct"`
	HasSellFrac      bool `json:"has_sell_frac"`
	MeanSellFracPct  *int `json:"mean_sell_frac_pct"`

	MaxWindowTS int64              `json:"max_window_ts"`
	Trace       []fixtureTraceLine `json:"trace"`
}

type replayCoreCase struct {
	Name  string        `json:"name"`
	Cfg   fixtureCfg    `json:"cfg"`
	EndTS *int64        `json:"end_ts"`
	Trace bool          `json:"trace"`
	Items []fixtureItem `json:"items"`
	Want  fixtureWant   `json:"want"`
}

// TestMaxDrawdownCountsFallFromStartingEquity pins zero as the first peak:
// a first-cycle loss is a drawdown even when no later cycle falls further.
func TestMaxDrawdownCountsFallFromStartingEquity(t *testing.T) {
	cases := []struct {
		name string
		pnls []float64
		want float64
	}{
		{"first-cycle loss", []float64{-100, 50}, 100},
		{"later fall exceeds first loss", []float64{-100, 300, -250}, 250},
		{"only gains", []float64{50, 25}, 0},
		{"no cycles", nil, 0},
	}
	for _, c := range cases {
		if got := maxDrawdown(c.pnls); got != c.want {
			t.Errorf("%s: maxDrawdown(%v) = %v, want %v", c.name, c.pnls, got, c.want)
		}
	}
}

func TestReplayCore(t *testing.T) {
	var cases []replayCoreCase
	loadFixture(t, "replay_core_parity.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			cfg := &config.Config{
				AvailableGold:    c.Cfg.AvailableGold,
				NSlots:           c.Cfg.NSlots,
				HorizonHours:     c.Cfg.HorizonHours,
				SellWindowHours:  c.Cfg.SellWindowHours,
				MinProfitPerSlot: c.Cfg.MinProfitPerSlot,
				MinNetMargin:     c.Cfg.MinNetMargin,
			}
			items := make([]itemSeries, len(c.Items))
			for i, it := range c.Items {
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

			res, err := replay(items, cfg, c.EndTS, c.Trace, "", evaluate.Experiment{}, false)

			if len(c.Want.ErrorLines) > 0 {
				if err == nil {
					t.Fatalf("expected an InsufficientDataError %q, got a Result: %+v", c.Want.ErrorLines[0], res)
				}
				if _, ok := err.(*InsufficientDataError); !ok {
					t.Errorf("expected *InsufficientDataError, got %T: %v", err, err)
				}
				if err.Error() != c.Want.ErrorLines[0] {
					t.Errorf("error message: got %q, want %q", err.Error(), c.Want.ErrorLines[0])
				}
				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			// The frozen numbers below are the zero-delay policy's, and the
			// report must say so.
			if res.Revisit.Mode != RevisitZeroDelay || !res.Revisit.Sensitivity {
				t.Errorf("Revisit: got %+v, want the zero-delay sensitivity label", res.Revisit)
			}
			if res.Cycles != c.Want.Cycles {
				t.Errorf("Cycles: got %d, want %d", res.Cycles, c.Want.Cycles)
			}
			approxEqual(t, res.GPPerCycle, float64(c.Want.GPCycle), 1.5, "GPPerCycle")
			approxEqual(t, res.GPPerHour, float64(c.Want.GPHour), 1.5, "GPPerHour")
			approxEqual(t, res.ProfitableFrac*100, float64(c.Want.ProfitablePct), 1.0, "ProfitableFrac*100")
			approxEqual(t, res.Total, float64(c.Want.Total), 1.5, "Total")
			approxEqual(t, res.MaxDrawdown, float64(c.Want.MaxDrawdown), 1.5, "MaxDrawdown")
			if res.MaxWindowTS != c.Want.MaxWindowTS {
				t.Errorf("MaxWindowTS: got %d, want %d", res.MaxWindowTS, c.Want.MaxWindowTS)
			}

			if res.HasBuyTouch != c.Want.HasBuyTouch {
				t.Errorf("HasBuyTouch: got %v, want %v", res.HasBuyTouch, c.Want.HasBuyTouch)
			}
			if c.Want.HasBuyTouch {
				approxEqual(t, res.PredBuyTouch*100, float64(*c.Want.PredBuyTouchPct), 1.0, "PredBuyTouch*100")
				approxEqual(t, res.RealBuyTouch*100, float64(*c.Want.RealBuyTouchPct), 1.0, "RealBuyTouch*100")
				if res.HasBuyFrac != c.Want.HasBuyFrac {
					t.Errorf("HasBuyFrac: got %v, want %v", res.HasBuyFrac, c.Want.HasBuyFrac)
				}
				if c.Want.HasBuyFrac {
					approxEqual(t, res.MeanBuyFrac*100, float64(*c.Want.MeanBuyFracPct), 1.0, "MeanBuyFrac*100")
				}
			}
			if res.HasSellTouch != c.Want.HasSellTouch {
				t.Errorf("HasSellTouch: got %v, want %v", res.HasSellTouch, c.Want.HasSellTouch)
			}
			if c.Want.HasSellTouch {
				approxEqual(t, res.PredSellTouch*100, float64(*c.Want.PredSellTouchPct), 1.0, "PredSellTouch*100")
				approxEqual(t, res.RealSellTouch*100, float64(*c.Want.RealSellTouchPct), 1.0, "RealSellTouch*100")
				if res.HasSellFrac != c.Want.HasSellFrac {
					t.Errorf("HasSellFrac: got %v, want %v", res.HasSellFrac, c.Want.HasSellFrac)
				}
				if c.Want.HasSellFrac {
					approxEqual(t, res.MeanSellFrac*100, float64(*c.Want.MeanSellFracPct), 1.0, "MeanSellFrac*100")
				}
			}

			if c.Trace {
				if len(res.Trace) != len(c.Want.Trace) {
					t.Fatalf("trace length: got %d, want %d", len(res.Trace), len(c.Want.Trace))
				}
				for i, want := range c.Want.Trace {
					got := res.Trace[i]
					if got.CycleTS != want.CycleTS || got.ItemID != want.ItemID ||
						got.Buy != want.Buy || got.Sell != want.Sell ||
						got.Bought != want.Bought || got.Sold != want.Sold {
						t.Errorf("trace[%d]: got %+v, want %+v", i, got, want)
					}
					approxEqual(t, got.PnL, want.PnL, 1.5, "trace pnl")
				}
			}
		})
	}
}

// TestSliceCompletedHoursExcludesStraddlingBucket pins the lookahead fix.
// The straddling bucket is the one that contains t0: because an hourly row
// is a rollup across its whole hour, admitting it hands the evaluator a
// price it could not have observed yet. The regression this guards against
// is silent — the replay still runs and still produces plausible numbers,
// it just grades the strategy against partial knowledge of its own future.
func TestSliceCompletedHoursExcludesStraddlingBucket(t *testing.T) {
	hour := func(ts int64, price float64) series.Row {
		p := price
		v := 10.0
		return series.Row{Timestamp: ts, AvgLowPrice: &p, AvgHighPrice: &p, LowPriceVolume: &v, HighPriceVolume: &v}
	}
	const base int64 = 1787515200 // hour-aligned
	rows := []series.Row{
		hour(base-3600, 100), // 09:00-10:00, fully past at 10:30
		hour(base, 474),      // 10:00-11:00, straddles a 10:30 decision
		hour(base+3600, 999), // 11:00-12:00, entirely future
	}

	t.Run("t0 mid-hour drops the straddling bucket", func(t *testing.T) {
		got := sliceCompletedHours(rows, base+1800) // 10:30
		if len(got) != 1 {
			t.Fatalf("got %d rows, want 1", len(got))
		}
		if got[0].Timestamp != base-3600 {
			t.Errorf("kept bucket %d, want %d", got[0].Timestamp, base-3600)
		}
	})

	t.Run("t0 on the hour keeps the hour that just closed", func(t *testing.T) {
		got := sliceCompletedHours(rows, base+3600) // 11:00 sharp
		if len(got) != 2 {
			t.Fatalf("got %d rows, want 2", len(got))
		}
		// The 10:00 bucket covers [10:00, 11:00) and is fully elapsed at
		// 11:00 sharp: excluding it here would discard real history, which
		// is the opposite error.
		if got[1].Timestamp != base {
			t.Errorf("kept bucket %d, want %d", got[1].Timestamp, base)
		}
	})

	t.Run("no history yet", func(t *testing.T) {
		if got := sliceCompletedHours(rows, base-3600); len(got) != 0 {
			t.Errorf("got %d rows, want 0", len(got))
		}
	})
}
