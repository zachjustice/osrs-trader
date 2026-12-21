package panel_test

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/experiment/panel"
)

// TestRecencyHalfLifeSweep sweeps the recency half-life. It rebuilds the
// panel for every cell because recency weighting can change the quote's
// price, size, rejection, and therefore its label. All cells still share one
// pinned tick set and the widest outcome span, and every result is evaluated
// on the same three disjoint, embargoed temporal folds.
//
// Each cell is a recency-half-life experiment, so its Portfolio economics are
// the canonical replay of that experiment over each fold's window, on one
// controlled clock every cell shares; the coupled cell of each window is
// that window's control. Rank agreement and the cell diagnostics are
// conditional item diagnostics over the rebuilt panels.
//
// The driver is env-gated through panel.Env, so an ordinary go test never
// opens the operator databases. Run it with one scratch output directory:
//
//	PANEL_OUT=/private/tmp/recency-sweep \
//	PANEL_END_TS=<pinned-market-ts> \
//	go test ./internal/experiment/panel -run TestRecencyHalfLifeSweep -v
func TestRecencyHalfLifeSweep(t *testing.T) {
	env, baseCfg := setup(t)
	if !env.Build.Experiment.IsControl() {
		t.Fatal("recency sweep owns its half-life matrix; unset PANEL_EXPERIMENT")
	}

	const widestOutcomeSpanH = 1.0 // h=0.5 buy + h=0.5 sell.
	widestOutcomeSpanS := int64(widestOutcomeSpanH * 3600)
	ticks, err := panel.LoadTicks(baseCfg, testPortfolioOwner(env.UserID), 6, 8, widestOutcomeSpanH, env.EndTS)
	if err != nil {
		t.Fatal(err)
	}
	if len(ticks) == 0 {
		t.Fatal("no ticks matched")
	}
	splits := panel.MakeSplits(ticks, []float64{0.6, 0.8, 1.0}, widestOutcomeSpanS)
	if len(splits) < 2 {
		t.Fatalf("need at least two disjoint temporal folds, got %d", len(splits))
	}
	// One comparison per fold, shared by every cell: the clock's cutoff
	// gives every window the widest span to resolve its Offers.
	folds := make([]panel.PortfolioComparison, len(splits))
	for i, split := range splits {
		clock, err := panel.WindowClock(split.EvalStartTS, split.EvalEndTS,
			panel.PortfolioDecisionStepS, panel.PortfolioRevisitEveryS, widestOutcomeSpanS)
		if err != nil {
			t.Fatal(err)
		}
		folds[i] = panel.PortfolioComparison{Clock: clock, TopN: panel.PortfolioTopN}
	}

	windows := []float64{0.25, 0.5}
	halfLives := []float64{0.25, 0.5, 1.5, 4, 24}
	results := make([]recencyCellResult, 0, len(windows)*len(halfLives))
	for _, windowH := range windows {
		for _, halfLifeH := range halfLives {
			cfg := *baseCfg
			cfg.HorizonHours = windowH
			cfg.SellWindowHours = windowH

			opts := panel.BuildOptions{}
			coupled := halfLifeH == windowH
			if !coupled {
				opts.Experiment, err = evaluate.NewExperiment("recency-half-life", map[string]float64{
					"buy_half_life_h": halfLifeH, "sell_half_life_h": halfLifeH})
				if err != nil {
					t.Fatal(err)
				}
			}
			cellName := fmt.Sprintf("window-%s_half-life-%s", compactFloat(windowH), compactFloat(halfLifeH))
			cellEnv := panel.Settings{
				OutDir: filepath.Join(env.OutDir, cellName), EndTS: env.EndTS,
				Root: env.Root, Build: opts,
			}
			if err := os.MkdirAll(cellEnv.OutDir, 0o755); err != nil {
				t.Fatal(err)
			}
			armLabel := fmt.Sprintf("window_h=%s buy_recency_half_life_h=%s sell_recency_half_life_h=%s coupled=%t\n",
				compactFloat(windowH), compactFloat(halfLifeH), compactFloat(halfLifeH), coupled)

			started := time.Now()
			samples, reused := loadRecencyCell(cellEnv, armLabel)
			if reused {
				t.Logf("reusing %s", cellName)
			} else {
				t.Logf("building %s (coupled=%t)", cellName, coupled)
				last := -1
				samples, err = panel.Build(context.Background(), &cfg, ticks, env.EndTS, opts, func(done, total int) {
					if pct := done * 100 / total; pct/20 != last/20 {
						last = pct
						t.Logf("%s: %d%% (%d/%d ticks)", cellName, pct, done, total)
					}
				})
				if err != nil {
					t.Fatalf("%s: %v", cellName, err)
				}
				if err := cellEnv.Save(samples); err != nil {
					t.Fatal(err)
				}
				if err := cellEnv.Write("arm.txt", armLabel); err != nil {
					t.Fatal(err)
				}
			}

			result := summarizeRecencyCell(windowH, halfLifeH, coupled, samples, splits, &cfg)
			for fi, cmp := range folds {
				arm, err := cmp.Run(context.Background(), &cfg, opts.Experiment)
				if err != nil {
					t.Fatalf("%s %s: %v", cellName, splits[fi].Name, err)
				}
				result.Folds = append(result.Folds, arm)
				for _, item := range arm.Replay.Items {
					if guardrail := guardrailName(item.ItemName); guardrail != "" {
						result.GuardrailSelected[guardrail] += item.Selections
					}
				}
			}
			if !reused {
				result.BuildSeconds = time.Since(started).Seconds()
			}
			results = append(results, result)
			t.Logf("built %s: samples=%d labelled=%d tradable=%d in %.1fs",
				cellName, result.Samples, result.Labelled, result.Tradable, result.BuildSeconds)
		}
	}

	report, err := renderRecencySweep(env.EndTS, ticks, splits, results)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Write("recency_sweep.txt", report); err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + report)
}

func loadRecencyCell(env panel.Settings, armLabel string) ([]panel.Sample, bool) {
	gotLabel, err := os.ReadFile(filepath.Join(env.OutDir, "arm.txt"))
	if err != nil || string(gotLabel) != armLabel {
		return nil, false
	}
	samples, err := env.Load()
	if err != nil {
		return nil, false
	}
	return samples, true
}

type recencyCellResult struct {
	WindowH, HalfLifeH float64
	Coupled            bool
	BuildSeconds       float64
	Samples            int
	Labelled           int
	YBuy               int
	YSell              int
	Rejected           int
	Tradable           int
	BuyQ               [3]int
	SellQ              [3]int
	QtyQ               [3]int
	NConditioningQ     [3]int
	// Folds is the cell's Portfolio economics per fold, from the replay, and
	// Top its conditional top-NSlots ranking per fold.
	Folds             []panel.PortfolioResult
	Top               []map[int64][]panel.Sample
	GuardrailRows     map[string]int
	GuardrailTradable map[string]int
	GuardrailSelected map[string]int
}

func summarizeRecencyCell(windowH, halfLifeH float64, coupled bool, samples []panel.Sample, splits []panel.Split, cfg *config.Config) recencyCellResult {
	r := recencyCellResult{
		WindowH: windowH, HalfLifeH: halfLifeH, Coupled: coupled,
		Samples: len(samples), GuardrailRows: map[string]int{},
		GuardrailTradable: map[string]int{}, GuardrailSelected: map[string]int{},
	}
	buys := make([]int, 0, len(samples))
	sells := make([]int, 0, len(samples))
	qtys := make([]int, 0, len(samples))
	conditioning := make([]int, 0, len(samples))
	for _, s := range samples {
		guardrail := guardrailName(s.Name)
		if guardrail != "" {
			r.GuardrailRows[guardrail]++
		}
		buys = append(buys, s.Buy())
		sells = append(sells, s.Sell())
		qtys = append(qtys, s.Qty())
		conditioning = append(conditioning, s.Quote.RT.NConditioning)
		if s.Labelled {
			r.Labelled++
		}
		if s.YBuy {
			r.YBuy++
		}
		if s.YSellOK && s.YSell {
			r.YSell++
		}
		if s.Reject != "" {
			r.Rejected++
		}
		if panel.Tradable(s) {
			r.Tradable++
			if guardrail != "" {
				r.GuardrailTradable[guardrail]++
			}
		}
	}
	r.BuyQ = integerQuartiles(buys)
	r.SellQ = integerQuartiles(sells)
	r.QtyQ = integerQuartiles(qtys)
	r.NConditioningQ = integerQuartiles(conditioning)

	byTick, _ := panel.ByTick(samples)
	for _, split := range splits {
		r.Top = append(r.Top, panel.TopRanked(byTick, split.Eval, panel.BaselineScore, cfg.NSlots))
	}
	return r
}

func renderRecencySweep(endTS int64, ticks []panel.Tick, splits []panel.Split, results []recencyCellResult) (string, error) {
	var out strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }
	w("recency half-life sweep — pinned end_ts=%d", endTS)
	w("common ticks=%d first=%d last=%d widest_outcome_span_h=1", len(ticks), ticks[0].RunTS, ticks[len(ticks)-1].RunTS)
	w("")
	w("disjoint temporal folds")
	for _, split := range splits {
		w("  %s eval=%d..%d ticks=%d", split.Name, split.EvalStartTS, split.EvalEndTS, len(split.Eval))
	}
	w("")
	w("cell diagnostics (quartiles are p25/p50/p75 over every rebuilt quote; %s)", panel.ConditionalLabel)
	w("window half_life coupled samples labelled y_buy y_sell rejected tradable buy_q sell_q qty_q n_conditioning_q build_s")
	for _, r := range results {
		w("%s %s %t %d %d %d %d %d %d %s %s %s %s %.1f",
			compactFloat(r.WindowH), compactFloat(r.HalfLifeH), r.Coupled,
			r.Samples, r.Labelled, r.YBuy, r.YSell, r.Rejected, r.Tradable,
			formatQuartiles(r.BuyQ), formatQuartiles(r.SellQ), formatQuartiles(r.QtyQ),
			formatQuartiles(r.NConditioningQ), r.BuildSeconds)
	}

	for _, windowH := range []float64{0.25, 0.5} {
		baseline := findRecencyCell(results, windowH, windowH)
		var arms []recencyCellResult
		for _, r := range results {
			if r.WindowH == windowH && r.HalfLifeH != windowH {
				arms = append(arms, r)
			}
		}
		for fi, split := range splits {
			w("")
			w("outcomes — window_h=%s %s (control: the coupled half-life)", compactFloat(windowH), split.Name)
			armFolds := make([]panel.PortfolioResult, len(arms))
			for i, r := range arms {
				armFolds[i] = r.Folds[fi]
			}
			table, err := panel.RenderPortfolio(baseline.Folds[fi], armFolds...)
			if err != nil {
				return "", err
			}
			out.WriteString(table)
			agreement := panel.NewConditionalReport("top-NSlots rank agreement with the coupled cell")
			agreement.Line("half_life selection_overlap rank_shift")
			for _, r := range arms {
				overlap, rankShift := panel.RankAgreement(r.Top[fi], baseline.Top[fi])
				agreement.Line("%s %.4f %.4f", compactFloat(r.HalfLifeH), overlap, rankShift)
			}
			out.WriteString(agreement.String())
		}
		w("fold wins (highest realized gp/slot-hr of the window's cells)")
		for _, r := range results {
			if r.WindowH == windowH {
				w("%s %d/%d", compactFloat(r.HalfLifeH), foldWins(results, r, splits), len(splits))
			}
		}
	}

	w("")
	w("guardrails: panel rows / tradable panel rows / replay selections across the folds")
	w("window half_life topaz_ring wizard_boots veracs")
	for _, r := range results {
		w("%s %s %s %s %s", compactFloat(r.WindowH), compactFloat(r.HalfLifeH),
			formatGuardrail(r, "Topaz ring"), formatGuardrail(r, "Wizard boots"), formatGuardrail(r, "Verac's"))
	}
	return out.String(), nil
}

func guardrailName(name string) string {
	switch {
	case name == "Topaz ring":
		return "Topaz ring"
	case name == "Wizard boots":
		return "Wizard boots"
	case strings.HasPrefix(name, "Verac's"):
		return "Verac's"
	default:
		return ""
	}
}

func formatGuardrail(r recencyCellResult, name string) string {
	return fmt.Sprintf("%d/%d/%d", r.GuardrailRows[name], r.GuardrailTradable[name], r.GuardrailSelected[name])
}

// foldWins counts the folds where target has the highest realized
// gp/slot-hr among its window's cells; a fold where its rate is unavailable
// is not a win.
func foldWins(results []recencyCellResult, target recencyCellResult, splits []panel.Split) int {
	wins := 0
	for fi := range splits {
		best := math.Inf(-1)
		for _, r := range results {
			if rate := r.Folds[fi].Replay.Economics.RealizedGPPerSlotHour; r.WindowH == target.WindowH && rate != nil && *rate > best {
				best = *rate
			}
		}
		if rate := target.Folds[fi].Replay.Economics.RealizedGPPerSlotHour; rate != nil && *rate == best {
			wins++
		}
	}
	return wins
}

func findRecencyCell(results []recencyCellResult, windowH, halfLifeH float64) recencyCellResult {
	for _, r := range results {
		if r.WindowH == windowH && r.HalfLifeH == halfLifeH {
			return r
		}
	}
	panic("recency baseline cell missing")
}

func integerQuartiles(values []int) [3]int {
	if len(values) == 0 {
		return [3]int{}
	}
	v := append([]int(nil), values...)
	sort.Ints(v)
	return [3]int{v[len(v)/4], v[len(v)/2], v[(3*len(v))/4]}
}

func formatQuartiles(q [3]int) string { return fmt.Sprintf("%d/%d/%d", q[0], q[1], q[2]) }

func compactFloat(v float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", v), "0"), ".")
}

func formatPctDelta(value, baseline float64) string {
	if baseline == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%+.2f%%", 100*(value-baseline)/math.Abs(baseline))
}
