package markout_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/experiment/markout"
	"github.com/zachjustice/osrs-trader/internal/experiment/panel"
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
	res  panel.ArmResult
	mech markout.Mechanism
}

// TestMarkoutCharge runs the pre-registered experiment
// (plans/done/2026_08_25-markout-charge.md).
func TestMarkoutCharge(t *testing.T) {
	env, cfg := setup(t)
	samples, err := env.Load()
	if err != nil {
		t.Fatalf("build the panel first (panel.TestBuildPanel): %v", err)
	}
	byTick, ticks := panel.ByTick(samples)

	embargoS := int64((cfg.HorizonHours + cfg.SellWindowHours) * 3600)
	splits := panel.MakeSplits(ticks, []float64{0.6, 0.8, 1.0}, embargoS)

	var out strings.Builder
	w := func(f string, a ...any) {
		line := fmt.Sprintf(f, a...)
		out.WriteString(line + "\n")
		t.Log(line)
	}

	w("mark-out charge experiment — panel pinned at end_ts=%d", env.EndTS)
	w("%d ticks, %d tradable candidates, %d slots, %d gp",
		len(ticks), len(panel.RowsFor(byTick, ticks)), cfg.NSlots, cfg.AvailableGold)

	// Absolute differences per arm per window, for the frozen criteria.
	absDiff := map[string][]float64{}
	ddWorse := map[string]int{}
	mechPass := map[string]int{}
	winsAbs := map[string]int{}

	for _, sp := range splits {
		trainRows := panel.RowsFor(byTick, sp.Train)
		charge := markout.FitCharge(trainRows)
		flowMed, marginMed := panel.Medians(trainRows)

		ctl := panel.Simulate(byTick, sp.Eval, panel.BaselineScore, cfg)
		ctlMech := markout.Measure(byTick, ctl)

		arms := []armRow{}
		for _, a := range []struct {
			name   string
			byFlow bool
		}{{"A flat", false}, {"B by-liquidity", true}} {
			r := panel.Simulate(byTick, sp.Eval, charge.Scorer(a.byFlow), cfg)
			arms = append(arms, armRow{a.name, r, markout.Measure(byTick, r)})
		}
		cRes := panel.Simulate(markout.ThinExclusion(byTick, flowMed, marginMed), sp.Eval, panel.BaselineScore, cfg)
		arms = append(arms, armRow{"C thin-exclusion", cRes, markout.Measure(byTick, cRes)})

		w("")
		w("=== %s ===  train %d | tune %d | eval %d ticks",
			sp.Name, len(sp.Train), len(sp.Tune), len(sp.Eval))
		w("  fitted mark-out: flat %.4f  by flow quintile %v", charge.Flat, fmtFloats(charge.ByFlow))
		w("                   stuck training rows per quintile %v", charge.NStuck)
		w("")
		w("  %-18s %11s %11s %9s %14s %11s %8s %13s",
			"arm", "gp/slot-hr", "abs diff", "pct", "P&L", "drawdown", "stuck%", "mark loss")
		w("  %-18s %11.1f %11s %9s %14.0f %11.0f %7.1f%% %13.0f",
			"control", ctl.GPPerSlotH, "—", "—", ctl.PnL, ctl.MaxDD,
			ctlMech.StuckShare*100, ctlMech.MarkLoss)
		for _, a := range arms {
			d := a.res.GPPerSlotH - ctl.GPPerSlotH
			absDiff[a.name] = append(absDiff[a.name], d)
			if d > 0 {
				winsAbs[a.name]++
			}
			if a.res.MaxDD > ctl.MaxDD {
				ddWorse[a.name]++
			}
			if a.mech.StuckShare < ctlMech.StuckShare && a.mech.MarkLoss > ctlMech.MarkLoss {
				mechPass[a.name]++
			}
			w("  %-18s %11.1f %+11.1f %+8.1f%% %14.0f %11.0f %7.1f%% %13.0f",
				a.name, a.res.GPPerSlotH, d, panel.PctDelta(a.res.GPPerSlotH, ctl.GPPerSlotH),
				a.res.PnL, a.res.MaxDD, a.mech.StuckShare*100, a.mech.MarkLoss)
		}

		for _, a := range arms[:2] {
			lo, hi := panel.BootstrapCI(a.res, ctl, 2000, 42)
			w("  %-18s paired bootstrap 90%% CI on the difference: [%.0f, %.0f]", a.name, lo, hi)
		}

		w("  rank shift by flow quintile (thin -> thick; negative = demoted):")
		w("    A flat        %v", fmtFloats(markout.RankShiftByCharge(byTick, sp.Eval, charge, false, cfg)))
		w("    B by-liquidity %v", fmtFloats(markout.RankShiftByCharge(byTick, sp.Eval, charge, true, cfg)))
	}

	w("")
	w("=== pre-registered criteria ===")
	for _, name := range []string{"A flat", "B by-liquidity", "C thin-exclusion"} {
		d := absDiff[name]
		mean := meanOf(d)
		exW3 := meanOf(d[:len(d)-1])
		w("  %-18s abs diffs %v", name, fmtFloats(d))
		w("  %-18s mean %+.1f | mean excl. window-3 %+.1f | wins %d/3 | drawdown worse %d/3 | mechanism %d/3",
			"", mean, exW3, winsAbs[name], ddWorse[name], mechPass[name])
	}
	cMean := meanOf(absDiff["C thin-exclusion"])
	for _, name := range []string{"A flat", "B by-liquidity"} {
		w("  %s vs arm C on mean absolute: %+.1f vs %+.1f -> %s",
			name, meanOf(absDiff[name]), cMean,
			passFail(meanOf(absDiff[name]) > cMean))
	}

	if err := env.Write("markout.txt", out.String()); err != nil {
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

func passFail(ok bool) string {
	if ok {
		return "PASS"
	}
	return "FAIL"
}

// TestMarkoutSensitivity sweeps the charge fraction instead of fitting it.
//
// The fitted value lands near -0.0245 in every window, which is either a
// stable property of the market or a coincidence this experiment cannot
// see. Sweeping separates those: if the result only survives in a narrow
// band around the fitted value, the charge is a tuned parameter wearing a
// mechanism's clothes. If it holds across a wide band, the exact number
// does not matter and a single named constant is defensible.
func TestMarkoutSensitivity(t *testing.T) {
	env, cfg := setup(t)
	samples, err := env.Load()
	if err != nil {
		t.Fatalf("build the panel first (panel.TestBuildPanel): %v", err)
	}
	byTick, ticks := panel.ByTick(samples)
	embargoS := int64((cfg.HorizonHours + cfg.SellWindowHours) * 3600)
	splits := panel.MakeSplits(ticks, []float64{0.6, 0.8, 1.0}, embargoS)

	var out strings.Builder
	w := func(f string, a ...any) {
		line := fmt.Sprintf(f, a...)
		out.WriteString(line + "\n")
		t.Log(line)
	}
	w("mark-out sensitivity — fixed charge fractions, not fitted")
	w("%-10s %12s %12s %12s %12s %10s", "frac", "w1 abs", "w2 abs", "w3 abs", "mean", "wins")

	for _, frac := range []float64{0, -0.005, -0.01, -0.0245, -0.05, -0.10, -0.20} {
		c := markout.Charge{Flat: frac, ByFlow: make([]float64, markout.NQuintiles), NStuck: make([]int, markout.NQuintiles)}
		var diffs []float64
		wins := 0
		for _, sp := range splits {
			ctl := panel.Simulate(byTick, sp.Eval, panel.BaselineScore, cfg)
			arm := panel.Simulate(byTick, sp.Eval, c.Scorer(false), cfg)
			d := arm.GPPerSlotH - ctl.GPPerSlotH
			diffs = append(diffs, d)
			if d > 0 {
				wins++
			}
		}
		w("%-10.4f %+12.1f %+12.1f %+12.1f %+12.1f %8d/3",
			frac, diffs[0], diffs[1], diffs[2], meanOf(diffs), wins)
	}

	// The breakeven reading: with a mark-out of m and a margin of n (both
	// as fractions of buy price), a flip only has positive expected value
	// when p_sell exceeds m/(n+m). This is the charge restated as a rule
	// an operator can apply by hand.
	w("")
	w("breakeven P(sell) by margin, at a 2.45%% mark-out:")
	w("  %-14s %s", "margin", "needs P(sell) above")
	for _, marginPct := range []float64{0.5, 1, 2, 3, 5, 10} {
		m := 2.45
		w("  %-14.1f%% %.0f%%", marginPct, m/(marginPct+m)*100)
	}

	if err := env.Write("markout-sensitivity.txt", out.String()); err != nil {
		t.Fatal(err)
	}
}

// TestChargeCalibration checks whether the charge, at its measured
// fraction, actually equals the loss it is meant to price.
//
// The sensitivity sweep found the best mean result at roughly four times
// the measured mark-out, which is a warning: a charge that works best at
// the wrong magnitude may be acting as a general tilt rather than pricing
// a specific cost. This test asks the direct question — over the control's
// own selections, does sum[(1 - p_sell_lcb) * mark * qty] match the mark
// loss that actually happened?
func TestChargeCalibration(t *testing.T) {
	env, cfg := setup(t)
	samples, err := env.Load()
	if err != nil {
		t.Fatalf("build the panel first (panel.TestBuildPanel): %v", err)
	}
	byTick, ticks := panel.ByTick(samples)
	trainRows := panel.RowsFor(byTick, ticks)
	charge := markout.FitCharge(trainRows)

	ctl := panel.Simulate(byTick, ticks, panel.BaselineScore, cfg)

	var predStuck, realStuck float64
	var predLoss, realLoss float64
	var n int
	for ts, ids := range ctl.Selected {
		chosen := map[int64]bool{}
		for _, id := range ids {
			chosen[id] = true
		}
		for _, s := range byTick[ts] {
			if !chosen[s.ItemID] {
				continue
			}
			n++
			predStuck += 1 - s.PSellLCB()
			if panel.Status(s) == "buy_only" {
				realStuck++
			}
			predLoss += (1 - s.PSellLCB()) * charge.PerUnit(s, false) * float64(s.Qty()) * s.PBuyLCB()
			realLoss += s.MarkPnL
		}
	}

	var out strings.Builder
	w := func(f string, a ...any) {
		line := fmt.Sprintf(f, a...)
		out.WriteString(line + "\n")
		t.Log(line)
	}
	w("charge calibration over %d control-selected trades", n)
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

	if err := env.Write("markout-calibration.txt", out.String()); err != nil {
		t.Fatal(err)
	}
}
