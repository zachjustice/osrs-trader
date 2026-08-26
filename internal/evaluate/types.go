package evaluate

import (
	"math"

	"github.com/zachjustice/osrs-trader/internal/estimators"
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

// Quote is one priced plan at one q on the grid.
type Quote struct {
	Q       float64
	Buy     int
	Sell    int
	NetUnit float64
	Qty     int
	PBuy    estimators.Estimate
	// BuyWaitH is the recency-median hours the buy offer waits before it
	// is touched, among the historical starts where it was touched at all
	// (estimators.TouchResult.WaitH). nil when no start ever touched. It
	// is what makes SlotHours per-item rather than a constant.
	BuyWaitH *float64
	RT       estimators.RoundTripResult
	// SlotHours is the expected slot occupancy, one term per leg:
	// p_buy_lcb*buy_wait + (1-p_buy_lcb)*horizon, then
	// p_sell_lcb*hold + (1-p_sell_lcb)*sell_window — each leg charged its
	// median completion time when it completes and its full window when it
	// does not. See quoteAt for why the buy term is not a flat horizon/2.
	SlotHours float64
	// FullFlow is the conservative (Q25) fillable units over the buy
	// window on the thinner side, BEFORE the queue-share/impact-free/
	// buy-limit caps that produce Qty. Read by the liquidity check and
	// shown in the shortlist's Flow column.
	FullFlow float64
}

// markPerUnit is the mark-out charged, in gp per unit, against the branch
// where the buy fills and the sell does not — StuckMarkoutFrac of the buy
// price, and so negative. It exists so EProfit and CycleProfit can never
// drift apart on what a stuck position costs: the min_profit gate must
// judge the same charged profit the ranking then spends, or a leg would be
// charged at one price and paid at another (see quoteAt's doc comment on
// that defect for the probabilities).
func (q Quote) markPerUnit() float64 {
	return StuckMarkoutFrac * float64(q.Buy)
}

// perUnitValue is the expected gp per bought unit across BOTH branches of
// the sell leg: p_sell_lcb of the time the round trip completes and pays
// net_unit; the rest of the time the position is stuck and marks out at
// markPerUnit. Both EProfit and CycleProfit are this value times a unit
// count times P(buy).LCB, differing only in which unit count they use.
//
// The stuck branch used to score at exactly zero, which priced a stuck
// position as merely a missed opportunity rather than the loss it is.
func (q Quote) perUnitValue() float64 {
	pSell := q.RT.Est.LCB()
	return pSell*q.NetUnit + (1-pSell)*q.markPerUnit()
}

// EProfit is the LCB-based expected profit: qty * P(buy).LCB * [
// P(sell|buy).LCB * net_unit + (1-P(sell|buy).LCB) * mark_per_unit ].
//
// It CAN be negative — a thin-margin item with weak sell evidence is a
// losing trade, and now scores as one. Score() and the min_profit gate
// only ever compare this value, so nothing depends on its sign.
//
// SlotHours is deliberately NOT adjusted alongside this: the stuck branch
// already pays for its time there (it burns the full sell window), and the
// mark-out adds the money that branch was missing, not a re-timing of the
// leg.
//
// Linearity, which Allocate/CapQuoteToBudget rely on when they scale Qty
// down to a budget: both branch terms carry the same float64(q.Qty)
// factor, so EProfit stays exactly linear in Qty, and SlotHours remains
// Qty-independent. Scaling Qty therefore still scales Score()
// proportionally.
func (q Quote) EProfit() float64 {
	return float64(q.Qty) * q.PBuy.LCB() * q.perUnitValue()
}

// ProfitBranches splits EProfit into its two branches for auditing: the
// completed round trip (buy fills, sell fills, pays net_unit) and the
// stuck position (buy fills, sell does not, marks out at markPerUnit and
// so is <= 0). They sum to EProfit exactly — `flip explain` prints both so
// the charge stays visible rather than folded into one number.
func (q Quote) ProfitBranches() (completed, stuck float64) {
	units := float64(q.Qty) * q.PBuy.LCB()
	pSell := q.RT.Est.LCB()
	return units * pSell * q.NetUnit, units * (1 - pSell) * q.markPerUnit()
}

// MarkPerUnit is markPerUnit, exported for display only. Nothing in the
// scoring path should call it — EProfit and CycleProfit share the
// unexported helper precisely so they cannot disagree.
func (q Quote) MarkPerUnit() float64 { return q.markPerUnit() }

// CycleProfit is the LCB-based expected profit for one full buy-limit
// cycle: min(limit, FullFlow) * P(buy).LCB * the same per-unit value
// EProfit uses (completed branch plus charged stuck branch). Used by the
// min_profit gate instead of EProfit, which scales with the queue-share-
// capped Qty — a single, often-thin shard of one cycle, not the full cycle
// the gate should judge. limit and FullFlow are both counts of units for
// one 4-hour cycle, so taking their min is unit-consistent.
//
// Because the stuck branch is now charged, this gate is strictly tighter
// than it was: items whose uncharged cycle profit cleared MinProfitPerSlot
// only on the strength of a weak sell leg no longer do.
func (q Quote) CycleProfit(limit int64) float64 {
	units := math.Min(float64(limit), q.FullFlow)
	return units * q.PBuy.LCB() * q.perUnitValue()
}

// Score is gp per slot-hour — the ranking objective.
func (q Quote) Score() float64 {
	if q.SlotHours > 0 {
		return q.EProfit() / q.SlotHours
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

// SellAdvice is holdings SELL advice for `flip run`.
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

// Sizing is SizeQty's result: the queue-share/limit-capped Qty plus the
// conservative FullFlow it was derived from. FullFlow is exposed so the
// liquidity check can gate on the market measurement directly (not on the
// capped Qty), and so the shortlist can display it.
type Sizing struct {
	Qty      int
	FullFlow float64
}
