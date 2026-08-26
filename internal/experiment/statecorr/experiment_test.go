package statecorr_test

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/experiment/panel"
	"github.com/zachjustice/osrs-trader/internal/experiment/statecorr"
)

type fitParams struct {
	NBuckets int
	Ridge    float64
}

// logLoss on the tune split, averaged over the two probability heads. This
// is the ONLY quantity hyperparameters are selected on, and it is computed
// on the tune split alone — the evaluation split is never scored until the
// model is frozen.
func tuneLoss(c *statecorr.Correction, rows []panel.Sample, horizonH, sellWindowH float64) float64 {
	var buyLoss, sellLoss float64
	var nBuy, nSell int
	for _, s := range rows {
		if !s.Labelled {
			continue
		}
		cor := c.Apply(s, horizonH, sellWindowH)
		buyLoss += binaryLogLoss(cor.PBuy, s.YBuy)
		nBuy++
		if s.YSellOK {
			sellLoss += binaryLogLoss(cor.PSell, s.YSell)
			nSell++
		}
	}
	if nBuy == 0 || nSell == 0 {
		return math.Inf(1)
	}
	return 0.5*(buyLoss/float64(nBuy)) + 0.5*(sellLoss/float64(nSell))
}

func binaryLogLoss(p float64, y bool) float64 {
	const eps = 1e-9
	p = math.Max(eps, math.Min(1-eps, p))
	if y {
		return -math.Log(p)
	}
	return -math.Log(1 - p)
}

func TestRunExperiment(t *testing.T) {
	env, cfg := setup(t)
	samples := mustLoad(t, env)

	byTick, ticks := panel.ByTick(samples)

	embargoS := int64((cfg.HorizonHours + cfg.SellWindowHours) * 3600)
	splits := panel.MakeSplits(ticks, []float64{0.6, 0.8, 1.0}, embargoS)

	var out strings.Builder
	w := func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		out.WriteString(line + "\n")
		t.Log(line)
	}

	w("state-correction experiment — %d ticks, %d tradable candidates", len(ticks), len(panel.RowsFor(byTick, ticks)))
	w("embargo %.1fh between splits; horizon %.2fh, sell window %.2fh, %d slots, %d gp",
		float64(embargoS)/3600, cfg.HorizonHours, cfg.SellWindowHours, cfg.NSlots, cfg.AvailableGold)

	grid := []fitParams{}
	for _, nb := range []int{4, 5, 6} {
		for _, r := range []float64{0.1, 1, 10, 100} {
			grid = append(grid, fitParams{nb, r})
		}
	}

	for _, sp := range splits {
		w("")
		w("=== %s ===", sp.Name)
		w("train %d ticks | tune %d | eval %d  (eval %d .. %d)",
			len(sp.Train), len(sp.Tune), len(sp.Eval), sp.EvalStartTS, sp.EvalEndTS)

		trainRows := panel.RowsFor(byTick, sp.Train)
		tuneRows := panel.RowsFor(byTick, sp.Tune)

		best := fitParams{}
		bestLoss := math.Inf(1)
		var bestModel *statecorr.Correction
		for _, p := range grid {
			c := statecorr.FitCorrection(trainRows, p.NBuckets, p.Ridge)
			l := tuneLoss(c, tuneRows, cfg.HorizonHours, cfg.SellWindowHours)
			if l < bestLoss {
				bestLoss, best, bestModel = l, p, c
			}
		}
		w("tuned: buckets=%d ridge=%g (tune log-loss %.4f) — FROZEN", best.NBuckets, best.Ridge, bestLoss)

		ctl := panel.ArmResult{}
		exp := panel.ArmResult{}
		ctl, exp = runArms(byTick, sp.Eval, bestModel, cfg)

		w("")
		w("  primary — realized gp/slot-hr")
		w("    control    %12.1f   (P&L %14.0f over %8.1f slot-h, %d trades)", ctl.GPPerSlotH, ctl.PnL, ctl.SlotHours, ctl.Trades)
		w("    experiment %12.1f   (P&L %14.0f over %8.1f slot-h, %d trades)", exp.GPPerSlotH, exp.PnL, exp.SlotHours, exp.Trades)
		w("    delta      %+11.2f%%", panel.PctDelta(exp.GPPerSlotH, ctl.GPPerSlotH))

		lo, hi := panel.BootstrapCI(exp, ctl, 2000, 42)
		w("    paired block bootstrap (by item) 90%% CI on the gp/slot-hr difference: [%.1f, %.1f]", lo, hi)

		w("  drawdown   control %14.0f   experiment %14.0f   (%+.1f%%)", ctl.MaxDD, exp.MaxDD, panel.PctDelta(exp.MaxDD, ctl.MaxDD))
		w("  fills      buy  control %.3f  experiment %.3f", ctl.BuyFillRate, exp.BuyFillRate)
		w("             sell control %.3f  experiment %.3f", ctl.SellFillRate, exp.SellFillRate)
		w("  partial    buy-frac control %.3f  experiment %.3f", ctl.PartialBuyFrac, exp.PartialBuyFrac)
		w("             sell-frac control %.3f  experiment %.3f", ctl.PartialSellFrac, exp.PartialSellFrac)
		w("  time-to-fill (median h) control %.3f  experiment %.3f", ctl.TimeToFillH, exp.TimeToFillH)

		ov, shift := panel.Overlap(exp, ctl)
		w("  selection  overlap %.3f of control's picks; mean |rank shift| among shared picks %.2f", ov, shift)

		// Calibration over every evaluation candidate, not just the traded
		// ones: calibration is a property of the model, and scoring it on
		// the arm's own selections would grade each arm on a different,
		// self-chosen sample.
		evalRows := panel.RowsFor(byTick, sp.Eval)
		cb, cs, eb, es := calibrations(evalRows, bestModel, cfg)
		w("")
		w("  calibration (all %d eval candidates)", len(evalRows))
		w("    buy   ECE control %.4f -> experiment %.4f   Brier %.4f -> %.4f", cb.ECE, eb.ECE, cb.Brier, eb.Brier)
		w("    sell  ECE control %.4f -> experiment %.4f   Brier %.4f -> %.4f", cs.ECE, es.ECE, cs.Brier, es.Brier)

		w("  buy deciles (pred -> real, n):")
		w("%s", decileTable(cb, eb))
		w("  sell deciles (pred -> real, n):")
		w("%s", decileTable(cs, es))

		// Ablation: recalibration alone, no state features. Reported
		// separately and clearly labelled — it is a diagnostic run after
		// the pre-registered comparison, not part of the pass/fail test.
		abl := statecorr.FitCorrectionIsotonicOnly(trainRows, best.NBuckets, best.Ridge)
		_, ablArm := runArms(byTick, sp.Eval, abl, cfg)
		_, _, ab, as := calibrations(evalRows, abl, cfg)
		w("")
		w("  ablation — isotonic recalibration only, state features removed")
		w("    gp/slot-hr %10.1f  (%+.2f%% vs control; full model was %+.2f%%)",
			ablArm.GPPerSlotH, panel.PctDelta(ablArm.GPPerSlotH, ctl.GPPerSlotH), panel.PctDelta(exp.GPPerSlotH, ctl.GPPerSlotH))
		w("    buy  ECE %.4f  Brier %.4f   (full model %.4f / %.4f)", ab.ECE, ab.Brier, eb.ECE, eb.Brier)
		w("    sell ECE %.4f  Brier %.4f   (full model %.4f / %.4f)", as.ECE, as.Brier, es.ECE, es.Brier)
		w("    drawdown %14.0f  (control %14.0f)", ablArm.MaxDD, ctl.MaxDD)

		// Segments, split at the TRAINING median so the cut is not chosen
		// with knowledge of the evaluation period.
		flowMed, marginMed := panel.Medians(trainRows)
		w("")
		w("  segments (train medians: full_flow %.1f, margin %.4f)", flowMed, marginMed)
		for _, seg := range []struct {
			name string
			keep func(panel.Sample) bool
		}{
			{"high-volume / low-margin", func(s panel.Sample) bool {
				return s.FullFlow >= flowMed && panel.Margin(s) < marginMed
			}},
			{"low-volume / high-margin", func(s panel.Sample) bool {
				return s.FullFlow < flowMed && panel.Margin(s) >= marginMed
			}},
		} {
			segTick := panel.FilterTicks(byTick, seg.keep)
			sc, se := runArms(segTick, sp.Eval, bestModel, cfg)
			w("    %-26s control %10.1f  experiment %10.1f  (%+.2f%%, %d vs %d trades)",
				seg.name, sc.GPPerSlotH, se.GPPerSlotH, panel.PctDelta(se.GPPerSlotH, sc.GPPerSlotH), sc.Trades, se.Trades)
		}
	}

	if err := env.Write("results.txt", out.String()); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote results to %s", env.OutDir)
}

func runArms(byTick map[int64][]panel.Sample, eval []panel.Tick, model *statecorr.Correction, cfg *config.Config) (ctl, exp panel.ArmResult) {
	return panel.Simulate(byTick, eval, panel.BaselineScore, cfg),
		panel.Simulate(byTick, eval, func(s panel.Sample) float64 {
			return model.Apply(s, cfg.HorizonHours, cfg.SellWindowHours).Score
		}, cfg)
}

func calibrations(rows []panel.Sample, m *statecorr.Correction, cfg *config.Config) (ctlBuy, ctlSell, expBuy, expSell panel.CalErr) {
	var cbP, cbY, csP, csY, ebP, ebY, esP, esY []float64
	for _, s := range rows {
		cor := m.Apply(s, cfg.HorizonHours, cfg.SellWindowHours)
		cbP = append(cbP, s.PBuy)
		cbY = append(cbY, panel.BoolF(s.YBuy))
		ebP = append(ebP, cor.PBuy)
		ebY = append(ebY, panel.BoolF(s.YBuy))
		if s.YSellOK {
			csP = append(csP, s.PSell)
			csY = append(csY, panel.BoolF(s.YSell))
			esP = append(esP, cor.PSell)
			esY = append(esY, panel.BoolF(s.YSell))
		}
	}
	return panel.Calibrate(cbP, cbY), panel.Calibrate(csP, csY),
		panel.Calibrate(ebP, ebY), panel.Calibrate(esP, esY)
}

func decileTable(ctl, exp panel.CalErr) string {
	var b strings.Builder
	for i := range ctl.Deciles {
		c := ctl.Deciles[i]
		if c.N == 0 && exp.Deciles[i].N == 0 {
			continue
		}
		e := exp.Deciles[i]
		fmt.Fprintf(&b, "      [%.1f,%.1f)  ctl %.3f->%.3f (n=%5d)   exp %.3f->%.3f (n=%5d)\n",
			c.Lo, c.Hi, c.MeanPred, c.MeanReal, c.N, e.MeanPred, e.MeanReal, e.N)
	}
	return strings.TrimRight(b.String(), "\n")
}
