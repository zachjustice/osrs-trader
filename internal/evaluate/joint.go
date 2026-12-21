package evaluate

import (
	"math"

	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
)

// JointExecution is the joint-paths experiment's answer for one order size:
// the expectations of one buy-then-sell flip over paired historical paths
// (estimators.JointPaths), each path's sell leg starting from what its own
// buy leg acquired and when it closed.
//
// Every figure is a recency-weighted mean over the same paths, and the
// ratio the Score takes is of two such means, never a mean of per-path
// ratios or a product of the legs' separate medians.
type JointExecution struct {
	// Bought, Sold and Held are the expected units acquired, sold, and left
	// over as a Holding when the sell window closes. Held is Bought-Sold.
	// None is conditional on a touch: a path that bought nothing counts as
	// zero units.
	Bought, Sold, Held float64
	// SoldProfit is the expected net_unit paid on sold units, the realized
	// part. HoldingValuation is the expected mark on the Holding relative to
	// its cost: PartialMarkoutFrac of the buy price per unit on a path whose
	// ask reached the sell price (a depth failure), StuckMarkoutFrac on one
	// where it never did (a price failure), so it is <= 0.
	SoldProfit, HoldingValuation float64
	// EconomicProfit is the valuation-inclusive expectation,
	// SoldProfit+HoldingValuation. ProfitSD is the recency-weighted standard
	// deviation of per-path economic profit, and ProfitLower is
	// EconomicProfit less estimators.WilsonZ standard errors over
	// Support.NEff paths: the sampling uncertainty of the joint economics,
	// at this size only. The size search picks the best of many sizes and
	// plans, so it is not a confidence bound on the searched Score.
	EconomicProfit, ProfitSD, ProfitLower float64
	// BuySlotH and SellSlotH are the mean hours each leg occupies a physical
	// Slot; SlotH is their sum. A path that bought nothing contributes its
	// buy leg alone: no sell offer was placed on it.
	BuySlotH, SellSlotH, SlotH float64
	// NoBuyShare is the weighted share of paths that acquired nothing.
	NoBuyShare float64
	// Support is the evidence the paths rest on.
	Support estimators.JointSupport
}

// jointExecution aggregates paths priced at buy with net_unit netUnit. With
// no paths, or no weight on them, every expectation is zero.
func jointExecution(paths []estimators.JointOutcome, support estimators.JointSupport, buy int, netUnit float64) JointExecution {
	out := JointExecution{Support: support}
	var wSum float64
	econ := make([]float64, len(paths))
	for i, p := range paths {
		w := p.Weight
		held := float64(p.Bought - p.Sold)
		mark := StuckMarkoutFrac * float64(buy)
		if p.SellTouched {
			mark = PartialMarkoutFrac * float64(buy)
		}
		sold := float64(p.Sold) * netUnit
		econ[i] = sold + held*mark

		wSum += w
		out.Bought += w * float64(p.Bought)
		out.Sold += w * float64(p.Sold)
		out.Held += w * held
		out.SoldProfit += w * sold
		out.HoldingValuation += w * held * mark
		out.BuySlotH += w * p.BuyH
		out.SellSlotH += w * p.SellH
		if p.Bought == 0 {
			out.NoBuyShare += w
		}
	}
	if wSum <= 0 {
		return JointExecution{Support: support}
	}
	for _, v := range []*float64{&out.Bought, &out.Sold, &out.Held, &out.SoldProfit,
		&out.HoldingValuation, &out.BuySlotH, &out.SellSlotH, &out.NoBuyShare} {
		*v /= wSum
	}
	out.SlotH = out.BuySlotH + out.SellSlotH
	out.EconomicProfit = out.SoldProfit + out.HoldingValuation

	var ss float64
	for i, p := range paths {
		d := econ[i] - out.EconomicProfit
		ss += p.Weight * d * d
	}
	out.ProfitSD = math.Sqrt(ss / wSum)
	// Fewer than one effective path is floored at one: a set whose paths all
	// overlap is still one observation of the flip, and dividing by less
	// would bound a mean more loosely than its own spread.
	out.ProfitLower = out.EconomicProfit - estimators.WilsonZ*out.ProfitSD/math.Sqrt(math.Max(support.NEff, 1))
	return out
}

// JointExecution is the joint-paths model's answer at the quote's own size,
// nil for a quote priced without it (the control and every other
// experiment).
func (q Quote) JointExecution() *JointExecution {
	if q.Joint == nil {
		return nil
	}
	je := q.jointAt(q.Qty)
	return &je
}

func (q Quote) jointAt(qty int) JointExecution {
	return jointExecution(q.Joint.Outcomes(qty), q.Joint.Support(), q.Buy, q.NetUnit)
}
