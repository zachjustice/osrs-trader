package markout_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/experiment/markout"
	"github.com/zachjustice/quality-flipping-algorithm/internal/experiment/panel"
)

func setup(t *testing.T) (panel.Settings, *config.Config) {
	t.Helper()
	env, err := panel.Env()
	if errors.Is(err, panel.ErrNotConfigured) {
		t.Skip(err.Error())
	}
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(filepath.Join(env.Root, "config.yaml"), config.Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBPath = filepath.Join(env.Root, cfg.DBPath)
	cfg.JournalPath = filepath.Join(env.Root, cfg.JournalPath)
	return env, cfg
}

type armRow struct {
	name string
	mech markout.Mechanism
}

// TestMarkoutCharge runs the experiment's conditional item diagnostics.
//
// A charge is a scoring delta the evaluate registry cannot express, so the
// canonical replay cannot run it, and this driver reports no Portfolio
// economics: no gp/slot-hr, P&L, drawdown or difference in any of them. What
// it can show is whether each arm's top-ranked candidates per tick are the
// ones that get stuck less and mark out less (the mechanism), and which
// candidates the charge demotes (rank shift).
func TestMarkoutCharge(t *testing.T) {
	env, cfg := setup(t)
	if env.Build.Experiment.Name() == "joint-paths" {
		t.Skip("a per-unit mark-out delta is defined on the marginal-leg objective; a joint-paths quote has no P(buy) factor to weight it by")
	}
	samples, err := env.Load()
	if err != nil {
		t.Fatalf("build the panel first (panel.TestBuildPanel): %v", err)
	}
	byTick, ticks := panel.ByTick(samples)

	embargoS := int64((cfg.HorizonHours + cfg.SellWindowHours) * 3600)
	splits := panel.MakeSplits(ticks, []float64{0.6, 0.8, 1.0}, embargoS)

	r := panel.NewConditionalReport(fmt.Sprintf("mark-out charge experiment — panel pinned at end_ts=%d", env.EndTS))
	r.Line("Portfolio economics: none; a mark-out charge is not a registered experiment, so the replay cannot run it")
	r.Line("%d ticks, %d tradable candidates, top %d per tick by each arm's score",
		len(ticks), len(panel.RowsFor(byTick, ticks)), cfg.NSlots)

	mechPass := map[string]int{}
	for _, sp := range splits {
		trainRows := panel.RowsFor(byTick, sp.Train)
		charge := markout.FitCharge(trainRows)

		ctlMech := markout.Measure(panel.TopRanked(byTick, sp.Eval, panel.BaselineScore, cfg.NSlots))
		arms := []armRow{}
		for _, a := range []struct {
			name   string
			byFlow bool
		}{{"A flat", false}, {"B by-liquidity", true}} {
			top := panel.TopRanked(byTick, sp.Eval, charge.Scorer(a.byFlow), cfg.NSlots)
			arms = append(arms, armRow{a.name, markout.Measure(top)})
		}

		r.Line("")
		r.Line("=== %s ===  train %d | tune %d | eval %d ticks",
			sp.Name, len(sp.Train), len(sp.Tune), len(sp.Eval))
		r.Line("  fitted mark-out: flat %.4f  by flow quintile %v", charge.Flat, fmtFloats(charge.ByFlow))
		r.Line("                   stuck training rows per quintile %v", charge.NStuck)
		r.Line("")
		r.Line("  %-18s %11s %8s %13s", "arm", "candidates", "stuck%", "mark loss")
		r.Line("  %-18s %11d %7.1f%% %13.0f", "control", ctlMech.Candidates, ctlMech.StuckShare*100, ctlMech.MarkLoss)
		for _, a := range arms {
			if a.mech.StuckShare < ctlMech.StuckShare && a.mech.MarkLoss > ctlMech.MarkLoss {
				mechPass[a.name]++
			}
			r.Line("  %-18s %11d %7.1f%% %13.0f", a.name, a.mech.Candidates, a.mech.StuckShare*100, a.mech.MarkLoss)
		}

		r.Line("  rank shift by flow quintile (thin -> thick; negative = demoted):")
		r.Line("    A flat        %v", fmtFloats(markout.RankShiftByCharge(byTick, sp.Eval, charge, false, cfg)))
		r.Line("    B by-liquidity %v", fmtFloats(markout.RankShiftByCharge(byTick, sp.Eval, charge, true, cfg)))
	}

	r.Line("")
	r.Line("=== mechanism across windows ===")
	for _, name := range []string{"A flat", "B by-liquidity"} {
		r.Line("  %-18s fewer stuck and less mark loss than the control in %d/%d windows", name, mechPass[name], len(splits))
	}

	t.Log("\n" + r.String())
	if err := env.Write("markout.txt", r.String()); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote results to %s", env.OutDir)
}

func meanOf(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	var s float64
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func fmtFloats(xs []float64) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = fmt.Sprintf("%+.3f", x)
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// TestMarkoutSensitivity sweeps the charge fraction instead of fitting it.
//
// The fitted value lands near -0.0245 in every window, which is either a
// stable property of the market or a coincidence this experiment cannot
// see. Sweeping separates those: if the mechanism only appears in a narrow
// band around the fitted value, the charge is a tuned parameter wearing a
// mechanism's clothes. Like TestMarkoutCharge it is a conditional item
// diagnostic over each window's top-ranked candidates, with no Portfolio
// economics.
func TestMarkoutSensitivity(t *testing.T) {
	env, cfg := setup(t)
	samples, err := env.Load()
	if err != nil {
		t.Fatalf("build the panel first (panel.TestBuildPanel): %v", err)
	}
	byTick, ticks := panel.ByTick(samples)
	embargoS := int64((cfg.HorizonHours + cfg.SellWindowHours) * 3600)
	splits := panel.MakeSplits(ticks, []float64{0.6, 0.8, 1.0}, embargoS)

	r := panel.NewConditionalReport("mark-out sensitivity — fixed charge fractions, not fitted")
	r.Line("stuck-share change vs the control's top %d per tick, by window (negative = fewer stuck)", cfg.NSlots)
	r.Line("%-10s %-30s %10s %10s", "frac", "per window (pct points)", "mean", "mechanism")

	for _, frac := range []float64{0, -0.005, -0.01, -0.0245, -0.05, -0.10, -0.20} {
		c := markout.Charge{Flat: frac, ByFlow: make([]float64, markout.NQuintiles), NStuck: make([]int, markout.NQuintiles)}
		var diffs []float64
		wins := 0
		for _, sp := range splits {
			ctl := markout.Measure(panel.TopRanked(byTick, sp.Eval, panel.BaselineScore, cfg.NSlots))
			arm := markout.Measure(panel.TopRanked(byTick, sp.Eval, c.Scorer(false), cfg.NSlots))
			diffs = append(diffs, (arm.StuckShare-ctl.StuckShare)*100)
			if arm.StuckShare < ctl.StuckShare && arm.MarkLoss > ctl.MarkLoss {
				wins++
			}
		}
		r.Line("%-10.4f %-30s %+10.2f %8d/%d", frac, fmtFloats(diffs), meanOf(diffs), wins, len(splits))
	}

	// The breakeven reading: with a mark-out of m and a margin of n (both
	// as fractions of buy price), a flip only has positive expected value
	// when p_sell exceeds m/(n+m). This is the charge restated as a rule
	// an operator can apply by hand.
	r.Line("")
	r.Line("breakeven P(sell) by margin, at a 2.45%% mark-out:")
	r.Line("  %-14s %s", "margin", "needs P(sell) above")
	for _, marginPct := range []float64{0.5, 1, 2, 3, 5, 10} {
		m := 2.45
		r.Line("  %-14.1f%% %.0f%%", marginPct, m/(marginPct+m)*100)
	}

	t.Log("\n" + r.String())
	if err := env.Write("markout-sensitivity.txt", r.String()); err != nil {
		t.Fatal(err)
	}
}

// TestChargeCalibration checks whether the charge, at its measured
// fraction, actually equals the loss it is meant to price.
//
// The sensitivity sweep once found the best mean result at roughly four
// times the measured mark-out, which is a warning: a charge that works best
// at the wrong magnitude may be acting as a general tilt rather than pricing
// a specific cost. This test asks the direct question — over the control's
// top-ranked candidates per tick, does sum[(1 - p_sell_lcb) * mark * qty]
// match their labelled mark loss? It is a conditional item diagnostic.
func TestChargeCalibration(t *testing.T) {
	env, cfg := setup(t)
	samples, err := env.Load()
	if err != nil {
		t.Fatalf("build the panel first (panel.TestBuildPanel): %v", err)
	}
	byTick, ticks := panel.ByTick(samples)
	trainRows := panel.RowsFor(byTick, ticks)
	charge := markout.FitCharge(trainRows)

	var predStuck, realStuck float64
	var predLoss, realLoss float64
	var n int
	for _, rows := range panel.TopRanked(byTick, ticks, panel.BaselineScore, cfg.NSlots) {
		for _, s := range rows {
			n++
			predStuck += 1 - s.PSellLCB()
			if panel.Status(s) == "buy_only" {
				realStuck++
			}
			predLoss += (1 - s.PSellLCB()) * charge.PerUnit(s, false) * float64(s.Qty()) * s.PBuyLCB()
			realLoss += s.MarkPnL
		}
	}

	r := panel.NewConditionalReport(fmt.Sprintf("charge calibration over the control's top %d candidates per tick (%d)", cfg.NSlots, n))
	w := r.Line
	w("  P(stuck):    charged %.3f   actual %.3f   ratio %.2fx",
		predStuck/float64(n), realStuck/float64(n), (realStuck/float64(n))/(predStuck/float64(n)))
	w("  mark loss:   charged %14.0f   actual %14.0f   ratio %.2fx",
		predLoss, realLoss, realLoss/predLoss)
	w("")
	w("  A ratio far above 1.0 means the charge is too SMALL at its measured")
	w("  fraction, because (1 - p_sell_lcb) understates how often a flip")
	w("  really gets stuck. That is the same overconfidence the")
	w("  state-correction experiment measured: predicted P(sell|buy) 81%%")
	w("  against a realized 59%%. Inflating the mark-out fraction to")
	w("  compensate would be fixing the wrong term.")

	t.Log("\n" + r.String())
	if err := env.Write("markout-calibration.txt", r.String()); err != nil {
		t.Fatal(err)
	}
}
