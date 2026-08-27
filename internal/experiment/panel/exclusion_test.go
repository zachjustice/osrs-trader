package panel_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/experiment/panel"
)

// TestThinExclusion asks whether simply declining to trade the thin,
// high-margin segment beats the control — held to the same out-of-sample
// discipline as the state-correction experiment, so the two results are
// comparable rather than one being graded more leniently than the other.
//
// The cut points come from the TRAINING split of each window, never from
// the evaluation period, and the evaluation windows are the same disjoint
// three.
func TestThinExclusion(t *testing.T) {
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
	w("thin-segment exclusion — same three disjoint out-of-sample windows")

	for _, sp := range splits {
		trainRows := panel.RowsFor(byTick, sp.Train)
		flowMed, marginMed := panel.Medians(trainRows)

		ctl := panel.Simulate(byTick, sp.Eval, panel.BaselineScore, cfg)

		variants := []struct {
			name string
			drop func(panel.Sample) bool
		}{
			{"drop low-flow & high-margin", func(s panel.Sample) bool {
				return s.FullFlow() < flowMed && panel.Margin(s) >= marginMed
			}},
			{"drop all low-flow", func(s panel.Sample) bool {
				return s.FullFlow() < flowMed
			}},
		}

		w("")
		w("=== %s === (train medians: flow %.1f, margin %.4f)", sp.Name, flowMed, marginMed)
		w("  control                       %10.1f gp/slot-hr  P&L %12.0f  DD %10.0f  %d trades",
			ctl.GPPerSlotH, ctl.PnL, ctl.MaxDD, ctl.Trades)
		for _, v := range variants {
			keep := func(s panel.Sample) bool { return !v.drop(s) }
			arm := panel.Simulate(panel.FilterTicks(byTick, keep), sp.Eval, panel.BaselineScore, cfg)
			lo, hi := panel.BootstrapCI(arm, ctl, 2000, 42)
			w("  %-28s  %10.1f gp/slot-hr  P&L %12.0f  DD %10.0f  %d trades  (%+.1f%%, CI [%.0f, %.0f])",
				v.name, arm.GPPerSlotH, arm.PnL, arm.MaxDD, arm.Trades,
				panel.PctDelta(arm.GPPerSlotH, ctl.GPPerSlotH), lo, hi)
		}
	}

	if err := env.Write("exclusion.txt", out.String()); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote artefact to %s", env.OutDir)
}
