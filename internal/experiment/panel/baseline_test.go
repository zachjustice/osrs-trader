package panel_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/experiment/panel"
)

// TestControlBaseline reports the panel arm's own Portfolio economics over
// the three disjoint evaluation windows, and nothing else.
//
// It exists because the thing being compared is not two arms inside one
// binary — it is the tool before a change against the tool after it. The
// arm drivers beside this one cannot express that: both of their arms come
// from the same build. So a change to evaluate is validated by running this
// driver twice, on either side of the change, against a panel built at the
// SAME pinned end_ts.
//
// Every figure comes from the canonical replay of the panel's arm
// (PANEL_EXPERIMENT, the control when unset) over each window, on the
// controlled clock and the configured gold and Slots: gp/slot-hr is the
// objective, the terminal inventory is what a sell-leg change must move, and
// the replay's touch and fill fractions say whether it moved for the stated
// reason. The panel is read only for the windows' bounds.
func TestControlBaseline(t *testing.T) {
	env, cfg := setup(t)
	samples := mustLoad(t, env)

	_, ticks := panel.ByTick(samples)
	embargoS := int64((cfg.HorizonHours + cfg.SellWindowHours) * 3600)
	splits := panel.MakeSplits(ticks, []float64{0.6, 0.8, 1.0}, embargoS)

	var out strings.Builder
	w := func(f string, a ...any) {
		line := fmt.Sprintf(f, a...)
		out.WriteString(line + "\n")
		t.Log(line)
	}
	w("baseline — arm %s, pinned end_ts=%d, %d panel ticks", env.ArmLabel(), env.EndTS, len(ticks))

	for _, sp := range splits {
		clock, err := panel.WindowClock(sp.EvalStartTS, sp.EvalEndTS,
			panel.PortfolioDecisionStepS, panel.PortfolioRevisitEveryS, embargoS)
		if err != nil {
			t.Fatal(err)
		}
		cmp := panel.PortfolioComparison{Clock: clock, TopN: panel.PortfolioTopN}
		arm, err := cmp.Run(context.Background(), cfg, env.Build.Experiment)
		if err != nil {
			t.Fatalf("%s: %v", sp.Name, err)
		}
		table, err := panel.RenderPortfolio(arm)
		if err != nil {
			t.Fatal(err)
		}
		r := arm.Replay
		w("")
		w("=== %s === eval %d..%d", sp.Name, sp.EvalStartTS, sp.EvalEndTS)
		w("%s", strings.TrimRight(table, "\n"))
		w("  terminal inventory: %d units at cost %d", r.Economics.Terminal.Units, r.Economics.Terminal.CostGP)
		w("  buy touch realized %.1f%% (mean qty filled %.3f); sell touch given buy %.1f%% (mean qty sold %.3f)",
			r.RealBuyTouch*100, r.MeanBuyFrac, r.RealSellTouch*100, r.MeanSellFrac)
	}

	if err := env.Write("control_baseline.txt", out.String()); err != nil {
		t.Fatal(err)
	}
}
