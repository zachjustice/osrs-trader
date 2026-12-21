package panel_test

import (
	"sort"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/experiment/panel"
)

type bucketStat struct {
	n              int
	pnl, sold, mrk float64
	qty, bought    float64
}

func (b *bucketStat) add(s panel.Sample) {
	b.n++
	b.pnl += s.PnL
	b.sold += s.SoldPnL
	b.mrk += s.MarkPnL
	b.qty += float64(s.Qty())
	b.bought += float64(s.Bought)
}

// TestSegmentDiagnosis attributes the thin-liquidity segment's labelled
// losses. It asks the only question that matters for what to fix next: is
// the money lost on candidates that COMPLETED at a bad price, or on ones that
// never finished and got marked out?
//
// It is a conditional item diagnostic: each candidate's own label at its own
// full quantity. A segment restricted to itself is a filter on the panel's
// candidates, which no evaluate.Experiment expresses, so it has no Portfolio
// economics and this driver reports none -- no gp/slot-hr, no drawdown.
func TestSegmentDiagnosis(t *testing.T) {
	env, cfg := setup(t)
	samples := mustLoad(t, env)

	byTick, ticks := panel.ByTick(samples)

	// Descriptive medians over the whole panel: this is an attribution of
	// what happened, not a fit, so there is no split to respect.
	var flows, margins []float64
	for _, rows := range byTick {
		for _, s := range rows {
			flows = append(flows, s.FullFlow())
			margins = append(margins, panel.Margin(s))
		}
	}
	sort.Float64s(flows)
	sort.Float64s(margins)
	flowMed, marginMed := flows[len(flows)/2], margins[len(margins)/2]

	segs := []struct {
		name string
		keep func(panel.Sample) bool
	}{
		{"high-volume / low-margin", func(s panel.Sample) bool {
			return s.FullFlow() >= flowMed && panel.Margin(s) < marginMed
		}},
		{"low-volume / high-margin", func(s panel.Sample) bool {
			return s.FullFlow() < flowMed && panel.Margin(s) >= marginMed
		}},
		{"all candidates", func(panel.Sample) bool { return true }},
	}

	r := panel.NewConditionalReport("thin-liquidity attribution — control quotes, whole panel")
	r.Line("medians: full_flow %.1f, margin %.4f  (%d ticks)", flowMed, marginMed, len(ticks))

	for _, seg := range segs {
		stats := map[string]*bucketStat{}
		var all bucketStat
		var adverse []float64
		for _, rows := range panel.FilterTicks(byTick, seg.keep) {
			for _, s := range rows {
				st := panel.Status(s)
				if stats[st] == nil {
					stats[st] = &bucketStat{}
				}
				stats[st].add(s)
				all.add(s)
				if st == "buy_only" && s.Bought > 0 {
					adverse = append(adverse, s.MarkPnL/float64(s.Bought)/float64(s.Buy()))
				}
			}
		}

		r.Line("")
		r.Line("=== %s ===", seg.name)
		r.Line("  %d candidates, labelled P&L %14.0f", all.n, all.pnl)
		r.Line("  %-9s %7s %7s %16s %16s %16s", "status", "n", "share", "P&L", "of which sold", "of which marked")
		for _, st := range []string{"filled", "buy_only", "no_fill"} {
			b := stats[st]
			if b == nil {
				continue
			}
			r.Line("  %-9s %7d %6.1f%% %16.0f %16.0f %16.0f",
				st, b.n, float64(b.n)/float64(all.n)*100, b.pnl, b.sold, b.mrk)
		}
		if len(adverse) > 0 {
			sort.Float64s(adverse)
			r.Line("  buy_only exit vs buy price: median %+.2f%%  p10 %+.2f%%  p90 %+.2f%%  (n=%d)",
				adverse[len(adverse)/2]*100, adverse[len(adverse)/10]*100,
				adverse[len(adverse)*9/10]*100, len(adverse))
		}
		if b := stats["filled"]; b != nil && b.qty > 0 {
			r.Line("  filled rows: mean bought/qty %.3f", b.bought/b.qty)
		}
	}

	// The blocks above restrict the candidate POOL to one segment. Under
	// normal operation the ranker picks from everything and mostly avoids
	// the worst of both, so this asks which segments the control's ranking
	// puts in each tick's top NSlots -- a ranking, not a deployment.
	contrib := map[string]*bucketStat{}
	statusIn := map[string]map[string]*bucketStat{}
	total := 0
	for _, rows := range panel.TopRanked(byTick, ticks, panel.BaselineScore, cfg.NSlots) {
		for _, s := range rows {
			total++
			name := "other"
			for _, seg := range segs[:2] {
				if seg.keep(s) {
					name = seg.name
				}
			}
			if contrib[name] == nil {
				contrib[name] = &bucketStat{}
				statusIn[name] = map[string]*bucketStat{}
			}
			contrib[name].add(s)
			st := panel.Status(s)
			if statusIn[name][st] == nil {
				statusIn[name][st] = &bucketStat{}
			}
			statusIn[name][st].add(s)
		}
	}
	r.Line("")
	r.Line("=== segment share of the control's top %d per tick ===", cfg.NSlots)
	r.Line("  %-26s %7s %7s %16s", "segment", "n", "share", "labelled P&L")
	names := make([]string, 0, len(contrib))
	for k := range contrib {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		b := contrib[name]
		r.Line("  %-26s %7d %6.1f%% %16.0f", name, b.n, float64(b.n)/float64(total)*100, b.pnl)
		for _, st := range []string{"filled", "buy_only", "no_fill"} {
			if sb := statusIn[name][st]; sb != nil {
				r.Line("      %-8s %7d %16.0f", st, sb.n, sb.pnl)
			}
		}
	}

	t.Log("\n" + r.String())
	if err := env.Write("segments.txt", r.String()); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote artefact to %s", env.OutDir)
}
