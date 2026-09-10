// Package markout tests one correction to the strategy's objective
// function: charging expected profit for the case where the buy fills and
// the sell then does not (plans/done/2026_08_25-markout-charge.md).
//
// EXPERIMENT-ONLY. Nothing in the shipped `flip` command imports it, and
// nothing here may be imported by internal/evaluate unless the experiment
// passes its pre-registered criteria.
//
// The defect it targets was an omitted term, not a bad estimate. When this
// experiment ran, evaluate.Quote.EProfit was net*qty*p_buy_lcb*p_sell_lcb:
// with probability (1 - p_sell_lcb) the flip is stuck and the expression
// contributed ZERO. SlotHours charged that branch for its time; nothing
// charged it for money. Over the measured panel that branch is 15.1% of
// trades and -9.26M gp, and the mark-out is one-sided -- median -2.33%
// against a p90 of exactly +0.00%, the signature of adverse selection
// rather than noise.
//
// The experiment passed and the FLAT charge shipped, as
// evaluate.StuckMarkoutFrac. So the control this arm is now measured
// against already carries a mark-out; what remains under test is whether a
// per-full_flow-quintile estimate beats that flat constant. Charge.Score
// states its arm as a delta against the shipped charge for exactly that
// reason -- see its comment.
package markout

import (
	"math"
	"sort"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/experiment/panel"
)

// MinStuckRows is the fewest buy_only training rows a per-quintile
// estimate needs before it is trusted. Below this the quintile falls back
// to the global training median, because a median over a handful of stuck
// rows is noise dressed as a parameter.
const MinStuckRows = 20

// NQuintiles is the number of full_flow bands arm B estimates separately.
const NQuintiles = 5

// Charge estimates the per-unit mark-out: the fraction of the buy price a
// stuck position is worth less than it cost.
//
// The value is always reported as a NEGATIVE fraction, so callers add it
// rather than remembering to subtract. Flat is the global median; ByFlow
// holds one value per full_flow quintile, and Edges its interior cut
// points.
type Charge struct {
	Flat   float64
	Edges  []float64
	ByFlow []float64
	// NStuck is how many training rows each quintile's estimate came from,
	// carried so a report can show which bands were actually measured and
	// which fell back.
	NStuck []int
}

// stuckFrac is one buy_only row's realized mark-out as a fraction of buy
// price. Returns false when the row is not a usable observation.
func stuckFrac(s panel.Sample) (float64, bool) {
	if panel.Status(s) != "buy_only" || s.Bought <= 0 || s.Buy() <= 0 {
		return 0, false
	}
	return s.MarkPnL / float64(s.Bought) / float64(s.Buy()), true
}

func medianOf(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	c := append([]float64(nil), xs...)
	sort.Float64s(c)
	m := len(c) / 2
	if len(c)%2 == 1 {
		return c[m]
	}
	return (c[m-1] + c[m]) / 2
}

// FitCharge estimates the mark-out from TRAINING rows only.
//
// Both the quintile edges and the per-quintile values come from the same
// training split; recomputing either later would leak the evaluation
// period's own distribution into the parameter that is supposed to be
// predicting it.
func FitCharge(train []panel.Sample) Charge {
	var flows []float64
	for _, s := range train {
		flows = append(flows, s.FullFlow())
	}
	sort.Float64s(flows)
	c := Charge{
		Edges:  make([]float64, 0, NQuintiles-1),
		ByFlow: make([]float64, NQuintiles),
		NStuck: make([]int, NQuintiles),
	}
	for k := 1; k < NQuintiles; k++ {
		if len(flows) == 0 {
			c.Edges = append(c.Edges, math.NaN())
			continue
		}
		i := k * len(flows) / NQuintiles
		if i >= len(flows) {
			i = len(flows) - 1
		}
		c.Edges = append(c.Edges, flows[i])
	}

	var all []float64
	buckets := make([][]float64, NQuintiles)
	for _, s := range train {
		f, ok := stuckFrac(s)
		if !ok {
			continue
		}
		all = append(all, f)
		q := c.quintile(s.FullFlow())
		buckets[q] = append(buckets[q], f)
	}
	c.Flat = medianOf(all)
	for q := range buckets {
		c.NStuck[q] = len(buckets[q])
		if len(buckets[q]) >= MinStuckRows {
			c.ByFlow[q] = medianOf(buckets[q])
		} else {
			c.ByFlow[q] = c.Flat
		}
	}
	return c
}

// quintile places a full_flow value in its training-derived band.
func (c Charge) quintile(flow float64) int {
	q := 0
	for q < len(c.Edges) && !math.IsNaN(c.Edges[q]) && flow >= c.Edges[q] {
		q++
	}
	if q >= NQuintiles {
		q = NQuintiles - 1
	}
	return q
}

// PerUnit is the mark-out charge for one candidate, in gp per unit
// (negative). byFlow selects arm B's per-quintile estimate over arm A's
// flat one.
func (c Charge) PerUnit(s panel.Sample, byFlow bool) float64 {
	frac := c.Flat
	if byFlow {
		frac = c.ByFlow[c.quintile(s.FullFlow())]
	}
	return frac * float64(s.Buy())
}

// Score is the candidate's gp/slot-hr with THIS arm's mark-out charged in
// place of the shipped one.
//
// It goes through panel.ScoreWithPerUnitDelta — the harness's single seam
// — rather than rebuilding the objective. The delta is the difference
// between the fraction this arm fitted and the constant the shipped Quote
// already charges, weighted by the share of the position that is actually
// stuck. When the two agree, the delta is zero and this arm IS the control,
// which is the property a re-implemented copy could never guarantee.
//
// The weight is (1 - p_sell_lcb), and since plans/done/2026_08_26-sell-leg-fill.md that
// means something narrower than it used to. The shipped Quote now charges
// TWO mark-out rates: StuckMarkoutFrac against a position whose sell price
// was never reached, and the cheaper PartialMarkoutFrac against inventory
// left over when it was reached and the depth ran out. This arm fits its
// fraction on rows that sold NOTHING (see FitCharge/stuck rows), so the
// population it speaks for is exactly the never-reached branch, and
// (1 - p_sell_lcb) is exactly that branch's weight. Widening the weight to
// the whole unsold quantity would apply a fully-stuck estimate to partial
// leftovers, which is the mistake the second rate exists to correct.
//
// Slot hours are NOT touched: the stuck branch already pays for its time
// there, and this experiment tests the missing MONEY, not a re-timing of
// the leg. (The re-timings are plans/done/2026_08_26-order-size-time.md phase 4 and
// plans/done/2026_08_26-sell-leg-fill.md phase 4.)
func (c Charge) Score(s panel.Sample, byFlow bool) float64 {
	delta := (1 - s.PSellLCB()) * (c.PerUnit(s, byFlow) - s.Quote.MarkPerUnit())
	return panel.ScoreWithPerUnitDelta(s.Quote, delta)
}

// Scorer returns the ranking function for one arm.
func (c Charge) Scorer(byFlow bool) func(panel.Sample) float64 {
	return func(s panel.Sample) float64 { return c.Score(s, byFlow) }
}

// Mechanism is the outcome-side evidence that the charge worked for the
// stated reason rather than by luck: a ranking change can improve
// gp/slot-hr by accident, but it cannot fake having demoted the trades it
// was designed to demote.
type Mechanism struct {
	Trades int
	// StuckShare is the fraction of selected trades that ended buy_only.
	StuckShare float64
	// MarkLoss is the total mark-to-market loss on selected trades (gp,
	// negative).
	MarkLoss float64
}

// Measure summarises an arm's selections on the mechanism axes.
func Measure(byTick map[int64][]panel.Sample, arm panel.ArmResult) Mechanism {
	var m Mechanism
	var stuck int
	for ts, ids := range arm.Selected {
		chosen := map[int64]bool{}
		for _, id := range ids {
			chosen[id] = true
		}
		for _, s := range byTick[ts] {
			if !chosen[s.ItemID] {
				continue
			}
			m.Trades++
			m.MarkLoss += s.MarkPnL
			if panel.Status(s) == "buy_only" {
				stuck++
			}
		}
	}
	if m.Trades > 0 {
		m.StuckShare = float64(stuck) / float64(m.Trades)
	}
	return m
}

// ThinExclusion is arm C: the blunt "don't trade thin, high-margin items"
// rule, kept as the falsification check. If the mark-out arms cannot beat
// it, the mark-out framing has earned nothing over a rule that was already
// tested and did not reliably help.
func ThinExclusion(byTick map[int64][]panel.Sample, flowMed, marginMed float64) map[int64][]panel.Sample {
	return panel.FilterTicks(byTick, func(s panel.Sample) bool {
		return !(s.FullFlow() < flowMed && panel.Margin(s) >= marginMed)
	})
}

// RankShiftByCharge reports the mean rank change from control to arm,
// split by the size of the charge a candidate received. The heaviest-charge
// band should move DOWN (negative), or the charge is not doing what it was
// built to do.
func RankShiftByCharge(byTick map[int64][]panel.Sample, ticks []panel.Tick, c Charge, byFlow bool, cfg *config.Config) []float64 {
	sums := make([]float64, NQuintiles)
	counts := make([]int, NQuintiles)
	for _, t := range ticks {
		rows := byTick[t.RunTS]
		if len(rows) == 0 {
			continue
		}
		base := append([]panel.Sample(nil), rows...)
		sort.SliceStable(base, func(i, j int) bool {
			return panel.BaselineScore(base[i]) > panel.BaselineScore(base[j])
		})
		arm := append([]panel.Sample(nil), rows...)
		sort.SliceStable(arm, func(i, j int) bool {
			return c.Score(arm[i], byFlow) > c.Score(arm[j], byFlow)
		})
		pos := make(map[int64]int, len(arm))
		for i, s := range arm {
			pos[s.ItemID] = i
		}
		for i, s := range base {
			q := c.quintile(s.FullFlow())
			// Positive means the arm moved it UP the ranking.
			sums[q] += float64(i - pos[s.ItemID])
			counts[q]++
		}
	}
	out := make([]float64, NQuintiles)
	for q := range out {
		if counts[q] > 0 {
			out[q] = sums[q] / float64(counts[q])
		} else {
			out[q] = math.NaN()
		}
	}
	return out
}
