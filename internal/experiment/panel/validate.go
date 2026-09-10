package panel

import (
	"math"
	"math/rand"
	"sort"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
)

// Split is one fold's three time-ordered, embargoed tick ranges.
//
// The embargo is not decoration. Every label in this panel spans
// horizon + sell_window (2.5h) forward from its tick, while ticks
// themselves are 5 to 60 minutes apart. Without a gap, the last training
// ticks and the first evaluation ticks are labelled from overlapping
// buckets — the training set would literally contain the evaluation set's
// outcomes, and the experiment would report a fit to its own answer key.
type Split struct {
	Name        string
	Train       []Tick
	Tune        []Tick
	Eval        []Tick
	EvalStartTS int64
	EvalEndTS   int64
}

// MakeSplits builds expanding-origin folds. Each fold takes the first
// `extent` fraction of the panel and divides it 60/20/20 into train, tune
// and evaluation, dropping any tick within embargoS of a boundary.
//
// The extents are chosen so the evaluation windows are DISJOINT across
// folds — "holds across at least two independent time windows" is only a
// real check if the windows do not share ticks. With extents 0.6/0.8/1.0
// the evaluation windows are the [0.48,0.60), [0.64,0.80) and [0.80,1.00)
// fractions of the panel, which do not overlap. The last fold is the
// literal 60/20/20 split over all available data.
func MakeSplits(ticks []Tick, extents []float64, embargoS int64) []Split {
	var out []Split
	names := []string{"window-1", "window-2", "window-3", "window-4"}
	for i, ext := range extents {
		n := int(float64(len(ticks)) * ext)
		if n < 20 {
			continue
		}
		sub := ticks[:n]
		trainEnd := int(float64(n) * 0.6)
		tuneEnd := int(float64(n) * 0.8)

		train := sub[:trainEnd]
		tune := embargoed(sub[trainEnd:tuneEnd], train, embargoS)
		eval := embargoed(sub[tuneEnd:], sub[:tuneEnd], embargoS)
		if len(train) == 0 || len(tune) == 0 || len(eval) == 0 {
			continue
		}
		name := "window"
		if i < len(names) {
			name = names[i]
		}
		out = append(out, Split{
			Name: name, Train: train, Tune: tune, Eval: eval,
			EvalStartTS: eval[0].RunTS, EvalEndTS: eval[len(eval)-1].RunTS,
		})
	}
	return out
}

// embargoed drops leading ticks of `next` that fall within embargoS of the
// last tick of `prev`.
func embargoed(next, prev []Tick, embargoS int64) []Tick {
	if len(prev) == 0 || len(next) == 0 {
		return next
	}
	cutoff := prev[len(prev)-1].RunTS + embargoS
	i := 0
	for i < len(next) && next[i].RunTS < cutoff {
		i++
	}
	return next[i:]
}

// realizedSlotHours is how long a selected candidate actually tied up a
// slot: the buy leg until the ORDER filled (or the whole horizon if it did
// not), then the sell leg until the POSITION sold (or the whole sell window
// if it did not). This is a measurement of what happened, not a prediction,
// so both arms are charged for their slots on identical terms.
//
// Each leg used to be charged at its FIRST trade — TBuyH on the buy side,
// HoldH on the sell side. That is not when the slot is freed; it is when
// the slot starts working. The gap is the whole subject of
// plans/done/2026_08_26-order-size-time.md (buy) and plans/done/2026_08_26-sell-leg-fill.md (sell).
// Charging it made this harness carry the very defect it was being used to
// measure, and in the direction that flatters the fix: an arm that traded
// MORE units would have been credited with the same slot time as one that
// traded fewer, so any change that sizes up would have looked better than
// it is.
//
// The labels do not carry a completion timestamp, so the correction is the
// coarse one the labels DO support: a leg that did not fully complete held
// its slot to the operator's deadline and is charged the whole window. That
// leaves the result a lower bound on realized occupancy, and the bounds and
// biases are enumerated on estimators.RealizedSlotHours rather than here.
//
// Both legs are corrected the same way and for the same reason, but they
// were corrected in DIFFERENT changes, and the ordering matters: a baseline
// measured on the half-corrected stick is not comparable to one measured on
// this. Every number in plans/done/2026_08_26-sell-leg-fill-log.md is on this version, and
// the pre-change baseline there was re-measured on it.
//
// The rule itself now lives in estimators.RealizedSlotHours, beside the
// SimulateFlip that produces the labels it reads, and this is a pass-through
// onto it. It moved because internal/backtest needed the same rule and had
// nothing at all: its replay charged a cycle for its buy window and no part
// of its sell window, so a longer sell window bought P&L at a price of zero
// (plans/done/2026_08_30-sweep-slot-accounting.md). Two harnesses answering "what does a
// slot-hour cost" differently makes their numbers incomparable, which
// defeats the purpose of measuring either, so the rule became shipped API
// rather than a second copy. Panel keeps only the mapping from its
// NaN-carrying Sample onto that rule; changing the arithmetic means changing
// it there, for every caller at once.
//
// A third copy still exists, in segment_test.go's per-status diagnosis, and
// it is the PRE-correction rule -- which is why its columns disagree with
// the arm totals printed beside them.
func realizedSlotHours(s Sample, horizonH, sellWindowH float64) float64 {
	return estimators.RealizedSlotHours(
		s.YBuy,
		!math.IsNaN(s.TBuyH) && !math.IsNaN(s.BuyFrac) && s.BuyFrac >= 1,
		s.TBuyH,
		s.YSell && !math.IsNaN(s.HoldH) && !math.IsNaN(s.SellFrac) && s.SellFrac >= 1,
		s.HoldH,
		horizonH, sellWindowH)
}

// ArmResult is one arm's outcome over one evaluation window.
type ArmResult struct {
	Trades     int
	Ticks      int
	PnL        float64
	SlotHours  float64
	GPPerSlotH float64
	MaxDD      float64
	// BuyFillRate/SellFillRate are realized rates over selected trades.
	BuyFillRate  float64
	SellFillRate float64
	// PartialBuyFrac is the mean filled fraction of the intended quantity
	// over trades whose buy touched at all; TimeToFillH is the median
	// hours to the buy touch over the same trades.
	PartialBuyFrac  float64
	PartialSellFrac float64
	TimeToFillH     float64
	// PerTickPnL is the realized P&L of each evaluation tick, in order.
	PerTickPnL []float64
	// Selected is the chosen (tick, item) pairs, for overlap analysis.
	Selected map[int64][]int64
	// PnLByItem supports the block bootstrap.
	PnLByItem   map[int64]float64
	SlotsByItem map[int64]float64
}

// scorer returns a candidate's ranking key for one arm.
type scorer func(Sample) float64

// simulate runs the joint per-tick deployment for one arm: rank the tick's
// candidates, then fill slots in rank order against a shared gold budget,
// skipping anything the remaining budget cannot cover.
//
// This mirrors backtest.replay's selection exactly (same slot cap, same
// budget rule, same skip-and-continue behaviour) so the arms are compared
// under the deployment the tool actually models, not a frictionless one.
func simulate(byTick map[int64][]Sample, ticks []Tick, rank scorer, nSlots int, gold int64, horizonH, sellWindowH float64) ArmResult {
	res := ArmResult{
		Selected:    map[int64][]int64{},
		PnLByItem:   map[int64]float64{},
		SlotsByItem: map[int64]float64{},
	}
	var buyFracs, sellFracs, fillTimes []float64
	var buys, sells int

	for _, t := range ticks {
		cands := byTick[t.RunTS]
		if len(cands) == 0 {
			continue
		}
		ranked := make([]Sample, len(cands))
		copy(ranked, cands)
		sort.SliceStable(ranked, func(i, j int) bool { return rank(ranked[i]) > rank(ranked[j]) })

		budget := gold
		tickPnL := 0.0
		picked := 0
		for _, s := range ranked {
			if picked >= nSlots {
				break
			}
			cost := int64(s.Buy()) * int64(s.Qty())
			if cost > budget {
				continue
			}
			picked++
			budget -= cost

			slotH := realizedSlotHours(s, horizonH, sellWindowH)
			tickPnL += s.PnL
			res.PnL += s.PnL
			res.SlotHours += slotH
			res.Trades++
			res.Selected[t.RunTS] = append(res.Selected[t.RunTS], s.ItemID)
			res.PnLByItem[s.ItemID] += s.PnL
			res.SlotsByItem[s.ItemID] += slotH

			if s.YBuy {
				buys++
				if !math.IsNaN(s.TBuyH) {
					fillTimes = append(fillTimes, s.TBuyH)
				}
				if !math.IsNaN(s.BuyFrac) {
					buyFracs = append(buyFracs, s.BuyFrac)
				}
				if !math.IsNaN(s.SellFrac) {
					sellFracs = append(sellFracs, s.SellFrac)
				}
				if s.YSell {
					sells++
				}
			}
		}
		res.Ticks++
		res.PerTickPnL = append(res.PerTickPnL, tickPnL)
	}

	if res.SlotHours > 0 {
		res.GPPerSlotH = res.PnL / res.SlotHours
	}
	if res.Trades > 0 {
		res.BuyFillRate = float64(buys) / float64(res.Trades)
	}
	if buys > 0 {
		res.SellFillRate = float64(sells) / float64(buys)
	}
	res.PartialBuyFrac = meanOf(buyFracs)
	res.PartialSellFrac = meanOf(sellFracs)
	res.TimeToFillH = medianOf(fillTimes)
	res.MaxDD = maxDrawdown(res.PerTickPnL)
	return res
}

func maxDrawdown(perTick []float64) float64 {
	var cum, peak, maxDD float64
	for i, p := range perTick {
		cum += p
		if i == 0 || cum > peak {
			peak = cum
		}
		if dd := peak - cum; dd > maxDD {
			maxDD = dd
		}
	}
	return maxDD
}

func meanOf(xs []float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	var s float64
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func medianOf(xs []float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	c := append([]float64(nil), xs...)
	sort.Float64s(c)
	m := len(c) / 2
	if len(c)%2 == 1 {
		return c[m]
	}
	return (c[m-1] + c[m]) / 2
}

// --- calibration ---------------------------------------------------------

// CalErr is a calibration report over one probability head.
type CalErr struct {
	// ECE is the expected calibration error over ten equal-width
	// probability deciles: the sample-weighted mean absolute gap between
	// predicted and realized frequency.
	ECE float64
	// Brier is the mean squared error of the probability itself. ECE can
	// be gamed by a model that is right on average within each bin while
	// carrying no information; Brier cannot, which is why the
	// pre-registered criterion requires both to move the right way.
	Brier float64
	N     int
	// Deciles carries the per-bin detail for reporting.
	Deciles []Decile
}

// Decile is one probability bin's predicted-vs-realized pair.
type Decile struct {
	Lo, Hi   float64
	N        int
	MeanPred float64
	MeanReal float64
}

// Calibrate bins (prediction, outcome) pairs into ten equal-width deciles.
func Calibrate(pred []float64, actual []float64) CalErr {
	const nBins = 10
	type acc struct {
		n                int
		sumPred, sumReal float64
	}
	bins := make([]acc, nBins)
	var brier float64
	n := 0
	for i := range pred {
		p := pred[i]
		if math.IsNaN(p) {
			continue
		}
		p = math.Max(0, math.Min(1, p))
		b := int(p * nBins)
		if b >= nBins {
			b = nBins - 1
		}
		bins[b].n++
		bins[b].sumPred += p
		bins[b].sumReal += actual[i]
		brier += (p - actual[i]) * (p - actual[i])
		n++
	}
	out := CalErr{N: n}
	if n == 0 {
		return out
	}
	out.Brier = brier / float64(n)
	for b, a := range bins {
		d := Decile{Lo: float64(b) / nBins, Hi: float64(b+1) / nBins, N: a.n}
		if a.n > 0 {
			d.MeanPred = a.sumPred / float64(a.n)
			d.MeanReal = a.sumReal / float64(a.n)
			out.ECE += float64(a.n) / float64(n) * math.Abs(d.MeanPred-d.MeanReal)
		}
		out.Deciles = append(out.Deciles, d)
	}
	return out
}

// --- bootstrap -----------------------------------------------------------

// BootstrapCI resamples ITEMS with replacement and recomputes the paired
// gp/slot-hr difference, returning the 5th and 95th percentiles.
//
// Resampling items rather than trades is the point: the same item is
// selected at hundreds of overlapping ticks, so trade-level resampling
// would treat one item's lucky week as hundreds of independent successes
// and report a confidence interval several times too narrow.
func BootstrapCI(exp, ctl ArmResult, iters int, seed int64) (lo, hi float64) {
	items := map[int64]struct{}{}
	for id := range exp.PnLByItem {
		items[id] = struct{}{}
	}
	for id := range ctl.PnLByItem {
		items[id] = struct{}{}
	}
	ids := make([]int64, 0, len(items))
	for id := range items {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if len(ids) == 0 {
		return math.NaN(), math.NaN()
	}

	rng := rand.New(rand.NewSource(seed))
	diffs := make([]float64, 0, iters)
	for it := 0; it < iters; it++ {
		var ep, es, cp, cs float64
		for range ids {
			id := ids[rng.Intn(len(ids))]
			ep += exp.PnLByItem[id]
			es += exp.SlotsByItem[id]
			cp += ctl.PnLByItem[id]
			cs += ctl.SlotsByItem[id]
		}
		if es <= 0 || cs <= 0 {
			continue
		}
		diffs = append(diffs, ep/es-cp/cs)
	}
	if len(diffs) == 0 {
		return math.NaN(), math.NaN()
	}
	sort.Float64s(diffs)
	return diffs[int(0.05*float64(len(diffs)))], diffs[int(0.95*float64(len(diffs)))]
}

// Overlap reports how much the two arms' selections agree: the mean
// per-tick fraction of the control's picks the experiment also picked, and
// the mean absolute change in rank among items both arms considered.
func Overlap(exp, ctl ArmResult) (meanOverlap float64, meanRankShift float64) {
	var ovs, shifts []float64
	for ts, ctlIDs := range ctl.Selected {
		expIDs := exp.Selected[ts]
		if len(ctlIDs) == 0 {
			continue
		}
		expRank := map[int64]int{}
		for i, id := range expIDs {
			expRank[id] = i
		}
		hit := 0
		for i, id := range ctlIDs {
			if r, ok := expRank[id]; ok {
				hit++
				shifts = append(shifts, math.Abs(float64(r-i)))
			}
		}
		ovs = append(ovs, float64(hit)/float64(len(ctlIDs)))
	}
	return meanOf(ovs), meanOf(shifts)
}

// Simulate is the exported entry point onto the per-tick deployment, taking
// the operator config rather than its pieces so both arms cannot
// accidentally be run under different slot or budget rules.
func Simulate(byTick map[int64][]Sample, ticks []Tick, rank func(Sample) float64, cfg *config.Config) ArmResult {
	return simulate(byTick, ticks, rank, cfg.NSlots, cfg.AvailableGold, cfg.HorizonHours, cfg.SellWindowHours)
}

// BaselineScore is the control's gp/slot-hr for a sample. It is the
// SHIPPED objective, by construction and not by resemblance: it calls
// evaluate.Quote.Score() on the carried quote and does nothing else.
//
// It used to be a hand-written copy of that expression. It drifted, and it
// could not have done anything else — evaluate changed, the loose fields
// the copy multiplied together still existed and still had the same names,
// and nothing failed. The control arm of every comparison run through this
// harness was then a strategy the tool no longer shipped.
// TestBaselineScoreIsShippedScore pins the two together.
func BaselineScore(s Sample) float64 {
	return s.Quote.Score()
}

// ScoreWithPerUnitDelta is the ONE seam for an arm whose formula the Quote
// itself cannot express: the shipped objective PLUS an explicit delta in
// gp per bought unit.
//
// The rule this enforces is that an arm perturbs the INPUTS, it does not
// re-implement the objective. An arm that wants different probabilities
// builds a Quote with different probabilities and calls Score() on it. An
// arm that wants a per-unit value the Quote has no field for — a different
// mark-out charge, say — states the difference here as a delta, so a
// change to the base objective is inherited rather than missed. What no
// arm gets is a free-hand copy of the arithmetic.
//
// delta is applied to the same expected unit count and the same P(buy)
// lower bound Quote.EProfit uses, over the same slot hours, so the sum is
// a gp/slot-hr on the control's own terms.
func ScoreWithPerUnitDelta(q evaluate.Quote, delta float64) float64 {
	sh := q.SlotHours()
	if sh <= 0 {
		return 0
	}
	return q.Score() + delta*q.Units()*q.PBuy.LCB()/sh
}
