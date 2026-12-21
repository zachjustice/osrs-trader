package evaluate

import (
	"math"

	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
)

// ItemMeta is the static identity of one tradeable item: its id, display
// name, buy limit (after Prefilter's DefaultBuyLimit substitution, if the
// mapping carried none), and members-only flag.
type ItemMeta struct {
	ID      int64
	Name    string
	Limit   int64
	Members bool
}

// Latest is one item's /latest snapshot. A nil *Latest at an Evaluate call
// site means "no snapshot was fetched at all" — the staleness check is
// SKIPPED. A non-nil *Latest with every field zero (LatestMissing()) means
// "a snapshot was fetched but this item is absent from it" — the staleness
// check FAILS, treating the item as infinitely stale. These two states
// must stay distinguishable; do not collapse them into a single "empty"
// representation.
type Latest struct {
	High   *int64
	Low    *int64
	HighTS *int64
	LowTS  *int64
}

// LatestMissing returns the "a /latest snapshot exists but this item is
// absent from it" state: every field nil, so the staleness check treats
// the item as infinitely stale and fails. Use this instead of a bare zero
// value at the call site, so the fragile sentinel has one named
// constructor and isn't confused with a nil *Latest (no snapshot fetched
// at all, which SKIPS staleness).
func LatestMissing() Latest {
	return Latest{}
}

// PlanSource records how a Quote's (Buy, Sell) integers were derived:
// PlanQuantile off QGrid's own diagonal quantile plans (buy_k paired with
// sell_k, what every Quote from Evaluate or the relative-touch experiment
// carries), or
// PlanSpread for anything candidatePlans' wide-grid cross product added
// (the wide-grid experiment only — see candidatePlans and the SpreadAlphas doc
// comment). It is its own field rather than folded into Q because the two
// provenances are not interchangeable: Q is a quantile of the trade-price
// distribution and a crossed plan simply has no such quantile — most
// PlanSpread plans have no single alpha either, since their buy and sell
// levels can come from different q's, different alphas, or one of each; see
// SpreadAlpha below.
type PlanSource int

const (
	// PlanQuantile is the default provenance: Buy/Sell came from cleanLevel
	// at the SAME QGrid quantile k (buy_k, sell_k), carried in Q.
	PlanQuantile PlanSource = iota
	// PlanSpread is the wide-grid provenance: Buy/Sell came from
	// candidatePlans' cross product of QGrid's and SpreadAlphas' union of
	// price levels — not necessarily from a single SpreadAlphas fraction.
	// SpreadAlpha carries that fraction only for the minority of PlanSpread
	// plans that happen to reproduce one of spreadPlans' own diagonal
	// pairs; it is left at zero for every other crossed pair, which is most
	// of them.
	PlanSpread
)

// Quote is one priced plan: a (Buy, Sell) integer pair and everything the
// fill model and scoring derive from it. Source records where the pair
// came from — see PlanSource.
type Quote struct {
	// Q is the QGrid quantile this Quote was priced at, meaningful only
	// when Source == PlanQuantile. It is left at its zero value (0.0, which
	// happens to coincide with QGrid's own smallest quantile never being
	// exactly 0) for a PlanSpread Quote — read SpreadAlpha instead.
	Q float64
	// Source is how Buy/Sell were derived — see PlanSource. Every Quote
	// Evaluate or the relative-touch experiment produces is PlanQuantile, the zero
	// value, so nothing that constructs a Quote without setting Source
	// changes behavior.
	Source PlanSource
	// SpreadAlpha is the SpreadAlphas fraction Buy/Sell were anchored at.
	// Meaningful ONLY for the minority of Source == PlanSpread Quotes whose
	// (Buy, Sell) pair happens to reproduce one of spreadPlans' own diagonal
	// (buy_k, sell_k) pairs — every other PlanSpread Quote came from
	// candidatePlans' cross product, whose Buy and Sell can come from
	// different q's, different alphas, or one of each, and so has no single
	// fraction to report; it is left at zero there too, indistinguishable
	// from the true zero-alpha case. Always zero and not meaningful on a
	// PlanQuantile Quote — Q is that Quote's provenance field instead.
	SpreadAlpha float64
	Buy         int
	Sell        int
	NetUnit     float64
	Qty         int
	PBuy        estimators.Estimate
	// BuyWaitH is the recency-median hours the buy offer waits before it
	// is touched, among the historical starts where it was touched at all
	// (estimators.TouchResult.WaitH). nil when no start ever touched. It
	// is what makes SlotHours() per-item rather than a constant.
	//
	// It is NOT the slot cost — FillH is. This times the first unit; the
	// slot is held until the last. See buyLegHours.
	BuyWaitH *float64
	RT       estimators.RoundTripResult
	// HorizonH and SellWindowH are the two operator DEADLINES this quote
	// was priced under: the buy window and the sell window. They are
	// carried on the Quote rather than looked up from a config at each
	// call site because SlotHours is computed from them — a Quote is a
	// self-contained priced plan, and a caller that had to supply the
	// windows again could supply different ones than the quote was priced
	// with.
	HorizonH    float64
	SellWindowH float64
	// Fill is the buy-side fill model this quote was priced with: the
	// distribution of units a single historical start would have acquired
	// at Buy over the buy window (estimators.FillCurve.Ladder()). Units()
	// reads it at Qty and CycleProfit reads it at a cycle's worth.
	//
	// The tool used to assume every unit it ordered was bought INSIDE THE
	// BUY WINDOW. That is often true and it is not always true, and it
	// gets less true as the order grows: past some size you are ordering
	// units the market will not supply inside the window, and those units
	// add nothing to profit while the slot keeps running.
	//
	// The qualifier matters, because most orders DO eventually fill.
	// Measured on the operator's own terminal buy orders (2026-08, n=468),
	// 65% filled completely — but only 52% filled completely inside a 1.5h
	// window, and the orders that did not fill were barely filled at all
	// (median 17% of the order). This models the window, not "ever".
	//
	// The old assumption is what made profit linear in Qty, and linear
	// profit over a Qty-independent slot cost is what left the tool with no
	// best order size to find — it could only ever answer "order more".
	//
	// It is the SHAPE and not a single expected quantity because the order
	// size is not fixed once the quote exists: CapQuoteToBudget scales Qty
	// to fit gold, and the min_profit gate asks about a different quantity
	// again. See estimators.FillLadder.
	Fill estimators.FillLadder
	// FillH is the recency-weighted median hours from placing the offer
	// until the WHOLE order is filled, censored at HorizonH, over the
	// starts that touched — estimators.FillCurve.At(Qty).FillH. nil when
	// no start touched.
	//
	// It replaces BuyWaitH in the slot cost. BuyWaitH times the FIRST
	// unit; this times the last. See buyLegHours.
	//
	// Unlike Fill it is fixed at the Qty the quote was priced at, so a
	// budget-capped copy carries the ORIGINAL, larger order's fill time. A
	// smaller order fills no slower, so that over-charges the slot — the
	// conservative direction, and the only one available without carrying
	// the whole start population on the quote. The live-rerank experiment
	// carries it (curves) and re-reads this at the capped size.
	FillH *float64
	// FillComplete is the recency-weighted fraction of touched starts
	// whose order finished inside the buy window. Audit only — `flip
	// explain` prints it so a large order's slot cost reads as "usually
	// finishes" or "usually does not" rather than as a bare number.
	FillComplete float64
	// FullFlow is the conservative (Q25) fillable units over the buy
	// window on the thinner side, BEFORE the queue-share/impact-free/
	// buy-limit caps that produce Qty. Read by the liquidity check and
	// shown in the shortlist's Flow column.
	FullFlow float64
	// SizesConsidered is how many candidate order sizes SizeQty priced
	// before settling on Qty. Audit only — `flip explain` prints it so
	// "why this size" has a visible answer, and so a search that
	// considered exactly one candidate is recognisable as a formula
	// wearing a search's clothes.
	SizesConsidered int
	// SellFill is the sell-side fill model, the twin of Fill: the
	// distribution of units ONE conditioning start would have shed at Sell
	// over the sell window (estimators.SellFillCurve.Ladder()).
	//
	// The tool used to pay net_unit on every bought unit whenever the ask
	// price was TOUCHED, however deep the position was. p_sell is a touch
	// probability; it says nothing about depth. Measured on the operator's
	// own terminal sell orders (2026-08, n=626): a sell order under a
	// thousand units that ends incomplete has sold NOTHING (median filled
	// fraction 0.00) — a price failure, which is what a touch probability
	// models correctly — while one of ten thousand units or more has sold
	// 43% of the position, a depth failure the model had no term for.
	//
	// It is the SHAPE and not one expectation for the reason Fill is: the
	// position size is not fixed once the quote exists.
	SellFill estimators.FillLadder
	// SellH is the recency-weighted median hours from the buy touch until
	// the WHOLE position is sold, censored at SellWindowH, over the
	// conditioning starts whose sell price was touched —
	// estimators.SellFillCurve.At(Units()).FillH. nil when none touched.
	//
	// It is MEASURED AND REPORTED, not charged. sellLegHours reads RT.HoldH
	// instead, and that method's doc comment carries the evidence for why —
	// the short version is that charging this lost gp/slot-hr in all three
	// validation windows, and that the harness's own realized sell leg is
	// nearly a constant and so cannot credit a position that clears faster.
	// Do not wire it into the slot cost without new evidence.
	SellH *float64
	// SellComplete is the recency-weighted fraction of touched conditioning
	// starts whose position cleared inside the sell window. Audit only.
	SellComplete float64
	// Joint is the paired-path execution model the joint-paths experiment
	// prices this quote by (estimators.JointPaths). nil on the control and
	// on every other experiment, and then nothing below reads it.
	//
	// When it is set, Units, SoldUnits, StuckUnits, EProfit, SlotHours,
	// CycleProfit and ProfitBranches answer from the paths at the quote's
	// Qty instead of from the marginal legs above, so the size search, the
	// check table, the ranking and CapQuoteToBudget all judge the one
	// objective. The marginal fields stay populated as an audit of the legs
	// the paths replace. See JointExecution.
	//
	// A Market Snapshot never carries it (production scores the control), so
	// the generation file leaves it out rather than changing its layout.
	Joint *estimators.JointPaths `snapshot:"-"`
	// curves is the live-rerank experiment's whole start population on both
	// legs, nil on the control and on every other experiment. With it a
	// capped copy re-reads FillH, FillComplete, SellH and SellComplete at its
	// own size (resized) instead of carrying the uncapped order's, so its
	// SlotHours and Score are those of the order it would actually place.
	//
	// It is unexported so that nothing outside this package can reach the
	// populations every copy shares, and so that a gob-encoded Quote (the
	// experiment panel's) leaves it out: a decoded Quote is the control's,
	// which is all the panel scores. A Market Snapshot never carries it.
	curves *fillCurves `snapshot:"-"`
}

// fillCurves are the two estimators curves quoteAt's size search read,
// which answer both legs' fill facts at any size without rebuilding either
// start population. Both are read-only once built, so copies of a Quote
// share them.
type fillCurves struct {
	buy  *estimators.FillCurve
	sell *estimators.SellFillCurve
}

// resized is q as an order of qty units. Units, the sold/stuck split and
// the joint paths already read Qty on demand; the four fill facts fixed at
// the priced size are re-read only when q carries curves, so on the control
// a capped copy keeps the uncapped order's fill time exactly as before.
//
// The sell facts are read at the units the new size is expected to acquire,
// as the size search reads them (chooseQty).
func (q Quote) resized(qty int) Quote {
	q.Qty = qty
	if q.curves == nil {
		return q
	}
	f := q.curves.buy.At(qty)
	q.FillH, q.FillComplete = f.FillH, f.Complete
	sf := q.curves.sell.At(int(math.Ceil(q.Units())))
	q.SellH, q.SellComplete = sf.FillH, sf.Complete
	return q
}

// SlotHours is the expected slot occupancy, one term per leg:
// p_buy_lcb*buy_wait + (1-p_buy_lcb)*horizon, then
// p_sell_lcb*hold + (1-p_sell_lcb)*sell_window — each leg charged its
// median completion time when it completes and its full window when it
// does not. See quoteAt for why the buy term is not a flat horizon/2, and
// for the deliberate asymmetry in the sell leg.
//
// It is a METHOD, not a stored field, and that is load-bearing rather than
// stylistic. CapQuoteToBudget scales Qty down on a COPY of a quote; a
// stored slot time would survive that scaling unrecomputed. That is
// harmless only while the time is independent of Qty, and it stops being
// harmless the moment the buy leg's time depends on how many units were
// ordered. Computing on demand from the stored inputs means a scaled copy
// cannot carry a stale answer.
//
// A missing median -> conservatively the whole window. With neither median
// present this reduces to HorizonH + SellWindowH exactly, whatever the
// probabilities are.
func (q Quote) SlotHours() float64 {
	if q.Joint != nil {
		return q.jointAt(q.Qty).SlotH
	}
	return q.buyLegHours() + q.sellLegHours()
}

// buyLegHours is the buy leg's share of SlotHours: the median time to fill
// the WHOLE order when the price is touched, the full horizon when it is
// not.
//
// It reads FillH, not BuyWaitH. BuyWaitH is the median time to the FIRST
// trade at your price; the slot stays busy until the LAST unit fills, and
// for an order sized against a whole window of flow those are different
// times by one to two orders of magnitude. Measured against the operator's
// own filled orders over 2026-08, the first-touch charge understated the
// realized buy-leg occupancy by 1.6x overall and by 3.0x for orders of ten
// thousand units or more.
//
// FillH is already censored at the buy window by the estimator, so an
// order that does not finish is charged the whole horizon on BOTH branches
// of this expression — which is correct: the operator's deadline frees the
// slot either way.
//
// BuyWaitH stays on the Quote and stays in `flip explain`. It is still the
// right answer to "when does the first unit trade", which is what tells
// you whether a price is competitive at all; it is simply not the slot
// cost.
func (q Quote) buyLegHours() float64 {
	p := q.PBuy.LCB()
	eff := q.HorizonH
	if q.FillH != nil {
		eff = *q.FillH
	}
	return p*eff + (1-p)*q.HorizonH
}

// sellLegHours is the sell leg's share of SlotHours: the median hold when
// the round trip completes, the full sell window when it does not.
//
// It reads RT.HoldH — the median gap to the FIRST trade at your ask — and
// NOT SellH, the median time to sell the whole position. That is a
// deliberate decision against the obvious symmetry with buyLegHours. Read
// the reason before "fixing" it.
//
// The defect is real. Measured on the operator's own terminal sell orders
// over 2026-08, the first-touch charge understates the sell leg by 1.5x at
// ten thousand units and above. SellH is computed, carried on the Quote and
// printed by `flip explain`, so the measurement is available and auditable.
//
// It did not ship because it lost, consistently, and the experiment that
// says so is the same harness the buy-leg change was validated on: charging
// it cost 827, 707 and 854 gp/slot-hr less than the control across three
// disjoint windows when applied alone, and 1,436 / 1,280 / 2,467 less when
// applied together with the per-unit sold/stuck split in value(). The two
// charges compound: each one on its own is about neutral, and both together
// give up far more order size than the extra accuracy is worth.
//
// The harness may also be unable to see the benefit. Its realized sell leg
// charges the full sell window unless the position sold COMPLETELY, and the
// realized sell fraction averages 0.48, so its sell-leg cost is very nearly
// a constant — a strategy that clears its position faster earns almost no
// credit for it there. That is a limitation of the ruler, not evidence the
// charge is wrong, which is why SellH is kept rather than deleted.
//
// The joint-paths experiment is where that question is reopened: a quote
// carrying Joint never reads this method (see SlotHours).
func (q Quote) sellLegHours() float64 {
	p := q.RT.Est.LCB()
	eff := q.SellWindowH
	if q.RT.HoldH != nil {
		eff = *q.RT.HoldH
	}
	return p*eff + (1-p)*q.SellWindowH
}

// markPerUnit is the mark-out charged, in gp per unit, against the branch
// where the buy fills and the sell price is NEVER reached — StuckMarkoutFrac
// of the buy price, and so negative. Leftover inventory in the branch where
// the price WAS reached is charged PartialMarkoutFrac instead; see value. It exists so EProfit and CycleProfit can never
// drift apart on what a stuck position costs: the min_profit gate must
// judge the same charged profit the ranking then spends, or a leg would be
// charged at one price and paid at another (see quoteAt's doc comment on
// that defect for the probabilities).
func (q Quote) markPerUnit() float64 {
	return StuckMarkoutFrac * float64(q.Buy)
}

// value is the expected gp a position of `units` bought units returns
// across both outcomes of the sell leg: the units it actually sheds pay
// net_unit, and everything left over marks out at markPerUnit. Both EProfit
// and CycleProfit are P(buy).LCB times this, differing only in which unit
// count they hand it.
//
// It takes a unit count rather than returning a per-unit constant because
// the split is NOT linear in the position size. It used to be: the model
// sold all of it with probability p_sell_lcb and none of it otherwise, so
// every unit carried the same expected value and a per-unit number was
// enough. p_sell is a TOUCH probability, though — it answers "does the ask
// price trade at all", not "does the market absorb thirty thousand units" —
// so a large position was paid in full the moment the price was reached.
//
// Now the sold count comes from the sell-side fill ladder and saturates
// with the position size, exactly as the buy side's Units() does. The
// change is a strict refinement: where the ladder absorbs the whole
// position (SellFill.Bought(u) == u) this reduces to the old expression
// term for term, which is what makes anything it moves attributable to
// depth alone. TestSellValueReducesToTheOldSplit pins that.
//
// The leftover is charged at PartialMarkoutFrac and not at
// StuckMarkoutFrac, because those are two different events with two
// measured prices. A position that never sold a unit failed on PRICE — the
// ask was never reached — and marks out at -2.24%. A position that sold
// some of itself and ran out of window failed on DEPTH, with the price
// right the whole time, and marks out at -1.27%. Charging the first rate
// against the second event over-penalises partial fills by about 2x, which
// is exactly what made this model size orders down too hard on its first
// pass.
//
// Neither branch scores at zero: a stuck position is a loss, not merely a
// missed opportunity.
func (q Quote) value(units float64) float64 {
	p := q.RT.Est.LCB()
	sold := q.SellFill.Bought(units)
	if sold > units {
		sold = units
	}
	// Reached: the ask traded, `sold` units left at net_unit, the leftover
	// marks out at the cheaper partial rate.
	reached := sold*q.NetUnit + (units-sold)*PartialMarkoutFrac*float64(q.Buy)
	// Never reached: nothing sold at all, the whole position marks out at
	// the fully-stuck rate the old model charged.
	never := units * q.markPerUnit()
	return p*reached + (1-p)*never
}

// soldUnits is the expected units a position of `units` sheds inside the
// sell window: P(the ask price is touched at all).LCB times the units the
// fill ladder says would clear once it is.
//
// The two factors are kept apart deliberately, mirroring the buy leg's
// P(buy).LCB * Units(). Touching and filling are different events with
// different evidence, and only the probability carries the Wilson
// anti-winner's-curse haircut — the quantity is a recency-weighted mean
// over a conservative capture rate and is not a proportion to bound.
//
// Known approximation, and it errs OPTIMISTIC. The ladder is evaluated at
// the MEAN units bought rather than averaged over the buy-fill
// distribution, and Bought is concave, so by Jensen this overstates
// expected sales. The exact form is a convolution of the two ladders
// (FillLadderPoints squared per call), which is affordable once and not
// once per candidate size per q-grid point per item inside the sizing
// search. Revisit only if the validation numbers demand it.
func (q Quote) soldUnits(units float64) float64 {
	return q.RT.Est.LCB() * q.SellFill.Bought(units)
}

// SoldUnits is the expected units the position sheds inside the sell
// window, at the quote's own size. Display only — `flip explain` prints it
// beside Units() so the sold/stuck split is visible rather than folded into
// e_profit. The scoring path calls value(), which cannot drift.
//
// Under the joint-paths model it is the paths' expected sold units.
func (q Quote) SoldUnits() float64 {
	if q.Joint != nil {
		return q.jointAt(q.Qty).Sold
	}
	return q.soldUnits(q.Units())
}

// StuckUnits is the expected units left unsold when the sell window closes,
// at the quote's own size — the count markPerUnit is charged against.
// Exported for the experiment harness's one objective seam
// (panel.ScoreWithPerUnitDelta), which needs to weight a per-unit charge by
// how much of the position it applies to. Nothing in the scoring path
// should call it; value() is the shared helper that cannot drift.
func (q Quote) StuckUnits() float64 {
	if q.Joint != nil {
		return q.jointAt(q.Qty).Held
	}
	u := q.Units()
	return u - q.soldUnits(u)
}

// EProfit is the LCB-based expected profit: qty * P(buy).LCB * [
// P(sell|buy).LCB * net_unit + (1-P(sell|buy).LCB) * mark_per_unit ].
//
// It CAN be negative — a thin-margin item with weak sell evidence is a
// losing trade, and now scores as one. Score() and the min_profit gate
// only ever compare this value, so nothing depends on its sign.
//
// SlotHours() is deliberately NOT adjusted alongside this: the stuck
// branch already pays for its time there (it burns the full sell window),
// and the mark-out adds the money that branch was missing, not a re-timing
// of the leg.
//
// It is NOT linear in Qty and has not been since the fill model landed:
// Units() saturates, and now the sold/stuck split inside value() saturates
// again on the sell side. Allocate and CapQuoteToBudget therefore RE-DERIVE
// a capped quote's score rather than scaling it — see CapQuoteToBudget.
//
// Under the joint-paths model it is JointExecution.ProfitLower instead: the
// uncertainty is taken on the joint economics, not on the two legs'
// probabilities.
func (q Quote) EProfit() float64 {
	if q.Joint != nil {
		return q.jointAt(q.Qty).ProfitLower
	}
	return q.PBuy.LCB() * q.value(q.Units())
}

// Units is the unit count EProfit is computed over: the units the order is
// expected to ACQUIRE, given that the buy price is touched at all — i.e.
// EBought, not Qty.
//
// It is bounded above by Qty and saturates as Qty grows past what the
// market supplies. That saturation is load-bearing: paired with a slot
// cost that RISES with order size (see SlotHours), it is what stops
// Score(Qty) climbing forever, and so what gives SizeQty something to
// search for. A linear numerator over a flat denominator only ever says
// "order more".
//
// The sell side saturates too, inside value(), and that is the sharper of
// the two — see SizeSearchMinGain for the measured shapes.
//
// Guard: a quote built without a fill estimate (EBought == 0 at a positive
// Qty) scores zero rather than falling back to Qty. "No evidence about
// what fills" must not read as "everything fills"; that is the direction
// that costs money.
//
// Under the joint-paths model it is the paths' expected units bought, which
// counts a path that bought nothing as zero rather than conditioning on a
// touch.
func (q Quote) Units() float64 {
	if q.Joint != nil {
		return q.jointAt(q.Qty).Bought
	}
	return q.Fill.Bought(float64(q.Qty))
}

// ProfitBranches splits EProfit into its two branches for auditing: the
// completed round trip (buy fills, sell fills, pays net_unit) and the
// stuck position (buy fills, sell does not, marks out at markPerUnit and
// so is <= 0). They sum to EProfit exactly — `flip explain` prints both so
// the charge stays visible rather than folded into one number.
//
// Under the joint-paths model completed is the expected sold profit and
// stuck the rest of EProfit: the Holding valuation plus the uncertainty
// haircut, which JointExecution reports apart.
func (q Quote) ProfitBranches() (completed, stuck float64) {
	if q.Joint != nil {
		je := q.jointAt(q.Qty)
		return je.SoldProfit, je.ProfitLower - je.SoldProfit
	}
	completed = q.PBuy.LCB() * q.soldUnits(q.Units()) * q.NetUnit
	// Derived by subtraction rather than rebuilt, so the two cannot fail to
	// sum to EProfit as value()'s branches change. They have already gained
	// one split (the leftover in the reached branch is charged a different
	// rate from a position that never sold at all) and a hand-rebuilt
	// expression here would have kept compiling through it.
	return completed, q.EProfit() - completed
}

// MarkPerUnit is markPerUnit, exported for display only: the rate charged
// when the sell price is NEVER reached. Nothing in the scoring path should
// call it — EProfit and CycleProfit share the unexported value() helper
// precisely so they cannot disagree.
func (q Quote) MarkPerUnit() float64 { return q.markPerUnit() }

// PartialMarkPerUnit is the other rate, also display only: the gp per unit
// charged against inventory left over when the sell price WAS reached and
// the market absorbed only part of the position. Cheaper than MarkPerUnit,
// because the price was right and only the depth ran out — see value.
func (q Quote) PartialMarkPerUnit() float64 { return PartialMarkoutFrac * float64(q.Buy) }

// CycleProfit is the LCB-based expected profit for one full buy-limit
// cycle: the units a cycle-sized order would ACQUIRE, times P(buy).LCB,
// times the same per-unit value EProfit uses (completed branch plus
// charged stuck branch). Used by the min_profit gate instead of EProfit,
// which scales with the sized Qty — a single, often-thin shard of one
// cycle, not the full cycle the gate should judge.
//
// min(limit, FullFlow) is the order size, unchanged: limit and FullFlow
// are both counts of units for one 4-hour cycle, so taking their min is
// unit-consistent. What changed is that the order is then run through the
// same fill model EProfit is charged by, instead of being paid in full.
// The gate and the ranking now saturate together, so an item cannot fail
// the gate on units it would never acquire and then be ranked as though it
// acquired them.
//
// limit is taken at call time — Allocate passes the operator's REMAINING
// buy-limit capacity, not the item's static limit — so the answer stays
// responsive to it. That is why the quote carries the fill ladder rather
// than one precomputed expectation.
//
// Three tightenings have landed on this gate. The stuck branch is charged,
// so items that cleared MinProfitPerSlot only on a weak sell leg no longer
// do; the unit count is now a captured quantity rather than a flow, so
// items whose cycle capacity was never really available no longer clear it
// either; and the cycle is now paid only for the units the sell side is
// expected to absorb, so an item whose buy side can supply a whole cycle
// into a market that cannot take it back no longer clears it on the
// strength of the buy side alone.
//
// Under the joint-paths model the cycle-sized order, in whole units, is
// walked along the paths and judged by the same ProfitLower EProfit is.
func (q Quote) CycleProfit(limit int64) float64 {
	cycleQty := math.Min(float64(limit), q.FullFlow)
	if q.Joint != nil {
		return q.jointAt(int(cycleQty)).ProfitLower
	}
	return q.PBuy.LCB() * q.value(q.Fill.Bought(cycleQty))
}

// Score is gp per slot-hour — the ranking objective.
//
// Under the joint-paths model it is ProfitLower over the mean physical Slot
// time of the same paths, taken from one walk of them.
func (q Quote) Score() float64 {
	if q.Joint != nil {
		if je := q.jointAt(q.Qty); je.SlotH > 0 {
			return je.ProfitLower / je.SlotH
		}
		return 0.0
	}
	if sh := q.SlotHours(); sh > 0 {
		return q.EProfit() / sh
	}
	return 0.0
}

// Check is one named, auditable decision in Evaluate's check table.
type Check struct {
	Name   string
	Passed bool
	Detail string
}

// Evaluation is ALL facts about one item, computed unconditionally, plus
// the full check audit.
type Evaluation struct {
	Item            ItemMeta
	HalfLifeH       *float64
	OUSource        string
	DriftPerHorizon *float64
	CoverageBid     float64
	CoverageAsk     float64
	Best            *Quote
	Checks          []Check
	// LatestHigh/LatestLow are the /latest snapshot's own high/low (the
	// wiki's "insta-buy"/"insta-sell" prices — the last actual trade seen,
	// not a fitted quantile), carried through unconditionally alongside
	// Best so callers can show it next to the modeled buy/sell suggestion
	// without a second /latest fetch. Both nil when latest was itself nil
	// or LatestMissing() (see the Latest doc comment).
	LatestHigh *int64
	LatestLow  *int64
	// Alternatives is the feasible-alternatives experiment's set of price/
	// size plans, Best among them; nil on every other arm. A Market
	// Snapshot never carries it.
	Alternatives *AlternativeSet `snapshot:"-"`
}

// Rejected returns the name of the FIRST failing check in check-table
// order, or nil if every check passed. "First" matters: an item can fail
// more than one check, and `flip explain`'s "rejected at X" names the
// first, not just any, failure.
func (e Evaluation) Rejected() *string {
	for _, c := range e.Checks {
		if !c.Passed {
			name := c.Name
			return &name
		}
	}
	return nil
}

// SellAdvice is holdings SELL advice from a scored market tier.
type SellAdvice struct {
	ID         int64
	Name       string
	Qty        int64
	AvgCost    float64
	Ask        int64
	NetUnit    float64
	PFillSell  float64
	Underwater bool
	NoData     bool
}

// Sizing is SizeQty's result: the chosen order size, the fill facts at
// that size, and the conservative FullFlow the market measurement gave.
//
// FullFlow is exposed so the liquidity check can gate on the market
// measurement directly rather than on the chosen Qty, and so the shortlist
// can display it.
type Sizing struct {
	Qty int
	// FillH and FillComplete are estimators.FillCurve.At(Qty)'s answers at
	// the CHOSEN size, carried out so quoteAt does not have to ask the
	// curve a second time and risk asking it about a different size than
	// the one the search settled on.
	FillH        *float64
	FillComplete float64
	// SellH and SellComplete are estimators.SellFillCurve.At()'s answers at
	// the units the CHOSEN size is expected to acquire — not at the size
	// itself. You can only sell what you bought, so the sell leg is priced
	// on Units(), and pricing it on Qty would charge the slot for clearing
	// inventory the buy window never delivered.
	SellH        *float64
	SellComplete float64
	// Considered is how many candidate sizes the search priced. Audit
	// only: `flip explain` prints it so "why this size" has a visible
	// answer — a search that considered one candidate is a formula
	// wearing a search's clothes.
	Considered int
	FullFlow   float64
}
