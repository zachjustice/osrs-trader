package panel_test

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/experiment/panel"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
)

// TestBuildPinsWindowsForLabelling proves a panel built under pinned-windows
// labels its fills over the pinned windows, the ones the Quote is priced at.
// Labelling over the tier's windows would calibrate a different order from
// the one priced.
//
// After the decision the market fills only in the listed buckets, four units
// each (estimators.ReplayFillRate of fillVol): buys at minutes 55, 60 and 65,
// sales at 235 and 240. The sell window opens at the first buy, minute 55, so
// each pinned deadline admits its last eligible bucket and excludes the next:
// the 1h buy window ends at 60, the 3h sell window at 235. Every expectation
// below is counted off those buckets, never off another panel build.
func TestBuildPinsWindowsForLabelling(t *testing.T) {
	const itemID, limit = 4151, 48
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"id":4151,"name":"Fixture whip","limit":48,"members":true}]`))
	}))
	defer srv.Close()
	t.Setenv("FLIP_API_BASE", srv.URL)

	cfg := config.Default()
	dir := t.TempDir()
	cfg.DBPath = filepath.Join(dir, "market.db")
	cfg.CacheDir = filepath.Join(dir, "cache")
	cfg.UserAgent = "panel-test"
	// The longer tier the pinned windows must not fall back to.
	cfg.HorizonHours, cfg.SellWindowHours = 4, 4

	const t0 = int64(1_700_000_000 - 1_700_000_000%300)
	const buyH, sellH = 1.0, 3.0
	const (
		// Off-bucket prices sit between any Quote's buy and sell, so
		// neither side touches; fill buckets cross one side by a wide margin.
		neutral, fillBid, fillAsk = int64(98_500), int64(90_000), int64(110_000)
		fillVol                   = 40
		unitsPerFill              = 4
	)
	buyAt := map[int64]bool{55: true, 60: true, 65: true}
	sellAt := map[int64]bool{235: true, 240: true}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	end := t0 + 9*3600
	for ts := t0 - 26*3600; ts <= end; ts += 300 {
		hi, lo := neutral, neutral
		if ts <= t0 {
			wobble := int64((ts/300)%7) * 10
			hi, lo = 100_000+wobble, 97_000-wobble
		} else if m := (ts - t0) / 60; buyAt[m] {
			lo = fillBid
		} else if sellAt[m] {
			hi = fillAsk
		}
		if _, err := st.InsertWindow(ts, map[int64]store.Row{
			itemID: {AvgHighPrice: &hi, AvgLowPrice: &lo, HighPriceVolume: fillVol, LowPriceVolume: fillVol},
		}); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	ticks := []panel.Tick{{RunTS: t0, ItemIDs: []int64{itemID}}}
	build := func(exp evaluate.Experiment) panel.Sample {
		t.Helper()
		s, err := panel.Build(context.Background(), &cfg, ticks, end, panel.BuildOptions{Experiment: exp}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(s) != 1 || s[0].RunTS != t0 || s[0].ItemID != itemID {
			t.Fatalf("panel = %+v, want one sample for item %d at tick %d", s, itemID, t0)
		}
		q := s[0].Quote
		if q.Buy >= int(neutral) || q.Sell <= int(neutral) {
			t.Fatalf("Quote %d/%d does not straddle the off-bucket price %d", q.Buy, q.Sell, neutral)
		}
		if !s[0].Labelled || !s[0].YBuy || !s[0].YSellOK || !s[0].YSell {
			t.Fatalf("sample lacks buy and sell outcomes: %+v", s[0])
		}
		return s[0]
	}
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-9 }

	pin, err := evaluate.NewExperiment("pinned-windows", map[string]float64{"buy_window_h": buyH, "sell_window_h": sellH})
	if err != nil {
		t.Fatal(err)
	}
	p := build(pin)
	if q := p.Quote; q.HorizonH != buyH || q.SellWindowH != sellH {
		t.Fatalf("Quote windows = %v/%v, want %v/%v", q.HorizonH, q.SellWindowH, buyH, sellH)
	}
	if p.Qty() != limit {
		t.Fatalf("Quote qty = %d, want the buy limit %d", p.Qty(), limit)
	}
	// Buys at 55 and 60 of 55, 60, 65; sales at 235 of 235, 240.
	const bought, sold = 2 * unitsPerFill, 1 * unitsPerFill
	if p.Bought != bought || p.Sold != sold {
		t.Fatalf("pinned bought/sold = %d/%d, want %d/%d", p.Bought, p.Sold, bought, sold)
	}
	if !near(p.BuyFrac, 1.0/6) || !near(p.SellFrac, 0.5) {
		t.Fatalf("pinned buy/sell fractions = %v/%v, want 1/6 and 1/2", p.BuyFrac, p.SellFrac)
	}
	if !near(p.TBuyH, 55.0/60) || !near(p.HoldH, 3) {
		t.Fatalf("pinned first buy/hold = %vh/%vh, want 55m and 3h", p.TBuyH, p.HoldH)
	}
	// Sold units earn the quoted margin; the unsold four are marked to the
	// last bid in the sell window, the off-bucket price at minute 235.
	tax := taxes.GeTaxDefault(p.Sell(), itemID)
	wantSold := float64(sold * (p.Sell() - tax - p.Buy()))
	exitTax := taxes.GeTaxDefault(int(neutral), itemID)
	wantMark := float64((bought - sold) * (int(neutral) - exitTax - p.Buy()))
	if !near(p.SoldPnL, wantSold) || !near(p.MarkPnL, wantMark) || !near(p.PnL, wantSold+wantMark) {
		t.Fatalf("pinned sold/mark/total PnL = %v/%v/%v, want %v/%v/%v",
			p.SoldPnL, p.MarkPnL, p.PnL, wantSold, wantMark, wantSold+wantMark)
	}

	// The tier's 4h windows reach both late buckets: every buy, and both sales.
	c := build(evaluate.Experiment{})
	if c.Quote.HorizonH != cfg.HorizonHours || c.Quote.SellWindowH != cfg.SellWindowHours {
		t.Fatalf("control Quote windows = %v/%v, want the tier's", c.Quote.HorizonH, c.Quote.SellWindowH)
	}
	if c.Bought != 3*unitsPerFill || c.Sold != 2*unitsPerFill {
		t.Fatalf("control bought/sold = %d/%d, want %d/%d", c.Bought, c.Sold, 3*unitsPerFill, 2*unitsPerFill)
	}
	if !near(c.BuyFrac, float64(c.Bought)/float64(c.Qty())) || !near(c.SellFrac, 2.0/3) {
		t.Fatalf("control buy/sell fractions = %v/%v, want %d/%d and 2/3", c.BuyFrac, c.SellFrac, c.Bought, c.Qty())
	}
}
