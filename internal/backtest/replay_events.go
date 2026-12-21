package backtest

// Replay time as an EVENT QUEUE.
//
// The replay used to resolve each selected trade's entire future -- buy
// fill through sell fill -- inside the cycle that selected it, against a
// fresh cfg.AvailableGold and cfg.NSlots. Two cycles that overlap in time
// therefore each got the operator's whole account, so the replay could
// deploy more physical GE offers and more capital than the operator owns.
//
// What replaces it is one clock. Decision ticks (cycle starts) and offer
// events (fills, completions, deadlines) are merged chronologically and
// applied to a single Portfolio that persists for the whole replay. A tick
// is applied only after every event at or before it, so a cycle sees the
// resources it actually has; and an offer opened at that tick generates
// events strictly after it, so a scored candidate can never see resources
// its own future outcome changed.
//
// The resource rules are ADR-0010's causal replay policy, not a local
// invention:
//
//   - a trade buys, THEN sells, and holds exactly one physical slot for its
//     whole life;
//   - a buy offer holds that slot and its unspent order gold from placement
//     until it is collected after it ends (fills in full, or is cancelled);
//   - the trade's sell offer is placed when the buy is collected, for
//     exactly the units the buy acquired, in a slot the buy just released
//     -- never earlier, and never waiting for a slot, so a trade cannot
//     contend with itself; a buy that acquired nothing places no sell;
//   - the sell window therefore runs from that placement, which is why the
//     sell leg is walked separately (estimators.SimulateSellLeg) rather
//     than read off a single round-trip call that anchors it on the buy's
//     first touch;
//   - acquired inventory keeps its purchase cost committed until it sells;
//     what a sell leaves unsold becomes a Holding (holdings.go), and
//     whatever is still unresolved at the replay boundary is reported rather
//     than scored.
//
// WHEN an Offer is collected and cancelled is the revisit policy
// (revisit.go). Under zero-delay every action happens at the event that
// prompts it: a buy's close collects it and places its sell, a deadline
// cancels the Offer by itself, and a sell's proceeds are collected as each
// fill lands. Under manual revisits a revisit event performs them, in the
// order collect, cancel, place-sell: an Offer that completes keeps its slot,
// refund, units and proceeds until the next revisit; a deadline only
// requests cancellation, so the Offer keeps working until the first revisit
// at or after it cancels it, and its walk runs to that revisit; a cancelled
// Offer then waits for the following revisit's collection, its Departure.
//
// Every walk draws from one shared ledger of modelled public flow per item
// and side (estimators.SharedFlow): a bucket's allowance is ReplayFillRate
// times its traded volume, and Offers competing for one item, side and
// bucket cannot together be credited more than that. An Offer's walk is
// computed when it is placed, so priority is placement order: an Offer
// placed earlier draws first on every bucket of its window, and Offers
// placed at one instant draw in the order the replay places them -- at a
// decision in allocation order, at a revisit in selection order, and at a
// liquidation in lot order. Under the production eligibility policy
// (personal.go) the replay's own Offers never walk overlapping windows of
// one item, so today the ledger changes no replay's fills; it keeps that
// true of any commitment placed outside the policy.
//
// Selling a partial fill from a second slot, while the buy was still
// filling, was the policy until 2026-09. It disagreed with the shipped
// scoring model (which charges the buy leg the time to fill the WHOLE
// order) and it stranded units, because a trade's two offers ran on two
// independent clocks and the sell's could expire first.

import (
	"container/heap"
	"fmt"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
)

// Event priorities within one timestamp. Fills land before closes, so a buy
// that completes in a bucket is credited that bucket's units before its slot
// is released and its sell offer is placed for them -- the ordering the
// policy's "for exactly the units the buy acquired" depends on.
// A revisit lands after both, so it collects an Offer that ended in the
// bucket it is stamped at; a decision at the same instant runs after the
// revisit (drainThrough applies every event at or before the decision).
// A zero-delay liquidation lands last, so the Holdings it offers include
// those a sell closing at the same instant just left.
const (
	prioFill      = 0
	prioClose     = 1
	prioRevisit   = 2
	prioLiquidate = 3
)

// ord orders a trade's own buy fill before its own sell fill. Under the
// sequential policy it NEVER FIRES, and that is structural rather than a
// property of the current fixtures: ord is consulted only when ts, prio and
// seq all tie, seq ties only within one trade, and within one trade the buy
// fills all land at or before the buy's close while the sell fills all land
// strictly after it. Instrumenting Less() to count the cases where ord
// decides gives 0 across the whole package suite, both real-data parity
// fixtures included.
//
// It is kept as a determinism guard, not as live logic. eventQueue.Less must
// be a total order or two runs could apply a tied pair in different orders;
// if a future policy ever lets one trade hold overlapping legs again, this
// keeps that deterministic instead of arbitrary. Do not read it as evidence
// that the legs can overlap today -- they cannot.
const (
	ordBuyFill  = 0
	ordSellFill = 1
)

type evKind uint8

const (
	evBuyFill evKind = iota
	evSellFill
	evBuyClose
	evSellClose
	evRevisit
	evLiquidate
)

type replayEvent struct {
	ts    int64
	prio  int
	seq   int // owning trade's selection sequence
	ord   int
	kind  evKind
	trade *replayTrade
	// offer is the Offer that scheduled a fill or close; apply refuses the
	// event unless that Offer is still the trade's and still in its slot.
	offer OfferRef
	qty   int
}

// eventQueue orders by (ts, prio, seq, ord) -- fully determined by the
// selection order and the market data, with no map iteration anywhere in
// it, so two runs over the same inputs apply the same events in the same
// order.
type eventQueue []replayEvent

func (q eventQueue) Len() int { return len(q) }
func (q eventQueue) Less(i, j int) bool {
	if q[i].ts != q[j].ts {
		return q[i].ts < q[j].ts
	}
	if q[i].prio != q[j].prio {
		return q[i].prio < q[j].prio
	}
	if q[i].seq != q[j].seq {
		return q[i].seq < q[j].seq
	}
	return q[i].ord < q[j].ord
}
func (q eventQueue) Swap(i, j int)     { q[i], q[j] = q[j], q[i] }
func (q *eventQueue) Push(x any)       { *q = append(*q, x.(replayEvent)) }
func (q *eventQueue) Pop() any         { old := *q; n := len(old); v := old[n-1]; *q = old[:n-1]; return v }
func (q eventQueue) peek() replayEvent { return q[0] }

// replayTrade is one selected candidate followed from its decision tick to
// its terminal event. Selections stay attributed to cycleTS (the tick that
// chose it) while P&L is attributed to the timestamp the gold actually
// moved, which is the split the plan asks for.
type replayTrade struct {
	seq     int
	cycleTS int64
	item    *itemSeries
	quote   evaluate.Quote
	qty     int

	// Buy leg, all known at selection: the buy fill is a pure function of
	// market data and the order, so simulating it at open costs nothing and
	// changes nothing the decision could see.
	buyOffer    OfferRef
	buyDeadline int64
	// buyCancelAt is the manual revisit that cancels the buy if it has not
	// completed by then; zero under zero-delay or when no revisit before the
	// boundary reaches the deadline. sellCancelAt is the same for the sell.
	buyCancelAt int64
	buyFills    []estimators.BuyFill
	finalBought int
	buyTouched  bool
	bought      int // applied so far, by event

	netUnit int64 // taxed proceeds per unit at the quoted sell price

	// Sell leg, known only once the buy offer closes: the window it is
	// walked over starts there.
	sellPlaced   bool
	sellOffer    OfferRef
	sellPlacedTS int64
	sellDeadline int64
	sellTouched  bool
	sold         int

	sellCancelAt int64

	// buyClosed/sellClosed: the Offer has ended, at buyCloseTS/sellCloseTS,
	// completed in full or cancelled. buyDepartTS/sellDepartTS are its
	// collection and Departure, zero while it still holds its slot.
	buyClosed     bool
	buyCompleted  bool
	buyCloseTS    int64
	buyDepartTS   int64
	sellClosed    bool
	sellCompleted bool
	sellCloseTS   int64
	sellDepartTS  int64
	pnl           float64
	terminalTS    int64
	status        string
	// held and unresolved are the units of this trade's lot in Holdings and
	// still inside an Offer at the boundary, set by closeBoundary.
	held       int
	unresolved int

	// origin is set on a liquidation's sell, which has no buy leg: the trade
	// whose Holding it offers. Its fills are credited to that trade, whose
	// liqSold counts them.
	origin  *replayTrade
	liqSold int

	// Collection evidence for the windows the two walks consulted, measured
	// by finishEvidence on a DB replay only.
	buyWindow  WindowCoverage
	sellWindow *WindowCoverage
	evidence   OutcomeEvidence
}

// replayState is the whole clock: one portfolio, one queue, one set of
// running aggregates.
type replayState struct {
	cfg         *config.Config
	pf          *Portfolio
	q           eventQueue
	trades      []*replayTrade
	cycleStarts []int64
	cyclePnl    []float64
	boundaryTS  int64
	// causal is set on a DB replay (replayOnGrid's dbEvidence), which
	// drops the compatibility guards that skip a candidate with no rows
	// after its decision: whether an item traded later cannot decide whether
	// it was selected. collected is that replay's collection record, the
	// five-minute timestamps from the first decision through the boundary
	// that have any row (CoverageBasis).
	causal    bool
	collected map[int64]struct{}
	// revisits is the manual policy's schedule (nil under zero-delay), and
	// held the trades with an Offer in a slot, in selection order, which a
	// revisit walks.
	revisits    []int64
	held        []*replayTrade
	horizonS    int64
	sellWindowS int64
	horizonH    float64
	sellWindowH float64
	slotHours   float64
	maxWindowTS int64
	// mark values owned units at the boundary. liquidation is the schedule's
	// declared liquidation, nil when there is none; liquidations are the
	// sell Offers it placed, and liqRecords every lot it acted on.
	mark         HoldingMark
	liquidation  *LiquidationSchedule
	liquidations []*replayTrade
	liqRecords   []liquidationEntry
	// personal is the initial Personal context (personal.go), nil when the
	// state was built directly; flows is the shared modelled flow by item
	// and side.
	personal *PersonalContext
	flows    map[flowKey]estimators.SharedFlow
	// fillRate is the share of a bucket's flow the replay's Offers fill
	// from: estimators.ReplayFillRate unless the request stated another.
	fillRate float64
	// The running aggregates behind Economics (economics.go): the profit
	// sold so far; committed capital integrated through capitalTS; each
	// item's slot time; and the Offers closeBoundary found still in a slot,
	// with the hours it charged them.
	realized         float64
	capitalTS        int64
	capitalGPSeconds float64
	itemSlotSeconds  map[int64]float64
	undeparted       int
	undepartedHours  float64
}

// flowKey is one item's side of the market: the bid flow buys fill from,
// or the ask flow sells fill from.
type flowKey struct {
	itemID int64
	buy    bool
}

// flow is the shared ledger every walk on itemID's side draws from.
func (r *replayState) flow(itemID int64, buy bool) estimators.SharedFlow {
	k := flowKey{itemID, buy}
	f := r.flows[k]
	if f == nil {
		f = estimators.SharedFlow{}
		r.flows[k] = f
	}
	return f
}

func newReplayState(cfg *config.Config, grid decisionGrid) *replayState {
	horizonS := int64(cfg.HorizonHours * 3600)
	sellWindowS := int64(cfg.SellWindowHours * 3600)
	// The legacy boundary is the furthest bucket the OLD replay could ever
	// read: the last decision plus one buy window plus one sell window.
	// Keeping it there preserves --end-ts's contract exactly (no cycle's
	// outcome may consult data past it) and gives the unresolved-tail report
	// a fixed, stated edge instead of one that drifts with how late a
	// delayed sell happened to be placed. It still moves with the windows,
	// which is why a controlled clock states its cutoff instead.
	boundaryTS := gridBoundaryTS(grid, cfg)
	r := &replayState{
		cfg:         cfg,
		pf:          NewPortfolio(cfg.AvailableGold, cfg.NSlots),
		cycleStarts: grid.CycleStarts,
		cyclePnl:    make([]float64, len(grid.CycleStarts)),
		boundaryTS:  boundaryTS,
		revisits:    grid.revisits,
		horizonS:    horizonS,
		sellWindowS: sellWindowS,
		horizonH:    cfg.HorizonHours,
		sellWindowH: cfg.SellWindowHours,
		mark:        MarkBid,
		liquidation: grid.liquidation,
		flows:       map[flowKey]estimators.SharedFlow{},
		fillRate:    estimators.ReplayFillRate,

		itemSlotSeconds: map[int64]float64{},
	}
	if len(grid.CycleStarts) > 0 {
		r.capitalTS = grid.CycleStarts[0]
	}
	for _, ts := range r.revisits {
		r.push(replayEvent{ts: ts, prio: prioRevisit, seq: -1, kind: evRevisit})
	}
	// Under manual revisits the liquidation is the last action of its
	// revisit (revisit); under zero-delay it is its own event.
	if r.liquidation != nil && !r.manual() {
		r.push(replayEvent{ts: r.liquidation.AtTS, prio: prioLiquidate, seq: -1, kind: evLiquidate})
	}
	return r
}

func (r *replayState) manual() bool { return r.revisits != nil }

// offerWindow is the span an Offer placed at placedTS with this deadline is
// walked over, and the window length the walk is given. Under zero-delay
// the deadline ends it. Under manual revisits the Offer keeps working until
// the revisit that cancels it (cancelAt, zero if none), so it is walked
// through that revisit, or through the boundary; the window is then stated
// in whole buckets between the two grid points, so the walk can never reach
// past its end.
func (r *replayState) offerWindow(placedTS, deadlineTS int64, windowH float64) (end int64, walkH float64, cancelAt int64) {
	end = deadlineTS
	walkH = windowH
	if r.manual() {
		var ok bool
		if cancelAt, ok = r.cancelAt(deadlineTS); ok {
			end = cancelAt
		} else {
			end = r.boundaryTS
		}
		grid := func(ts int64) int64 { return ts - ts%bucketSeconds5m }
		walkH = float64(grid(end)-grid(placedTS)) / 3600.0
	}
	if end > r.boundaryTS {
		end = r.boundaryTS
	}
	return end, walkH, cancelAt
}

func (r *replayState) push(ev replayEvent) { heap.Push(&r.q, ev) }

// cycleIndex maps an event timestamp to the cycle whose P&L it belongs to:
// the last decision tick at or before it. Events after the final tick are
// attributed to that final cycle -- the tail of a replay is still the last
// cycle's consequence, and inventing a bucket past the grid would break the
// "one P&L entry per cycle" shape the drawdown series is built on.
func (r *replayState) cycleIndex(ts int64) int {
	i := sort.Search(len(r.cycleStarts), func(i int) bool { return r.cycleStarts[i] > ts })
	if i <= 0 {
		return 0
	}
	return i - 1
}

func (r *replayState) credit(tr *replayTrade, ts int64, pnl float64) {
	tr.pnl += pnl
	r.realized += pnl
	r.cyclePnl[r.cycleIndex(ts)] += pnl
}

// drainThrough applies every queued event at or before limit, in queue
// order. A buy close (zero-delay) or a revisit (manual) places a sell offer
// from inside apply(), which pushes that offer's events onto the same queue;
// they are all strictly after the placement (estimators.SimulateSellLeg
// walks (placedTS, placedTS+window]), so a push can never land before the event
// being applied and the walk stays monotonic in ts.
//
// This used to drain in whole timestamp GROUPS, because a sell offer that
// was waiting for a slot got its sweep at the end of each group. Sequential
// buy-then-sell removed the waiting list -- a sell is placed in the slot its
// own buy's collection frees -- so nothing happens per group any more, and
// the grouping is exactly a flat pop.
func (r *replayState) drainThrough(limit int64) error {
	for r.q.Len() > 0 && r.q.peek().ts <= limit {
		ev := heap.Pop(&r.q).(replayEvent)
		r.advance(ev.ts)
		if err := r.apply(ev); err != nil {
			return err
		}
		if err := r.check(ev.ts); err != nil {
			return err
		}
	}
	return nil
}

// check is the per-event assertion the plan requires: cash, free slots and
// inventory never go negative, no offer fills past its own order, and the
// account conserves its gold, units and slots (ConservationPoint). A
// failure here is a bug in this file, not a data outcome, so it aborts the
// replay with a plain error naming the timestamp.
func (r *replayState) check(ts int64) error {
	if err := r.pf.Check(); err != nil {
		return fmt.Errorf("backtest replay at ts %d: %w", ts, err)
	}
	for _, tr := range r.trades {
		if tr.bought < 0 || tr.sold < 0 {
			return fmt.Errorf("backtest replay at ts %d: item %d has negative quantities (bought %d sold %d)",
				ts, tr.item.Meta.ID, tr.bought, tr.sold)
		}
		if tr.sold > tr.bought {
			return fmt.Errorf("backtest replay at ts %d: item %d sold %d units it never bought",
				ts, tr.item.Meta.ID, tr.sold-tr.bought)
		}
	}
	for _, leg := range r.liquidations {
		if leg.sold < 0 || leg.sold > leg.qty {
			return fmt.Errorf("backtest replay at ts %d: item %d liquidation sold %d of %d units",
				ts, leg.item.Meta.ID, leg.sold, leg.qty)
		}
	}
	if err := r.conservation(ts, "").check(); err != nil {
		return fmt.Errorf("backtest replay at ts %d: %w", ts, err)
	}
	return nil
}

func (r *replayState) apply(ev replayEvent) error {
	tr := ev.trade
	if err := r.checkOwner(ev); err != nil {
		return err
	}
	switch ev.kind {
	case evRevisit:
		return r.revisit(ev.ts)
	case evLiquidate:
		return r.liquidate(ev.ts)
	case evBuyFill:
		if !r.pf.ApplyBuyFill(tr.buyOffer, ev.ts, ev.qty) {
			return fmt.Errorf("backtest replay at ts %d: buy fill on closed offer %+v (item %d)", ev.ts, tr.buyOffer, tr.item.Meta.ID)
		}
		// Records units and nothing else. Acquiring the first unit no longer
		// makes anything sellable: the sell offer waits for the buy to close.
		tr.bought += ev.qty
	case evSellFill:
		if !r.pf.ApplySellFill(tr.sellOffer, ev.ts, ev.qty) {
			return fmt.Errorf("backtest replay at ts %d: sell fill on closed offer %+v (item %d)", ev.ts, tr.sellOffer, tr.item.Meta.ID)
		}
		tr.sold += ev.qty
		if tr.origin != nil {
			tr.origin.liqSold += ev.qty
		}
		// A liquidation's quote is its own price over the lot's cost, so the
		// same arithmetic holds; its gain or loss is the lot's trade's.
		r.credit(tr.lot(), ev.ts, float64(ev.qty)*netUnitPnL(tr.item.Meta.ID, tr.quote.Buy, tr.quote.Sell))
		if !r.manual() {
			if _, _, _, ok := r.pf.CollectSell(tr.sellOffer); !ok {
				return fmt.Errorf("backtest replay at ts %d: collecting a sell that holds no slot (item %d)", ev.ts, tr.item.Meta.ID)
			}
		}
	case evBuyClose:
		if err := r.finishBuy(tr, ev.ts); err != nil {
			return err
		}
		if r.manual() {
			// A completed buy keeps its slot, and its units, until a revisit
			// collects it.
			return nil
		}
		if err := r.departBuy(tr, ev.ts); err != nil {
			return err
		}
		if tr.finalBought == 0 {
			return nil
		}
		// The slot this buy just released is free at this exact instant, so
		// the sell offer for everything the buy acquired goes into it now.
		return r.placeSell(tr, ev.ts)
	case evSellClose:
		if err := r.finishSell(tr, ev.ts); err != nil {
			return err
		}
		if !r.manual() {
			return r.collectSell(tr, ev.ts)
		}
	}
	return nil
}

// checkOwner refuses an Offer event whose Offer is not its trade's current
// leg on that side, before anything is modified. The Portfolio then refuses
// one whose Offer has left its slot, so a stale event can reach neither the
// trade nor an Offer that later reused the slot.
func (r *replayState) checkOwner(ev replayEvent) error {
	tr := ev.trade
	var own OfferRef
	switch ev.kind {
	case evBuyFill, evBuyClose:
		own = tr.buyOffer
	case evSellFill, evSellClose:
		if !tr.sellPlaced {
			return fmt.Errorf("backtest replay at ts %d: sell event for offer %+v before its sell was placed (item %d)", ev.ts, ev.offer, tr.item.Meta.ID)
		}
		own = tr.sellOffer
	default:
		return nil
	}
	if ev.offer != own {
		return fmt.Errorf("backtest replay at ts %d: event for offer %+v reached its trade's offer %+v (item %d)", ev.ts, ev.offer, own, tr.item.Meta.ID)
	}
	return nil
}

// revisit is one manual revisit: collect, then cancel, then place-sell, in
// selection order within each action, then a liquidation if one is declared
// at this revisit. A sell is placed only for a buy this revisit collected,
// into the slot that collection freed, so it can never find the GE full; an
// Offer this revisit cancels is collected at the next.
func (r *replayState) revisit(ts int64) error {
	var collected []*replayTrade
	for _, tr := range r.held {
		switch {
		case tr.sellPlaced:
			if err := r.collectSell(tr, ts); err != nil {
				return err
			}
		case tr.buyClosed:
			if err := r.departBuy(tr, ts); err != nil {
				return err
			}
			if tr.finalBought > 0 {
				collected = append(collected, tr)
			}
		}
	}
	for _, tr := range r.held {
		switch {
		case !tr.buyClosed && tr.buyCancelAt == ts:
			if err := r.finishBuy(tr, ts); err != nil {
				return err
			}
		case tr.sellPlaced && !tr.sellClosed && tr.sellCancelAt == ts:
			if err := r.finishSell(tr, ts); err != nil {
				return err
			}
		}
	}
	for _, tr := range collected {
		if err := r.placeSell(tr, ts); err != nil {
			return err
		}
	}
	if r.liquidation != nil && r.liquidation.AtTS == ts {
		if err := r.liquidate(ts); err != nil {
			return err
		}
	}
	kept := r.held[:0]
	for _, tr := range r.held {
		if tr.sellDepartTS == 0 && (tr.sellPlaced || tr.buyDepartTS == 0) {
			kept = append(kept, tr)
		}
	}
	r.held = kept
	return nil
}

// finishBuy ends the trade's buy at ts: completed when it filled its whole
// order, cancelled otherwise. A buy that acquired nothing ends its trade.
func (r *replayState) finishBuy(tr *replayTrade, ts int64) error {
	if !r.pf.FinishBuy(tr.buyOffer, ts) {
		return fmt.Errorf("backtest replay at ts %d: ending a buy that is not active (item %d)", ts, tr.item.Meta.ID)
	}
	tr.buyClosed, tr.buyCloseTS, tr.buyCompleted = true, ts, tr.bought == tr.qty
	if tr.finalBought == 0 {
		tr.terminalTS = ts
		tr.status = "no-fill"
	} else {
		tr.status = "unsold"
	}
	return nil
}

// departBuy collects the trade's ended buy at ts: the refund of any unspent
// gold reaches free cash, the slot clears, and the slot time is charged
// through this Departure.
func (r *replayState) departBuy(tr *replayTrade, ts int64) error {
	if _, _, ok := r.pf.CollectBuy(tr.buyOffer); !ok {
		return fmt.Errorf("backtest replay at ts %d: collecting a buy that has not ended (item %d)", ts, tr.item.Meta.ID)
	}
	tr.buyDepartTS = ts
	r.occupy(tr.item.Meta.ID, ts-tr.cycleTS)
	return nil
}

// finishSell ends the trade's sell at ts, completed or cancelled.
func (r *replayState) finishSell(tr *replayTrade, ts int64) error {
	if !r.pf.FinishSell(tr.sellOffer, ts) {
		return fmt.Errorf("backtest replay at ts %d: ending a sell that is not active (item %d)", ts, tr.item.Meta.ID)
	}
	tr.sellClosed, tr.sellCloseTS, tr.sellCompleted = true, ts, tr.sold == tr.finalBought
	tr.terminalTS = ts
	if tr.sellCompleted {
		tr.status = "sold"
	} else {
		tr.status = "unsold"
	}
	return nil
}

// collectSell collects the trade's sell at ts. An active sell only hands
// over its proceeds; an ended one also departs, and its unsold units become
// a Holding then, with their cost still committed and nothing credited.
func (r *replayState) collectSell(tr *replayTrade, ts int64) error {
	// The offer's own unsold count is the leftover, taken from the
	// portfolio rather than recomputed as bought-minus-sold: the offer was
	// placed for exactly the units the collected buy had acquired, so there
	// is one number here and it should have one source.
	_, leftover, departed, ok := r.pf.CollectSell(tr.sellOffer)
	if !ok {
		return fmt.Errorf("backtest replay at ts %d: collecting a sell that holds no slot (item %d)", ts, tr.item.Meta.ID)
	}
	if !departed {
		return nil
	}
	tr.sellDepartTS = ts
	r.occupy(tr.item.Meta.ID, ts-tr.sellPlacedTS)
	if leftover <= 0 {
		return nil
	}
	lot := tr.lot()
	if !r.pf.Hold(Holding{Lot: lot.seq, ItemID: tr.item.Meta.ID, Units: leftover, UnitCost: int64(tr.quote.Buy), SinceTS: ts}) {
		return fmt.Errorf("backtest replay at ts %d: holding %d units of lot %d, which is already held (item %d)", ts, leftover, lot.seq, tr.item.Meta.ID)
	}
	tr.status = "held"
	lot.status = "held"
	return nil
}

// placeSell opens the sell offer at ts -- the buy's collection, which under
// zero-delay is its close -- and walks its OWN window, (ts, ts+sell_window]
// (through its cancelling revisit under manual), against the trade's causal
// buy-fill ledger. When the buy completed in the same bucket it first
// touched, that is bucket-for-bucket the walk the canonical round trip would
// have run; when the buy took longer, the sell window moves with it, which
// is the policy. The causal-inventory rule inside walkSellLeg is trivially
// satisfied on this path (every buy fill predates the window), but it is
// still load-bearing for estimators.SimulateFlip's own overlapping call.
func (r *replayState) placeSell(tr *replayTrade, ts int64) error {
	return r.placeSellFor(tr, ts, r.sellWindowS)
}

// placeSellFor is placeSell with the Offer's window stated: the sell window
// for a trade's own sell, the declared window for a liquidation.
func (r *replayState) placeSellFor(tr *replayTrade, ts, windowS int64) error {
	end, walkH, cancelAt := r.offerWindow(ts, ts+windowS, float64(windowS)/3600.0)
	rows := sliceInclusive(tr.item.Buckets5m, ts, end)
	s := series.FromDB(rows, ts, end, bucketSeconds5m)
	out := estimators.SimulateSellLeg(s, tr.quote.Sell, float64(ts), walkH, tr.buyFills, r.fillRate,
		r.flow(tr.item.Meta.ID, false))

	// ts is the buy's collection, so the slot it held is free right now and
	// this cannot fail. The branch stays as an internal-error report: if a
	// future change ever placed a sell somewhere else, this is where it
	// surfaces.
	offer, ok := r.pf.OpenSell(tr.item.Meta.ID, tr.finalBought, int64(tr.quote.Sell), tr.unitTax(), ts, ts+windowS)
	if !ok {
		return fmt.Errorf("backtest replay at ts %d: no free slot for the sell offer of the buy that just closed (item %d)", ts, tr.item.Meta.ID)
	}
	tr.sellPlaced = true
	tr.sellOffer = offer.Ref()
	tr.sellPlacedTS = ts
	tr.sellDeadline = ts + windowS
	tr.sellCancelAt = cancelAt
	tr.status = "open-sell"
	tr.sellTouched = out.TouchTS != nil
	if len(rows) > 0 {
		if last := rows[len(rows)-1].Timestamp; last > r.maxWindowTS {
			r.maxWindowTS = last
		}
	}

	for _, f := range out.Fills {
		r.push(replayEvent{ts: f.Timestamp, prio: prioFill, seq: tr.seq, ord: ordSellFill,
			kind: evSellFill, trade: tr, offer: tr.sellOffer, qty: f.Quantity})
	}
	r.pushClose(tr, evSellClose, tr.sellOffer, tr.sellDeadline, out.CompleteTS)
	return nil
}

// pushClose schedules an Offer's end. Under zero-delay that is its
// completion or its deadline, whichever comes first. Under manual revisits
// only a completion is an event; a cancellation is a revisit's action.
func (r *replayState) pushClose(tr *replayTrade, kind evKind, offer OfferRef, deadlineTS int64, completeTS *int64) {
	if r.manual() {
		if completeTS != nil {
			r.push(replayEvent{ts: *completeTS, prio: prioClose, seq: tr.seq, kind: kind, trade: tr, offer: offer})
		}
		return
	}
	closeTS := deadlineTS
	if completeTS != nil && *completeTS < closeTS {
		closeTS = *completeTS
	}
	r.push(replayEvent{ts: closeTS, prio: prioClose, seq: tr.seq, kind: kind, trade: tr, offer: offer})
}

// openTrade turns one chosen quote into a live buy offer plus its whole
// event schedule. It is the only place the portfolio grows, and it runs
// strictly after the tick's scoring, so nothing it does is visible to the
// evaluation that selected it.
func (r *replayState) openTrade(t0 int64, it *itemSeries, q evaluate.Quote) error {
	qty := q.Qty
	if qty <= 0 {
		return nil
	}
	// The compatibility (API) replay's guard: a candidate with no observed
	// bucket anywhere in its own decision window is not deployed. That reads
	// past t0, so a DB replay opens the Offer regardless and lets its
	// outcome say what the window held.
	if !r.causal && len(sliceInclusive(it.Buckets5m, t0, t0+r.horizonS+r.sellWindowS)) == 0 {
		return nil
	}
	r.advance(t0)
	offer, ok := r.pf.OpenBuy(it.Meta.ID, qty, int64(q.Buy), t0, t0+r.horizonS)
	if !ok {
		// AllocatePersonal already priced this pick against exactly these
		// resources, so this is unreachable in practice; skipping rather
		// than failing keeps a future allocator change from turning a
		// resource shortfall into a hard error. It is checked before the
		// walk, so an Offer never placed draws no shared flow.
		return nil
	}
	end, walkH, cancelAt := r.offerWindow(t0, t0+r.horizonS, r.horizonH)
	rows := sliceInclusive(it.Buckets5m, t0, end)
	s := series.FromDB(rows, t0, end, bucketSeconds5m)
	out := estimators.SimulateBuyLeg(s, q.Buy, float64(t0), walkH, qty, r.fillRate,
		r.flow(it.Meta.ID, true))
	tax := taxes.GeTaxDefault(q.Sell, int(it.Meta.ID))
	tr := &replayTrade{
		seq: len(r.trades), cycleTS: t0, item: it, quote: q, qty: qty,
		buyOffer: offer.Ref(), buyDeadline: offer.DeadlineTS, buyCancelAt: cancelAt,
		buyFills: out.Fills, finalBought: out.Bought, buyTouched: out.TouchTS != nil,
		netUnit: int64(q.Sell - tax), status: "open-buy",
	}
	r.trades = append(r.trades, tr)
	if r.manual() {
		r.held = append(r.held, tr)
	}
	if len(rows) > 0 {
		if last := rows[len(rows)-1].Timestamp; last > r.maxWindowTS {
			r.maxWindowTS = last
		}
	}

	for _, f := range out.Fills {
		r.push(replayEvent{ts: f.Timestamp, prio: prioFill, seq: tr.seq, ord: ordBuyFill,
			kind: evBuyFill, trade: tr, offer: tr.buyOffer, qty: f.Quantity})
	}
	r.pushClose(tr, evBuyClose, tr.buyOffer, tr.buyDeadline, out.CompleteTS)
	return r.check(t0)
}

// closeBoundary charges every offer still holding a slot, active or awaiting
// collection, for the slot time it held up to the boundary, and lists every
// Offer and Holding still outstanding with its valuation
// (boundaryPositions). Nothing here scores an outcome: owned units keep
// their purchase cost committed, and a mark changes only Equity.
func (r *replayState) closeBoundary() *BoundaryState {
	r.advance(r.boundaryTS)
	charge := func(itemID, placedTS int64) {
		r.occupy(itemID, r.boundaryTS-placedTS)
		r.undeparted++
		r.undepartedHours += float64(r.boundaryTS-placedTS) / 3600.0
	}
	for _, b := range r.pf.OpenBuyOffers() {
		charge(b.ItemID, b.PlacedTS)
	}
	for _, s := range r.pf.OpenSellOffers() {
		charge(s.ItemID, s.PlacedTS)
	}
	bs := &BoundaryState{
		TS: r.boundaryTS, ReservedGP: r.pf.ReservedCash(), UncollectedGP: r.pf.UncollectedCash(),
		FreeCashGP: r.pf.FreeCash(),
	}
	r.boundaryPositions(bs)
	if len(bs.Offers) == 0 && len(bs.Holdings) == 0 && bs.UncollectedGP == 0 {
		return nil
	}
	return bs
}

// windowCoverage measures (from, to] against the collection record and the
// item's own rows. The walks read five-minute buckets strictly after the
// moment an offer opens, through its close or the boundary, so that is the
// window whose evidence an outcome rests on.
func (r *replayState) windowCoverage(it *itemSeries, from, to int64) WindowCoverage {
	w := WindowCoverage{FromTS: from, ToTS: to}
	for ts := from - from%bucketSeconds5m + bucketSeconds5m; ts <= to; ts += bucketSeconds5m {
		w.Expected++
		if _, ok := r.collected[ts]; ok {
			w.Collected++
		}
	}
	if to > from {
		w.ItemRows = len(sliceLoIncHiExc(it.Buckets5m, from+1, to+1))
	}
	switch {
	case w.Collected == w.Expected:
		w.Coverage = "complete"
	case w.Collected == 0:
		w.Coverage = "missing"
	default:
		w.Coverage = "partial"
	}
	return w
}

// finishEvidence labels every trade's outcome with the collection evidence
// behind it, once the clock has drained to the boundary. An
// Offer that bought nothing over a fully collected window is a no-fill; over
// a window with any uncollected timestamp it is unknown, because the replay
// cannot say the market was quiet where it has no record. Either way the
// trade stays in the report. It is a no-op on the compatibility replay,
// which has no collection record.
func (r *replayState) finishEvidence() *OutcomeSummary {
	if r.collected == nil {
		return nil
	}
	sum := &OutcomeSummary{Basis: CoverageBasis, Selected: len(r.trades)}
	for _, tr := range r.trades {
		buyTo := r.boundaryTS
		if tr.buyClosed {
			buyTo = tr.buyCloseTS
		}
		tr.buyWindow = r.windowCoverage(tr.item, tr.cycleTS, buyTo)
		complete := tr.buyWindow.complete()
		if tr.sellPlaced {
			sellTo := r.boundaryTS
			if tr.sellClosed {
				sellTo = tr.sellCloseTS
			}
			w := r.windowCoverage(tr.item, tr.sellPlacedTS, sellTo)
			tr.sellWindow = &w
			complete = complete && w.complete()
		}
		if complete {
			tr.evidence = EvidenceComplete
			sum.Complete++
		} else {
			tr.evidence = EvidenceBounded
			sum.Bounded++
		}
		if tr.status == "no-fill" {
			if complete {
				sum.NoFill++
			} else {
				tr.status = "unknown"
				sum.Unknown++
			}
		}
	}
	for _, leg := range r.liquidations {
		sellTo := r.boundaryTS
		if leg.sellClosed {
			sellTo = leg.sellCloseTS
		}
		w := r.windowCoverage(leg.item, leg.sellPlacedTS, sellTo)
		leg.sellWindow = &w
	}
	return sum
}

// checkBuyLimits is the other half of the plan's resource assertion. check()
// runs after every applied event and covers the resources whose value is
// known at that instant -- cash, free slots, inventory. The GE's rolling
// four-hour buy limit is not one of those: it is a WINDOW over a whole
// item's fill history, so the cheapest complete way to assert it is once,
// at the end, over the finished ledger. Walking every fill's own trailing
// four-hour window is exactly equivalent to having checked at each fill
// event as it landed -- a window's occupancy can only rise at a fill -- so
// nothing is asserted here that a per-event check would have caught first.
// Prior buys from the initial Personal context count in each window, but
// only the replay's own fills are checked: a context may state a limit
// already exceeded, which then simply leaves nothing to buy.
//
// ledgerAware is replayOnGrid's rankByScore. The rolling-window bound is a
// real invariant only on that path, and it is not a coincidence that it
// holds there: evaluate.AllocatePersonal caps each order at
// `limit - recentBuys(t0)` from this portfolio's own ledger, and an item
// with an active buy is ineligible (personal.go), so every unit an earlier
// order will ever fill is already in the ledger whenever the item can be
// allocated again, and a window ending later than t0 can only drop older
// fills. The legacy input-order path deliberately passes no ledger to
// evaluate.CapQuoteToBudget (see replayOnGridPortfolio), sizing each order
// against the item's FULL limit every cycle, so consecutive cycles on one
// item legitimately exceed the four-hour limit there. That path exists to
// keep package parity fixtures on their historic walk; asserting a bound it
// never claimed to honour would be asserting against the fixture, not
// against the portfolio.
//
// Everything below the window check is unconditional, because a
// non-positive fill quantity or an order larger than the item's whole limit
// is a bug in this file on any path.
func (r *replayState) checkBuyLimits(items []itemSeries, ledgerAware bool) error {
	limits := make(map[int64]int64, len(items))
	for i := range items {
		limits[items[i].Meta.ID] = items[i].Meta.Limit
	}
	for _, tr := range r.trades {
		if limit, known := limits[tr.item.Meta.ID]; known && limit > 0 && int64(tr.qty) > limit {
			return fmt.Errorf("backtest replay: cycle %d ordered %d units of item %d, over its buy limit of %d",
				tr.cycleTS, tr.qty, tr.item.Meta.ID, limit)
		}
	}
	ids := make([]int64, 0, len(r.pf.buyFills))
	for id := range r.pf.buyFills {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	window := int64(evaluate.BuyLimitWindowHours * 3600)
	for _, id := range ids {
		fills := r.pf.buyFills[id]
		for _, f := range fills {
			if f.Quantity <= 0 {
				return fmt.Errorf("backtest replay: item %d recorded a non-positive buy fill (%d units at ts %d)",
					id, f.Quantity, f.Timestamp)
			}
		}
		limit, known := limits[id]
		if !ledgerAware || !known || limit <= 0 {
			continue
		}
		ledger := r.pf.limitLedger(id)
		for _, f := range fills {
			used := int64(0)
			for _, g := range ledger {
				if g.Timestamp > f.Timestamp-window && g.Timestamp <= f.Timestamp {
					used += int64(g.Quantity)
				}
			}
			if used > limit {
				return fmt.Errorf("backtest replay: item %d bought %d units in the four hours ending %d, over its buy limit of %d",
					id, used, f.Timestamp, limit)
			}
		}
	}
	return nil
}
