package panel_test

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/experiment/panel"
)

// TestControlBaseline reports the SHIPPED strategy's own numbers over the
// three disjoint evaluation windows, and nothing else.
//
// It exists because the thing being compared is not two arms inside one
// binary — it is the tool before a change against the tool after it. The
// arm drivers beside this one cannot express that: both of their arms come
// from the same build. So a change to evaluate is validated by running this
// driver twice, on either side of the change, against a panel built at the
// SAME pinned end_ts.
//
// Rebuild the panel between the two runs (TestBuildPanel). The samples
// carry evaluate.Quote values, so a cached panel from before a change to
// evaluate would report the old strategy under the new binary's name.
//
// Every column here is one the validation protocol asks for: gp/slot-hr is
// the objective, stuck share is what a sell-leg change must move, and the
// partial fractions say whether it moved for the stated reason.
func TestControlBaseline(t *testing.T) {
	env, cfg := setup(t)
	samples := mustLoad(t, env)

	byTick, ticks := panel.ByTick(samples)
	embargoS := int64((cfg.HorizonHours + cfg.SellWindowHours) * 3600)
	splits := panel.MakeSplits(ticks, []float64{0.6, 0.8, 1.0}, embargoS)

	var out strings.Builder
	w := func(f string, a ...any) {
		line := fmt.Sprintf(f, a...)
		out.WriteString(line + "\n")
		t.Log(line)
	}

	tradable := 0
	for _, s := range samples {
		if s.Reject == "" && s.Labelled {
			tradable++
		}
	}
	w("control baseline — shipped strategy, pinned end_ts=%d", env.EndTS)
	w("samples=%d  tradable=%d  ticks=%d", len(samples), tradable, len(ticks))
	w("")
	w("%-9s %6s %11s %11s %11s %8s %9s %10s %10s",
		"window", "trades", "gp/slot-hr", "P&L", "drawdown", "stuck%", "sellfill%", "buy frac", "sell frac")

	for _, sp := range splits {
		arm := panel.Simulate(byTick, sp.Eval, panel.BaselineScore, cfg)

		// Stuck share: selected trades whose buy filled and whose sell did
		// not. Counted here rather than borrowed from internal/experiment/
		// markout because that package imports this one.
		selected := map[int64]map[int64]bool{}
		for ts, ids := range arm.Selected {
			m := map[int64]bool{}
			for _, id := range ids {
				m[id] = true
			}
			selected[ts] = m
		}
		var stuck, filled int
		for ts, rows := range byTick {
			for _, s := range rows {
				if !selected[ts][s.ItemID] {
					continue
				}
				if s.YBuy {
					filled++
					if !s.YSell {
						stuck++
					}
				}
			}
		}
		stuckShare := math.NaN()
		if filled > 0 {
			stuckShare = float64(stuck) / float64(filled)
		}

		w("%-9s %6d %11.0f %11.0f %11.0f %7.1f%% %8.1f%% %10.3f %10.3f",
			sp.Name, arm.Trades, arm.GPPerSlotH, arm.PnL, arm.MaxDD,
			stuckShare*100, arm.SellFillRate*100,
			arm.PartialBuyFrac, arm.PartialSellFrac)
	}

	if err := env.Write("control_baseline.txt", out.String()); err != nil {
		t.Fatal(err)
	}
}
