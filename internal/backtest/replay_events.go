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
//     until it fills in full or reaches its deadline;
//   - at the instant the buy closes, that trade's sell offer is placed for
//     exactly the units the buy acquired, in the slot the buy just
//     released -- never earlier, and never waiting for a slot, so a trade
//     cannot contend with itself;
//   - the sell window therefore runs from the buy CLOSE, which is why the
//     sell leg is walked separately (estimators.SimulateSellLeg) rather
//     than read off a single round-trip call that anchors it on the buy's
//     first touch;
//   - acquired inventory keeps its purchase cost committed until it sells
//     or is marked, and whatever is still unresolved at the replay boundary
//     is reported rather than scored.
//
// Selling a partial fill from a second slot, while the buy was still
// filling, was the policy until 2026-09. It disagreed with the shipped
// scoring model (which charges the buy leg the time to fill the WHOLE
// order) and it stranded units, because a trade's two offers ran on two
// independent clocks and the sell's could expire first.

import (
	"container/heap"
	"fmt"
	"math"
	"sort"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/series"
	"github.com/zachjustice/osrs-trader/internal/taxes"
)

// Event priorities within one timestamp. Fills land before closes, so a buy
// that completes in a bucket is credited that bucket's units before its slot
// is released and its sell offer is placed for them -- the ordering the
// policy's "for exactly the units the buy acquired" depends on.
const (
	prioFill  = 0
	prioClose = 1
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
)

type replayEvent struct {
	ts    int64
	prio  int
	seq   int // owning trade's selection sequence
	ord   int
	kind  evKind
	trade *replayTrade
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
	buySlot     int
	buyDeadline int64
	buyFills    []estimators.BuyFill
	finalBought int
	buyTouched  bool
	bought      int // applied so far, by event

	netUnit int64 // taxed proceeds per unit at the quoted sell price

	// Sell leg, known only once the buy offer closes: the window it is
	// walked over starts there.
	sellPlaced   bool
	sellSlot     int
	sellPlacedTS int64
	sellDeadline int64
	sellTouched  bool
	sellExitBid  *float64
	sold         int

	buyClosed  bool
	buyCloseTS int64
	// sellCloseTS is the sell offer's close, zero while it is open.
	sellCloseTS int64
	pnl         float64
	markedOut   int
	unresolved  int
	terminalTS  int64
	status      string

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
	causal      bool
	collected   map[int64]struct{}
	horizonS    int64
	sellWindowS int64
	horizonH    float64
	sellWindowH float64
	slotHours   float64
	maxWindowTS int64
	markedUnits int
	markedPnL   float64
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
	return &replayState{
		cfg:         cfg,
		pf:          NewPortfolio(cfg.AvailableGold, cfg.NSlots),
		cycleStarts: grid.CycleStarts,
		cyclePnl:    make([]float64, len(grid.CycleStarts)),
		boundaryTS:  boundaryTS,
		horizonS:    horizonS,
		sellWindowS: sellWindowS,
		horizonH:    cfg.HorizonHours,
		sellWindowH: cfg.SellWindowHours,
	}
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
	r.cyclePnl[r.cycleIndex(ts)] += pnl
}

// drainThrough applies every queued event at or before limit, in queue
// order. A buy close places its own sell offer from inside apply(), which
// pushes that offer's events onto the same queue; they are all strictly
// after the close (estimators.SimulateSellLeg walks
// (placedTS, placedTS+window]), so a push can never land before the event
// being applied and the walk stays monotonic in ts.
//
// This used to drain in whole timestamp GROUPS, because a sell offer that
// was waiting for a slot got its sweep at the end of each group. Sequential
// buy-then-sell removed the waiting list -- a sell is placed inside its own
// buy's close -- so nothing happens per group any more, and the grouping is
// exactly a flat pop.
func (r *replayState) drainThrough(limit int64) error {
	for r.q.Len() > 0 && r.q.peek().ts <= limit {
		ev := heap.Pop(&r.q).(replayEvent)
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
// inventory never go negative, and no offer fills past its own order. A
// failure here is a bug in this file, not a data outcome, so it aborts the
// replay with a plain error naming the timestamp.
func (r *replayState) check(ts int64) error {
	if err := r.pf.Check(); err != nil {
		return fmt.Errorf("backtest replay at ts %d: %w", ts, err)
	}
	for _, tr := range r.trades {
		if tr.bought < 0 || tr.sold < 0 || tr.markedOut < 0 {
			return fmt.Errorf("backtest replay at ts %d: item %d has negative quantities (bought %d sold %d marked %d)",
				ts, tr.item.Meta.ID, tr.bought, tr.sold, tr.markedOut)
		}
		if held := tr.bought - tr.sold - tr.markedOut; held < 0 {
			return fmt.Errorf("backtest replay at ts %d: item %d disposed of %d units it never bought",
				ts, tr.item.Meta.ID, -held)
		}
	}
	return nil
}

func (r *replayState) apply(ev replayEvent) error {
	tr := ev.trade
	switch ev.kind {
	case evBuyFill:
		if !r.pf.ApplyBuyFill(tr.buySlot, ev.ts, ev.qty) {
			return fmt.Errorf("backtest replay at ts %d: buy fill on closed slot %d (item %d)", ev.ts, tr.buySlot, tr.item.Meta.ID)
		}
		// Records units and nothing else. Acquiring the first unit no longer
		// makes anything sellable: the sell offer waits for the buy to close.
		tr.bought += ev.qty
	case evSellFill:
		if !r.pf.ApplySellFill(tr.sellSlot, ev.ts, ev.qty) {
			return fmt.Errorf("backtest replay at ts %d: sell fill on closed slot %d (item %d)", ev.ts, tr.sellSlot, tr.item.Meta.ID)
		}
		tr.sold += ev.qty
		r.credit(tr, ev.ts, float64(ev.qty)*netUnitPnL(tr.item.Meta.ID, tr.quote.Buy, tr.quote.Sell))
	case evBuyClose:
		if _, _, ok := r.pf.CloseBuy(tr.buySlot, ev.ts); !ok {
			return fmt.Errorf("backtest replay at ts %d: closing a buy that is not open (item %d)", ev.ts, tr.item.Meta.ID)
		}
		r.slotHours += float64(ev.ts-tr.cycleTS) / 3600.0
		tr.buyClosed = true
		tr.buyCloseTS = ev.ts
		if tr.finalBought == 0 {
			// Nothing acquired: no sell leg exists, so the trade is over
			// the moment its buy offer expires.
			tr.terminalTS = ev.ts
			tr.status = "no-fill"
			return nil
		}
		// The slot this buy just released is free at this exact instant, so
		// the sell offer for everything the buy acquired goes into it now.
		// This is the whole of the sequential policy: the sell can neither
		// start earlier nor queue for a slot.
		return r.placeSell(tr, ev.ts)
	case evSellClose:
		// The offer's own unsold count is the leftover, taken from the
		// portfolio rather than recomputed as bought-minus-sold: under the
		// sequential policy the offer was placed for exactly the units the
		// closed buy had acquired, so there is one number here and it should
		// have one source. (Under partial selling the offer's Qty was the
		// buy's FINAL count, which the buy might not have reached yet, and
		// the two disagreed.)
		_, leftover, ok := r.pf.CloseSell(tr.sellSlot, ev.ts)
		if !ok {
			return fmt.Errorf("backtest replay at ts %d: closing a sell that is not open (item %d)", ev.ts, tr.item.Meta.ID)
		}
		r.slotHours += float64(ev.ts-tr.sellPlacedTS) / 3600.0
		tr.sellCloseTS = ev.ts
		switch {
		case leftover <= 0:
			tr.status = "sold"
		case tr.sellExitBid != nil:
			// A covered terminal mark: the offer's own window observed a
			// real bid, so the position is dumped there. This is the
			// pre-existing applyPnL leftover rule, kept, but now reported
			// as the UNREALIZED component it always was.
			unit := exitUnitPnL(tr.item.Meta.ID, tr.quote.Buy, *tr.sellExitBid)
			r.credit(tr, ev.ts, float64(leftover)*unit)
			exitTax := taxes.GeTaxDefault(int(*tr.sellExitBid), int(tr.item.Meta.ID))
			r.pf.Credit(int64(math.Round(float64(leftover) * (*tr.sellExitBid - float64(exitTax)))))
			tr.markedOut = leftover
			r.markedUnits += leftover
			r.markedPnL += float64(leftover) * unit
			tr.status = "marked-out"
		default:
			// No bid in the offer's window at all: there is no covered
			// price to mark at, so the units stay explicitly unresolved
			// rather than being scored at break-even.
			tr.unresolved = leftover
			tr.status = "unmarked"
		}
		tr.terminalTS = ev.ts
	}
	return nil
}

// placeSell opens the sell offer at ts -- always the buy's close -- and
// walks its OWN window, (ts, ts+sell_window], against the trade's causal
// buy-fill ledger. When the buy completed in the same bucket it first
// touched, that is bucket-for-bucket the walk the canonical round trip would
// have run; when the buy took longer, the sell window moves with it, which
// is the policy. The causal-inventory rule inside walkSellLeg is trivially
// satisfied on this path (every buy fill predates the window), but it is
// still load-bearing for estimators.SimulateFlip's own overlapping call.
func (r *replayState) placeSell(tr *replayTrade, ts int64) error {
	end := ts + r.sellWindowS
	if end > r.boundaryTS {
		end = r.boundaryTS
	}
	rows := sliceInclusive(tr.item.Buckets5m, ts, end)
	s := series.FromDB(rows, ts, end, bucketSeconds5m)
	out := estimators.SimulateSellLeg(s, tr.quote.Sell, float64(ts), r.sellWindowH, tr.buyFills, estimators.ReplayFillRate)

	// ts is the buy's close, so the slot it held is free right now and this
	// cannot fail. The branch stays as an internal-error report: if a future
	// change ever placed a sell somewhere else, this is where it surfaces.
	offer, ok := r.pf.OpenSell(tr.item.Meta.ID, tr.finalBought, tr.netUnit, ts, ts+r.sellWindowS)
	if !ok {
		return fmt.Errorf("backtest replay at ts %d: no free slot for the sell offer of the buy that just closed (item %d)", ts, tr.item.Meta.ID)
	}
	tr.sellPlaced = true
	tr.sellSlot = offer.SlotID
	tr.sellPlacedTS = ts
	tr.sellDeadline = ts + r.sellWindowS
	tr.sellTouched = out.TouchTS != nil
	tr.sellExitBid = out.ExitBid
	if len(rows) > 0 {
		if last := rows[len(rows)-1].Timestamp; last > r.maxWindowTS {
			r.maxWindowTS = last
		}
	}

	for _, f := range out.Fills {
		r.push(replayEvent{ts: f.Timestamp, prio: prioFill, seq: tr.seq, ord: ordSellFill,
			kind: evSellFill, trade: tr, qty: f.Quantity})
	}
	closeTS := tr.sellDeadline
	if out.CompleteTS != nil && *out.CompleteTS < closeTS {
		closeTS = *out.CompleteTS
	}
	r.push(replayEvent{ts: closeTS, prio: prioClose, seq: tr.seq, ord: 0, kind: evSellClose, trade: tr})
	return nil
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
	end := t0 + r.horizonS
	if end > r.boundaryTS {
		end = r.boundaryTS
	}
	rows := sliceInclusive(it.Buckets5m, t0, end)
	s := series.FromDB(rows, t0, end, bucketSeconds5m)
	out := estimators.SimulateBuyLeg(s, q.Buy, float64(t0), r.horizonH, qty, estimators.ReplayFillRate)

	offer, ok := r.pf.OpenBuy(it.Meta.ID, qty, int64(q.Buy), t0, t0+r.horizonS)
	if !ok {
		// AllocateLive already priced this pick against exactly these
		// resources, so this is unreachable in practice; skipping rather
		// than failing keeps a future allocator change from turning a
		// resource shortfall into a hard error.
		return nil
	}
	tax := taxes.GeTaxDefault(q.Sell, int(it.Meta.ID))
	tr := &replayTrade{
		seq: len(r.trades), cycleTS: t0, item: it, quote: q, qty: qty,
		buySlot: offer.SlotID, buyDeadline: offer.DeadlineTS,
		buyFills: out.Fills, finalBought: out.Bought, buyTouched: out.TouchTS != nil,
		netUnit: int64(q.Sell - tax), status: "open-buy",
	}
	r.trades = append(r.trades, tr)
	if len(rows) > 0 {
		if last := rows[len(rows)-1].Timestamp; last > r.maxWindowTS {
			r.maxWindowTS = last
		}
	}

	for _, f := range out.Fills {
		r.push(replayEvent{ts: f.Timestamp, prio: prioFill, seq: tr.seq, ord: ordBuyFill,
			kind: evBuyFill, trade: tr, qty: f.Quantity})
	}
	closeTS := tr.buyDeadline
	if out.CompleteTS != nil && *out.CompleteTS < closeTS {
		closeTS = *out.CompleteTS
	}
	r.push(replayEvent{ts: closeTS, prio: prioClose, seq: tr.seq, ord: 0, kind: evBuyClose, trade: tr})
	return r.check(t0)
}

// closeBoundary charges the still-open offers for the slot time they held
// up to the boundary and labels every trade that never reached a terminal
// event. Nothing here scores an outcome: unresolved units keep their
// purchase cost committed and are reported, per the policy.
func (r *replayState) closeBoundary() *BoundaryState {
	for _, b := range r.pf.OpenBuyOffers() {
		r.slotHours += float64(r.boundaryTS-b.PlacedTS) / 3600.0
	}
	for _, s := range r.pf.OpenSellOffers() {
		r.slotHours += float64(r.boundaryTS-s.PlacedTS) / 3600.0
	}
	units, cost := 0, int64(0)
	for _, tr := range r.trades {
		if tr.terminalTS == 0 {
			switch {
			case !tr.buyClosed:
				tr.status = "open-buy"
			case tr.sellPlaced:
				tr.status = "open-sell"
			default:
				// A buy that closed with a position but never opened a sell
				// offer. Unreachable under the sequential policy -- the sell
				// is placed inside the buy's own close -- and kept only so a
				// trade that somehow reaches the boundary in that shape is
				// reported rather than silently labelled as something else.
				tr.status = "unsold"
			}
			tr.unresolved = tr.bought - tr.sold - tr.markedOut
		}
		if tr.unresolved > 0 {
			units += tr.unresolved
			cost += int64(tr.unresolved) * int64(tr.quote.Buy)
		}
	}
	openBuys := r.pf.OpenBuyOffers()
	openSells := r.pf.OpenSellOffers()
	if len(openBuys) == 0 && len(openSells) == 0 && units == 0 {
		return nil
	}
	return &BoundaryState{
		TS: r.boundaryTS, OpenBuys: len(openBuys), OpenSells: len(openSells),
		ReservedGP: r.pf.ReservedCash(), InventoryUnits: units, InventoryCostGP: cost,
		FreeCashGP: r.pf.FreeCash(),
	}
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
// behind it, once closeBoundary has fixed every trade's terminal state. An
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
			if tr.sellCloseTS != 0 {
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
//
// ledgerAware is replayOnGrid's rankByScore. The rolling-window bound is a
// real invariant only on that path, and it is not a coincidence that it
// holds there: evaluate.AllocateLive caps each order at
// `limit - recentBuys(t0)` from this portfolio's own ledger, and a buy
// offer's deadline is exactly one horizon after its tick, which IS the next
// tick -- so every unit an order will ever fill is already in the ledger by
// the time the next cycle allocates, and a window ending later than t0 can
// only drop older fills. The legacy input-order path deliberately passes no
// ledger to evaluate.CapQuoteToBudget (see replayOnGridPortfolio), sizing
// each order against the item's FULL limit every cycle, so four consecutive
// one-hour cycles on one item legitimately exceed the four-hour limit
// there. That path exists to keep package parity fixtures on their historic
// walk; asserting a bound it never claimed to honour would be asserting
// against the fixture, not against the portfolio.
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
		for _, f := range fills {
			used := int64(0)
			for _, g := range fills {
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
