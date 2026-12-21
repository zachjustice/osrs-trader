package panel

import (
	"math"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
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

// --- calibration ---------------------------------------------------------

// CalErr is a calibration report over one probability head: a conditional
// item diagnostic, scoring each candidate's own quote against its own label.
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
//
// It panics on a joint-paths Quote. A per-unit delta is defined on the
// marginal-leg objective: a joint Quote has no P(buy) factor to weight it
// by, its Units() is already unconditional on a buy touch, and its
// never-reached share is not 1 - p_sell_lcb.
func ScoreWithPerUnitDelta(q evaluate.Quote, delta float64) float64 {
	if q.Joint != nil {
		panic("panel: a per-unit delta is defined on the marginal-leg objective; a joint-paths quote has no P(buy) factor to weight it by")
	}
	sh := q.SlotHours()
	if sh <= 0 {
		return 0
	}
	return q.Score() + delta*q.Units()*q.PBuy.LCB()/sh
}
