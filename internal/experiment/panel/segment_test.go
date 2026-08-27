package panel_test

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/experiment/panel"
)

type bucketStat struct {
	n              int
	pnl, sold, mrk float64
	slots          float64
	qty, bought    float64
}

func (b *bucketStat) add(s panel.Sample, slotH float64) {
	b.n++
	b.pnl += s.PnL
	b.sold += s.SoldPnL
	b.mrk += s.MarkPnL
	b.slots += slotH
	b.qty += float64(s.Qty())
	b.bought += float64(s.Bought)
}

// TestSegmentDiagnosis attributes the thin-liquidity segment's losses. It
// asks the only question that matters for what to fix next: is the money
// lost on flips that COMPLETED at a bad price, or on flips that never
// finished and got marked out?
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

	var out strings.Builder
	w := func(f string, a ...any) {
		line := fmt.Sprintf(f, a...)
		out.WriteString(line + "\n")
		t.Log(line)
	}
	w("thin-liquidity attribution — control arm, whole panel")
	w("medians: full_flow %.1f, margin %.4f  (%d ticks)", flowMed, marginMed, len(ticks))

	for _, seg := range segs {
		segTick := panel.FilterTicks(byTick, seg.keep)
		arm := panel.Simulate(segTick, ticks, panel.BaselineScore, cfg)

		// Re-walk the same selection to attribute it by outcome status.
		stats := map[string]*bucketStat{}
		var adverse []float64
		for ts, ids := range arm.Selected {
			chosen := map[int64]bool{}
			for _, id := range ids {
				chosen[id] = true
			}
			for _, s := range segTick[ts] {
				if !chosen[s.ItemID] {
					continue
				}
				st := panel.Status(s)
				if stats[st] == nil {
					stats[st] = &bucketStat{}
				}
				slotH := 0.0
				if s.YBuy {
					slotH = s.TBuyH
					if s.YSell && !math.IsNaN(s.HoldH) {
						slotH += s.HoldH
					} else {
						slotH += cfg.SellWindowHours
					}
				} else {
					slotH = cfg.HorizonHours
				}
				stats[st].add(s, slotH)
				if st == "buy_only" && s.Bought > 0 {
					adverse = append(adverse, s.MarkPnL/float64(s.Bought)/float64(s.Buy()))
				}
			}
		}

		w("")
		w("=== %s ===", seg.name)
		w("  overall  %d trades  P&L %14.0f  over %8.1f slot-h  => %10.1f gp/slot-hr",
			arm.Trades, arm.PnL, arm.SlotHours, arm.GPPerSlotH)
		w("  %-9s %7s %7s %16s %16s %16s", "status", "n", "share", "P&L", "of which sold", "of which marked")
		for _, st := range []string{"filled", "buy_only", "no_fill"} {
			b := stats[st]
			if b == nil {
				continue
			}
			w("  %-9s %7d %6.1f%% %16.0f %16.0f %16.0f",
				st, b.n, float64(b.n)/float64(arm.Trades)*100, b.pnl, b.sold, b.mrk)
		}
		if len(adverse) > 0 {
			sort.Float64s(adverse)
			w("  buy_only exit vs buy price: median %+.2f%%  p10 %+.2f%%  p90 %+.2f%%  (n=%d)",
				adverse[len(adverse)/2]*100, adverse[len(adverse)/10]*100,
				adverse[len(adverse)*9/10]*100, len(adverse))
		}
		if b := stats["filled"]; b != nil && b.qty > 0 {
			w("  filled rows: mean bought/qty %.3f", b.bought/b.qty)
		}
	}

	// The blocks above restrict the candidate POOL to one segment, which
	// answers "could you trade this segment alone?" — the question the
	// pre-registered criterion asked. It is not the same as "what does this
	// segment contribute in normal operation", where the ranker picks from
	// everything and mostly avoids the worst of both. That second question
	// is the operationally relevant one, so answer it explicitly rather
	// than letting the first stand in for it.
	full := panel.Simulate(byTick, ticks, panel.BaselineScore, cfg)
	contrib := map[string]*bucketStat{}
	statusIn := map[string]map[string]*bucketStat{}
	for ts, ids := range full.Selected {
		chosen := map[int64]bool{}
		for _, id := range ids {
			chosen[id] = true
		}
		for _, s := range byTick[ts] {
			if !chosen[s.ItemID] {
				continue
			}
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
			slotH := cfg.HorizonHours
			if s.YBuy {
				slotH = s.TBuyH + cfg.SellWindowHours
				if s.YSell && !math.IsNaN(s.HoldH) {
					slotH = s.TBuyH + s.HoldH
				}
			}
			contrib[name].add(s, slotH)
			st := panel.Status(s)
			if statusIn[name][st] == nil {
				statusIn[name][st] = &bucketStat{}
			}
			statusIn[name][st].add(s, slotH)
		}
	}
	w("")
	w("=== segment contribution under UNRESTRICTED selection ===")
	w("  (the ranker picks from every candidate; this is normal operation)")
	w("  %-26s %7s %7s %16s %12s", "segment", "n", "share", "P&L", "gp/slot-hr")
	names := make([]string, 0, len(contrib))
	for k := range contrib {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		b := contrib[name]
		gp := math.NaN()
		if b.slots > 0 {
			gp = b.pnl / b.slots
		}
		w("  %-26s %7d %6.1f%% %16.0f %12.1f", name, b.n, float64(b.n)/float64(full.Trades)*100, b.pnl, gp)
		for _, st := range []string{"filled", "buy_only", "no_fill"} {
			if sb := statusIn[name][st]; sb != nil {
				w("      %-8s %7d %16.0f", st, sb.n, sb.pnl)
			}
		}
	}

	if err := env.Write("segments.txt", out.String()); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote artefact to %s", env.OutDir)
}
