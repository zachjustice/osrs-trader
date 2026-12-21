package backtest

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// TestRegenReplayCoreFixture recomputes replay_core_parity.json's `want`
// blocks from the CURRENT behaviour and writes them to a side file, keyed
// by case name, for a merge step to fold back in. It is gated on REGEN=1
// and skips otherwise, so an ordinary test run can never quietly
// re-baseline the contract it is supposed to be checking.
//
// It emits a side file rather than rewriting the fixture because the
// fixture is a 1MB single-line document that is mostly INPUT data. Letting
// Go re-marshal the whole thing would reformat every input bucket and bury
// the handful of output numbers that actually moved in a diff nobody can
// read — which would defeat the entire purpose of regenerating visibly.
//
// Root AGENTS.md: these fixtures are frozen contracts, and a deliberate
// behaviour change regenerates them so the change lands as a visible diff.
// Run this ONLY alongside an intentional change, and read the resulting
// git diff before committing it — that diff is the evidence for what the
// change did.
func TestRegenReplayCoreFixture(t *testing.T) {
	if os.Getenv("REGEN") != "1" {
		t.Skip("set REGEN=1 to re-baseline replay_core_parity.json")
	}
	path := filepath.Join("testdata", "replay_core_parity.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cases []replayCoreCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}

	for i := range cases {
		c := &cases[i]
		if len(c.Want.ErrorLines) > 0 {
			continue // error cases pin a message, not numbers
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
		for j, it := range c.Items {
			b5 := make([]series.Row, len(it.Buckets5m))
			for k, r := range it.Buckets5m {
				b5[k] = r.toRow()
			}
			b1 := make([]series.Row, len(it.Buckets1h))
			for k, r := range it.Buckets1h {
				b1[k] = r.toRow()
			}
			items[j] = itemSeries{
				Meta:      evaluate.ItemMeta{ID: it.ID, Name: it.Name, Limit: it.Limit, Members: it.Members},
				Buckets5m: b5,
				Buckets1h: b1,
			}
		}
		res, err := replay(items, cfg, c.EndTS, c.Trace, "", evaluate.Experiment{}, false)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}

		w := fixtureWant{
			Cycles:        res.Cycles,
			GPCycle:       int64(math.Round(res.GPPerCycle)),
			GPHour:        int64(math.Round(res.GPPerHour)),
			ProfitablePct: int(math.Round(res.ProfitableFrac * 100)),
			Total:         int64(math.Round(res.Total)),
			MaxDrawdown:   int64(math.Round(res.MaxDrawdown)),
			MaxWindowTS:   res.MaxWindowTS,
			HasBuyTouch:   res.HasBuyTouch,
			HasBuyFrac:    res.HasBuyFrac,
			HasSellTouch:  res.HasSellTouch,
			HasSellFrac:   res.HasSellFrac,
		}
		pct := func(v float64) *int { p := int(math.Round(v * 100)); return &p }
		if res.HasBuyTouch {
			w.PredBuyTouchPct = pct(res.PredBuyTouch)
			w.RealBuyTouchPct = pct(res.RealBuyTouch)
			if res.HasBuyFrac {
				w.MeanBuyFracPct = pct(res.MeanBuyFrac)
			}
		}
		if res.HasSellTouch {
			w.PredSellTouchPct = pct(res.PredSellTouch)
			w.RealSellTouchPct = pct(res.RealSellTouch)
			if res.HasSellFrac {
				w.MeanSellFracPct = pct(res.MeanSellFrac)
			}
		}
		w.Trace = make([]fixtureTraceLine, 0, len(res.Trace))
		for _, tl := range res.Trace {
			w.Trace = append(w.Trace, fixtureTraceLine{
				CycleTS: tl.CycleTS, ItemID: tl.ItemID, Buy: tl.Buy, Sell: tl.Sell,
				Bought: tl.Bought, Sold: tl.Sold, PnL: math.Round(tl.PnL),
			})
		}

		t.Logf("%s: cycles %d->%d  total %d->%d  drawdown %d->%d  trace %d->%d",
			c.Name, c.Want.Cycles, w.Cycles, c.Want.Total, w.Total,
			c.Want.MaxDrawdown, w.MaxDrawdown, len(c.Want.Trace), len(w.Trace))
		c.Want = w
	}

	wants := map[string]fixtureWant{}
	for _, c := range cases {
		if len(c.Want.ErrorLines) == 0 {
			wants[c.Name] = c.Want
		}
	}
	out, err := json.MarshalIndent(wants, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	side := filepath.Join("testdata", "replay_core_want.regen.json")
	if err := os.WriteFile(side, append(out, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s — merge it, then read the git diff before committing", side)
}
