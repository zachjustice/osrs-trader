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

// EProfit is the LCB-based expected profit: net * qty * P(buy).LCB *
// P(sell|buy).LCB.
func (q Quote) EProfit() float64 {
	return q.NetUnit * float64(q.Qty) * q.PBuy.LCB() * q.RT.Est.LCB()
}

// CycleProfit is the LCB-based expected profit for one full buy-limit
// cycle: min(limit, FullFlow) * net_unit * P(buy).LCB * P(sell|buy).LCB.
// Used by the min_profit gate instead of EProfit, which scales with the
// queue-share-capped Qty — a single, often-thin shard of one cycle, not
// the full cycle the gate should judge. limit and FullFlow are both counts
// of units for one 4-hour cycle, so taking their min is unit-consistent.
func (q Quote) CycleProfit(limit int64) float64 {
	units := math.Min(float64(limit), q.FullFlow)
	return q.NetUnit * units * q.PBuy.LCB() * q.RT.Est.LCB()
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
