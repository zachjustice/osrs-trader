package evaluate

import (
	"math"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
)

// markoutQuote is a Quote with a deliberately uncertain sell leg (n_eff
// small enough that the Wilson LCB is meaningfully below 1), so the stuck
// branch carries real weight instead of rounding away.
func markoutQuote() Quote {
	return Quote{
		Q: 0.30, Buy: 1000, Sell: 1100, NetUnit: 60, Qty: 50, FullFlow: 400,
		Fill:        abundantFill(),
		SellFill:    abundantFill(),
		PBuy:        estimators.Estimate{P: 0.9, NEff: 40},
		RT:          estimators.RoundTripResult{Est: estimators.Estimate{P: 0.8, NEff: 25}},
		HorizonH:    1,
		SellWindowH: 1,
	}
}

// oldEProfit is the pre-charge expression verbatim: the stuck branch
// scored at exactly zero. StuckMarkoutFrac = 0 must reproduce it, which is
// what makes "set the constant to 0" a real rollback.
func oldEProfit(q Quote) float64 {
	return q.NetUnit * float64(q.Qty) * q.PBuy.LCB() * q.RT.Est.LCB()
}

func oldCycleProfit(q Quote, limit int64) float64 {
	units := math.Min(float64(limit), q.FullFlow)
	return q.NetUnit * units * q.PBuy.LCB() * q.RT.Est.LCB()
}

// chargeAt recomputes EProfit/CycleProfit as if StuckMarkoutFrac were
// frac. StuckMarkoutFrac is a compile-time constant, so a test cannot vary
// it; this mirrors the expression instead, which is also what lets the
// zero case be asserted against oldEProfit.
func chargeAt(q Quote, frac float64) (eProfit float64, cycleProfit func(int64) float64) {
	pBuy := q.PBuy.LCB()
	pSell := q.RT.Est.LCB()
	perUnit := pSell*q.NetUnit + (1-pSell)*frac*float64(q.Buy)
	return float64(q.Qty) * pBuy * perUnit,
		func(limit int64) float64 {
			return math.Min(float64(limit), q.FullFlow) * pBuy * perUnit
		}
}

func TestMarkoutZeroReproducesOldEProfit(t *testing.T) {
	q := markoutQuote()
	gotE, gotCycle := chargeAt(q, 0)
	assertAlmostEqual(t, "EProfit at zero charge", gotE, oldEProfit(q), epsArith)
	assertAlmostEqual(t, "CycleProfit at zero charge", gotCycle(100), oldCycleProfit(q, 100), epsArith)
}

func TestMarkoutChargeReducesEProfit(t *testing.T) {
	q := markoutQuote()
	if StuckMarkoutFrac >= 0 {
		t.Fatalf("StuckMarkoutFrac = %v, want negative (a stuck position is a loss)", StuckMarkoutFrac)
	}
	if got, want := q.EProfit(), oldEProfit(q); got >= want {
		t.Errorf("EProfit: got %v, want strictly less than the uncharged %v", got, want)
	}
	if got, want := q.CycleProfit(100), oldCycleProfit(q, 100); got >= want {
		t.Errorf("CycleProfit: got %v, want strictly less than the uncharged %v", got, want)
	}
}

// A fully certain sell leg has no stuck branch to charge, so the charge
// must vanish -- this pins that the charge is weighted by (1-p_sell_lcb)
// and not applied unconditionally.
func TestMarkoutVanishesWhenSellIsCertain(t *testing.T) {
	q := markoutQuote()
	q.RT.Est = nearCertain
	_, stuck := q.ProfitBranches()
	if math.Abs(stuck) > 1e-3 {
		t.Errorf("stuck branch: got %v, want ~0 when p_sell_lcb ~ 1", stuck)
	}
	assertAlmostEqual(t, "EProfit with certain sell", q.EProfit(), oldEProfit(q), 1e-3)
}

// EProfit must stay exactly linear in Qty: Allocate/CapQuoteToBudget scale
// Qty down to a budget and assume Score scales proportionally (SlotHours
// is Qty-independent).
func TestMarkoutEProfitLinearInQty(t *testing.T) {
	q := markoutQuote()
	q.Qty = 1
	unit := q.EProfit()
	unitScore := q.Score()
	for _, n := range []int{1, 7, 50, 1000} {
		q.Qty = n
		assertAlmostEqual(t, "EProfit scaled by qty", q.EProfit(), unit*float64(n), epsArith)
		assertAlmostEqual(t, "Score scaled by qty", q.Score(), unitScore*float64(n), epsArith)
	}
}

// The min_profit gate must judge the same charged profit the ranking then
// spends: EProfit and CycleProfit differ ONLY in their unit count.
func TestMarkoutEProfitAndCycleProfitAgreeOnCharge(t *testing.T) {
	q := markoutQuote()
	// FullFlow 400 > limit 100, so CycleProfit prices 100 units.
	perUnitE := q.EProfit() / float64(q.Qty)
	perUnitC := q.CycleProfit(100) / 100.0
	assertAlmostEqual(t, "per-unit value", perUnitC, perUnitE, epsArith)

	wantMark := StuckMarkoutFrac * float64(q.Buy)
	assertAlmostEqual(t, "MarkPerUnit", q.MarkPerUnit(), wantMark, epsArith)
}

// ProfitBranches is what `flip explain` prints; it must add back up to
// EProfit exactly, with the stuck branch non-positive.
func TestMarkoutProfitBranchesSumToEProfit(t *testing.T) {
	q := markoutQuote()
	completed, stuck := q.ProfitBranches()
	if stuck > 0 {
		t.Errorf("stuck branch: got %v, want <= 0", stuck)
	}
	if completed <= 0 {
		t.Errorf("completed branch: got %v, want > 0", completed)
	}
	assertAlmostEqual(t, "branches sum", completed+stuck, q.EProfit(), epsArith)
}

// A thin-margin item whose sell leg is weak is a losing trade and must now
// score as one. EProfit could not be negative before this change; Score()
// and the min_profit gate only ever compare it, so the sign is safe.
func TestMarkoutEProfitCanGoNegative(t *testing.T) {
	q := markoutQuote()
	q.NetUnit = 1 // ~0.1% of the 1000 buy, far under the 2.45% mark-out
	if got := q.EProfit(); got >= 0 {
		t.Errorf("EProfit: got %v, want negative for a margin thinner than the mark-out", got)
	}
	if got := q.Score(); got >= 0 {
		t.Errorf("Score: got %v, want negative", got)
	}
}

// TestSellValueReducesToTheOldSplit pins the property that makes the
// sell-leg fill model attributable to DEPTH alone.
//
// The sold/stuck split used to be all-or-nothing at p_sell_lcb: the whole
// position sold, or none of it did. It is now per-unit, over a sell-side
// fill ladder that saturates. Where that ladder absorbs the whole position
// the two must agree term for term — so anything the change moves, it moves
// because the market could not take the position, and not because the
// arithmetic was reshaped.
func TestSellValueReducesToTheOldSplit(t *testing.T) {
	q := markoutQuote() // SellFill is abundantFill(): absorbs any position
	pSell := q.RT.Est.LCB()

	for _, units := range []float64{1, 7, 50, 400} {
		old := units * (pSell*q.NetUnit + (1-pSell)*q.MarkPerUnit())
		if got := q.value(units); math.Abs(got-old) > 1e-9 {
			t.Errorf("units %.0f: value %v != the old per-unit split %v", units, got, old)
		}
	}

	// And where it does NOT absorb the position, the new split must charge
	// MORE of it to the mark-out — that is the whole point.
	thin := q
	thin.SellFill = estimators.FillLadder{Captured: make([]float64, estimators.FillLadderPoints)}
	for i := range thin.SellFill.Captured {
		thin.SellFill.Captured[i] = 10 // the market takes 10 units, no more
	}
	if got, deep := thin.value(400), q.value(400); got >= deep {
		t.Errorf("a position the market cannot absorb valued %v, not below the abundant %v", got, deep)
	}
	if got := thin.StuckUnits(); got <= 0 {
		t.Errorf("StuckUnits = %v on a position the market cannot absorb", got)
	}
}
