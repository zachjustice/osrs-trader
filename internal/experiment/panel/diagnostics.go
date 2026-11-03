package panel

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// Conditional item diagnostics.
//
// Everything here, Calibrate and the features are statements about
// candidates one at a time: the control's quote for one (tick, item) pair
// and the outcome SimulateFlip labels that quote with, at its own full
// quantity, with nothing else competing for its gold or its Slot. They are
// conditional on the quote, on the candidate having been journaled, and on
// it having been the only trade, so every output labels them that way. A
// sum of candidates' labelled P&L is not what a Portfolio earns; that comes
// from the replay (PortfolioComparison).

// ConditionalLabel heads every section of conditional item diagnostics.
const ConditionalLabel = "conditional item diagnostic: per candidate, given the control's quote and its own labelled outcome; not Portfolio economics"

// ConditionalReport is one output section of conditional item diagnostics:
// its title and ConditionalLabel, then its lines.
type ConditionalReport struct {
	b strings.Builder
}

// NewConditionalReport starts a section titled title.
func NewConditionalReport(title string) *ConditionalReport {
	r := &ConditionalReport{}
	r.Line("%s", title)
	r.Line("(%s)", ConditionalLabel)
	return r
}

// Line appends one formatted line.
func (r *ConditionalReport) Line(format string, args ...any) {
	fmt.Fprintf(&r.b, format+"\n", args...)
}

func (r *ConditionalReport) String() string { return r.b.String() }

// TopRanked is each tick's k highest-ranked candidates under rank, ties in
// input order. It spends no gold and holds no Slot: it is the population a
// conditional diagnostic reads, never a deployment.
func TopRanked(byTick map[int64][]Sample, ticks []Tick, rank func(Sample) float64, k int) map[int64][]Sample {
	out := make(map[int64][]Sample, len(ticks))
	for _, t := range ticks {
		ranked := append([]Sample(nil), byTick[t.RunTS]...)
		sort.SliceStable(ranked, func(i, j int) bool { return rank(ranked[i]) > rank(ranked[j]) })
		if len(ranked) > k {
			ranked = ranked[:k]
		}
		if len(ranked) > 0 {
			out[t.RunTS] = ranked
		}
	}
	return out
}

// RankAgreement compares two rankings' top candidates (TopRanked) tick by
// tick: the mean fraction of the control's that the arm also ranks there,
// and the mean absolute change in position of the items both do. The two may
// come from different panels, such as two cells of a sweep, since items are
// matched by tick and ID.
func RankAgreement(arm, ctl map[int64][]Sample) (overlap, shift float64) {
	var ovs, shifts []float64
	for ts, ctlTop := range ctl {
		armPos := map[int64]int{}
		for i, s := range arm[ts] {
			armPos[s.ItemID] = i
		}
		hit := 0
		for i, s := range ctlTop {
			if p, ok := armPos[s.ItemID]; ok {
				hit++
				shifts = append(shifts, math.Abs(float64(p-i)))
			}
		}
		ovs = append(ovs, float64(hit)/float64(len(ctlTop)))
	}
	return meanOf(ovs), meanOf(shifts)
}
