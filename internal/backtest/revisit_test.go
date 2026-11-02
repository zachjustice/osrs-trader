package backtest

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/evaluate"
)

// The manual revisit policy at replayState's clock, on literal buckets like
// replay_events_test.go's: every expected timestamp, quantity and gold
// amount below is worked out by hand from the tables and the documented walk
// (0.10 of a bucket's volume, floored), never by calling the walk.
//
// Revisits are every 30 minutes from 15 minutes after the first decision:
// +900, +2700, +4500, +6300, +8100 (the cutoff). The buy and sell windows are
// both 30 minutes, so neither deadline lands on a revisit.

const (
	rvEvery  = int64(1800)
	rvOffset = int64(900)
	rvCutoff = evT0 + 8100
)

// rvGrid is the controlled clock with the manual schedule, built through
// controlledGrid so the revisits are resolved the way a replay resolves them.
func rvGrid(t *testing.T, decisions ...int64) decisionGrid {
	t.Helper()
	sched := Schedule{Decisions: decisions, CutoffTS: rvCutoff,
		Revisit: &RevisitSchedule{OffsetSeconds: rvOffset, EverySeconds: rvEvery}}
	grid, err := controlledGrid(sched, evT0-int64(evaluate.LookbackHours*3600), rvCutoff, nil)
	if err != nil {
		t.Fatalf("controlledGrid: %v", err)
	}
	return grid
}

func rvDrain(t *testing.T, r *replayState, ts int64) {
	t.Helper()
	if err := r.drainThrough(ts); err != nil {
		t.Fatalf("drain to +%d: %v", ts-evT0, err)
	}
}

// rvTimeline is the trace's Offer timeline relative to evT0, zero where an
// event never happened.
type rvTimeline struct {
	BuyCompleted, BuyCancelled, BuyDeparted          int64
	SellPlaced                                       int64
	SellCompleted, SellCancelled, SellDeparted, Term int64
}

func rvTimelineOf(tl TraceLine) rvTimeline {
	rel := func(ts int64) int64 {
		if ts == 0 {
			return 0
		}
		return ts - evT0
	}
	return rvTimeline{
		BuyCompleted: rel(tl.BuyCompletedTS), BuyCancelled: rel(tl.BuyCancelledTS), BuyDeparted: rel(tl.BuyDepartedTS),
		SellPlaced:    rel(tl.SellPlacedTS),
		SellCompleted: rel(tl.SellCompletedTS), SellCancelled: rel(tl.SellCancelledTS), SellDeparted: rel(tl.SellDepartedTS),
		Term: rel(tl.TerminalTS),
	}
}

// TestManualRevisitTimeline is the literal scenario: two slots, gold for two
// 10-unit orders at 100 gp, both placed at evT0.
//
// A fills 10 at +300 and completes. It is collected at the +900 revisit,
// which places its sell there; the ask reaches 110 at +1200 and the sell
// completes; its 1,080 gp of proceeds are collected at +2700.
//
// B fills 5 at +600. Its deadline, +1800, falls between revisits, so it keeps
// working: 2 more at +2100 (0.10 * 20). The +2700 revisit collects first
// (nothing of B's yet) and then cancels it, so its refund of 3 * 100 and its
// 7 units wait in the slot until the +4500 revisit, which places a 7-unit
// sell there. That sell never sees a 110 ask; its deadline, +6300, is a
// revisit, which cancels it, and the +8100 revisit collects it: its 7 units
// become a Holding, still costing 700 gp, and no gold is credited for them.
func TestManualRevisitTimeline(t *testing.T) {
	a := evItem(evItemA, "A", []evBucket{
		{DT: 300, Bid: 100, BidVol: 100},
		{DT: 1200, Ask: 110, AskVol: 100},
	})
	b := evItem(evItemB, "B", []evBucket{
		{DT: 600, Bid: 100, BidVol: 50},
		{DT: 2100, Bid: 100, BidVol: 20},
		{DT: 5100, Bid: 95, BidVol: 10},
		{DT: 5400, Ask: 105, AskVol: 50},
	})
	r := newReplayState(evCfg(2000, 2), rvGrid(t, evT0))
	if got, want := r.revisits, []int64{evT0 + 900, evT0 + 2700, evT0 + 4500, evT0 + 6300, evT0 + 8100}; !reflect.DeepEqual(got, want) {
		t.Fatalf("revisits = %v, want %v", got, want)
	}
	if err := r.openTrade(evT0, &a, evQuote()); err != nil {
		t.Fatal(err)
	}
	if err := r.openTrade(evT0, &b, evQuote()); err != nil {
		t.Fatal(err)
	}
	trA, trB := r.trades[0], r.trades[1]

	// +600: A completed at +300 but nobody has come back. Its slot is still
	// taken and no sell exists.
	rvDrain(t, r, evT0+600)
	if got := r.pf.FreeSlots(); got != 0 {
		t.Errorf("+600 free slots = %d, want 0 (A's completed buy keeps its slot)", got)
	}
	if trA.sellPlaced {
		t.Errorf("+600: A's sell was placed before its units were collected")
	}

	// +900 revisit: A departs and its sell takes the slot.
	rvDrain(t, r, evT0+900)
	if !trA.sellPlaced || trA.sellPlacedTS != evT0+900 {
		t.Errorf("A's sell placed = %v at %d, want at the +900 revisit", trA.sellPlaced, trA.sellPlacedTS)
	}

	// +1500: A's sell completed at +1200, so its slot is terminal and its
	// proceeds uncollected. A decision here sees neither.
	rvDrain(t, r, evT0+1500)
	if got := r.pf.FreeSlots(); got != 0 {
		t.Errorf("+1500 free slots = %d, want 0", got)
	}
	if got := r.pf.FreeCash(); got != 0 {
		t.Errorf("+1500 free cash = %d, want 0 (A's 1,080 gp is uncollected)", got)
	}
	if got := r.pf.UncollectedCash(); got != 1080 {
		t.Errorf("+1500 uncollected = %d, want 1080", got)
	}
	c := evItem(90003, "C", []evBucket{{DT: 1800, Bid: 100, BidVol: 100}})
	if err := r.openTrade(evT0+1500, &c, evaluate.Quote{Buy: 100, Sell: 110, Qty: 1}); err != nil {
		t.Fatal(err)
	}
	if got := len(r.trades); got != 2 {
		t.Errorf("trades after the +1500 decision = %d, want 2: there is no slot to open C in", got)
	}

	// +2100: B is past its deadline and still filling.
	rvDrain(t, r, evT0+2100)
	if trB.buyClosed || trB.bought != 7 {
		t.Errorf("+2100 B closed=%v bought=%d, want still active with 7 bought", trB.buyClosed, trB.bought)
	}

	// +2700 revisit: A's proceeds are collected and its slot freed; B is
	// cancelled but keeps its slot and refund.
	rvDrain(t, r, evT0+2700)
	if got := r.pf.FreeCash(); got != 1080 {
		t.Errorf("+2700 free cash = %d, want 1080 (B's 300 gp refund is still in its slot)", got)
	}
	if got := r.pf.FreeSlots(); got != 1 {
		t.Errorf("+2700 free slots = %d, want 1 (cancelled B still holds its slot)", got)
	}

	rvDrain(t, r, evT0+4500)
	if got := r.pf.FreeCash(); got != 1380 {
		t.Errorf("+4500 free cash = %d, want 1380", got)
	}

	rvDrain(t, r, r.boundaryTS)
	bs := r.closeBoundary()
	if bs == nil || len(bs.Offers) != 0 || len(bs.Holdings) != 1 || bs.Holdings[0].Units != 7 || bs.Holdings[0].SinceTS != evT0+8100 {
		t.Errorf("boundary = %+v, want no Offer (both departed by the cutoff revisit) and B's 7 units held since +8100", bs)
	}
	if got := r.pf.FreeCash(); got != 1380 {
		t.Errorf("final free cash = %d, want 1380 (1080 + 300; the held units are not gold)", got)
	}

	if got, want := rvTimelineOf(trA.traceLine()), (rvTimeline{
		BuyCompleted: 300, BuyDeparted: 900, SellPlaced: 900,
		SellCompleted: 1200, SellDeparted: 2700, Term: 1200,
	}); got != want {
		t.Errorf("A timeline = %+v, want %+v", got, want)
	}
	if got, want := rvTimelineOf(trB.traceLine()), (rvTimeline{
		BuyCancelled: 2700, BuyDeparted: 4500, SellPlaced: 4500,
		SellCancelled: 6300, SellDeparted: 8100, Term: 6300,
	}); got != want {
		t.Errorf("B timeline = %+v, want %+v", got, want)
	}
	if trA.status != "sold" || trA.pnl != 10*evUnitPnL {
		t.Errorf("A status %q pnl %v, want sold for %v", trA.status, trA.pnl, 10*evUnitPnL)
	}
	if trB.status != "held" || trB.held != 7 || trB.pnl != 0 {
		t.Errorf("B status %q held %d pnl %v, want held 7 for 0", trB.status, trB.held, trB.pnl)
	}
	// Slot time runs to each Departure: A 900 + 1800 seconds, B 4500 + 3600.
	if got, want := r.slotHours, (2700.0+8100.0)/3600.0; got != want {
		t.Errorf("slot hours = %v, want %v", got, want)
	}
}

// TestManualRevisitZeroFillBuyPlacesNoSell: a buy that never fills is
// cancelled at the first revisit after its deadline, refunded only when the
// next revisit collects it, and never creates a sell.
func TestManualRevisitZeroFillBuyPlacesNoSell(t *testing.T) {
	a := evItem(evItemA, "A", evQuietAsks(300, 600, 2100, 3000))
	r := newReplayState(evCfg(1000, 1), rvGrid(t, evT0))
	if err := r.openTrade(evT0, &a, evQuote()); err != nil {
		t.Fatal(err)
	}
	tr := r.trades[0]

	rvDrain(t, r, evT0+2700)
	if !tr.buyClosed || tr.buyCloseTS != evT0+2700 || tr.status != "no-fill" {
		t.Errorf("+2700 buy closed=%v at %d status %q, want cancelled at +2700 as a no-fill", tr.buyClosed, tr.buyCloseTS-evT0, tr.status)
	}
	if got := r.pf.FreeCash(); got != 0 {
		t.Errorf("+2700 free cash = %d, want 0: the 1,000 gp refund waits for collection", got)
	}
	rvDrain(t, r, evT0+4500)
	if got := r.pf.FreeCash(); got != 1000 {
		t.Errorf("+4500 free cash = %d, want 1000", got)
	}
	if got := r.pf.FreeSlots(); got != 1 {
		t.Errorf("+4500 free slots = %d, want 1", got)
	}
	if tr.sellPlaced {
		t.Errorf("a zero-fill buy placed a sell")
	}
	if got, want := rvTimelineOf(tr.traceLine()), (rvTimeline{BuyCancelled: 2700, BuyDeparted: 4500, Term: 2700}); got != want {
		t.Errorf("timeline = %+v, want %+v", got, want)
	}
}

// TestManualRevisitBoundaryReportsUncollected: an Offer that ended but was
// never collected before the cutoff is reported as a terminal Offer with its
// gold uncollected, not as free cash, and its units stay unresolved.
func TestManualRevisitBoundaryReportsUncollected(t *testing.T) {
	// The only revisit is +900, before anything ends; the buy completes at
	// +1200 and is never collected.
	a := evItem(evItemA, "A", []evBucket{{DT: 1200, Bid: 100, BidVol: 50}, {DT: 1500, Bid: 100, BidVol: 50}})
	sched := Schedule{Decisions: []int64{evT0}, CutoffTS: evT0 + 1800,
		Revisit: &RevisitSchedule{OffsetSeconds: 900, EverySeconds: 3600}}
	grid, err := controlledGrid(sched, evT0-int64(evaluate.LookbackHours*3600), evT0+1800, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := newReplayState(evCfg(1000, 1), grid)
	if err := r.openTrade(evT0, &a, evQuote()); err != nil {
		t.Fatal(err)
	}
	rvDrain(t, r, r.boundaryTS)
	bs := r.closeBoundary()
	// The units are valued at the buy's own last bid, 100 at +1500, less 2
	// gp of Tax: equity counts them, free cash does not.
	mark, value, equity := int64(100), int64(980), int64(980)
	want := &BoundaryState{TS: evT0 + 1800, TerminalOffers: 1, InventoryUnits: 10, InventoryCostGP: 1000,
		Offers: []BoundaryOffer{{ItemID: evItemA, ItemName: "A", Side: "buy", State: "awaiting-collection",
			CycleTS: evT0, PlacedTS: evT0, DeadlineTS: evT0 + 1800, Qty: 10, Filled: 10, Units: 10, UnitCostGP: 100,
			Valuation: &Valuation{Mark: MarkBid, Status: ValuationMarked, UnitGP: &mark, MarkTS: evT0 + 1500, TaxUnitGP: 2, ValueGP: &value}}},
		Equity: Equity{Mark: MarkBid, MarkedUnits: 10, InventoryValueGP: 980, EquityGP: &equity}}
	if !reflect.DeepEqual(bs, want) {
		t.Errorf("boundary = %+v, want %+v", bs, want)
	}
	if tr := r.trades[0]; tr.status != "unsold" || tr.unresolved != 10 || tr.buyCloseTS != evT0+1500 {
		t.Errorf("trade status %q unresolved %d closed at +%d, want unsold 10 closed at +1500", tr.status, tr.unresolved, tr.buyCloseTS-evT0)
	}
}

// TestManualRevisitDeadlineOnARevisitCancelsThere: a deadline that IS a
// revisit is eligible at that revisit.
func TestManualRevisitDeadlineOnARevisitCancelsThere(t *testing.T) {
	r := newReplayState(evCfgWindows(1000, 1, 0.75, 0.5), rvGrid(t, evT0))
	if at, ok := r.cancelAt(evT0 + 2700); !ok || at != evT0+2700 {
		t.Errorf("cancelAt(+2700) = %d, %v; want the +2700 revisit", at-evT0, ok)
	}
	if at, ok := r.cancelAt(evT0 + 2701); !ok || at != evT0+4500 {
		t.Errorf("cancelAt(+2701) = %d, %v; want the +4500 revisit", at-evT0, ok)
	}
	if _, ok := r.cancelAt(rvCutoff + 1); ok {
		t.Errorf("a deadline after the last revisit found one")
	}
}

func TestRevisitScheduleResolve(t *testing.T) {
	got, err := RevisitSchedule{OffsetSeconds: 600, EverySeconds: 1800}.resolve(1000, 5200)
	if err != nil || !reflect.DeepEqual(got, []int64{1600, 3400, 5200}) {
		t.Errorf("resolve = %v, %v; want [1600 3400 5200] (the cutoff is inclusive)", got, err)
	}
	for _, c := range []struct {
		rs   RevisitSchedule
		want string
	}{
		{RevisitSchedule{EverySeconds: 0}, "every must be greater than zero"},
		{RevisitSchedule{EverySeconds: 60, OffsetSeconds: -1}, "offset must not be negative"},
		{RevisitSchedule{EverySeconds: 60, OffsetSeconds: 5000}, "the first revisit 6000 is after the accounting cutoff 5200"},
	} {
		if _, err := c.rs.resolve(1000, 5200); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: error %v, want containing %q", c.rs, err, c.want)
		}
		sched := Schedule{Decisions: []int64{1000}, CutoffTS: 5200, Revisit: &c.rs}
		if _, err := sched.Resolve(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Schedule.Resolve with %+v: error %v, want containing %q", c.rs, err, c.want)
		}
	}
}

// TestPortfolioTerminalOfferKeepsSlotAndGoldUntilCollected is the same rule
// on Portfolio's own arithmetic.
func TestPortfolioTerminalOfferKeepsSlotAndGoldUntilCollected(t *testing.T) {
	p := NewPortfolio(1000, 1)
	b, _ := p.OpenBuy(1, 10, 100, 0, 1800)
	p.ApplyBuyFill(b.SlotID, 300, 4)
	if !p.FinishBuy(b.SlotID, 2700) {
		t.Fatal("FinishBuy refused an active buy")
	}
	if p.ApplyBuyFill(b.SlotID, 3000, 1) {
		t.Error("a terminal buy accepted a fill")
	}
	if got := p.FreeSlots(); got != 0 {
		t.Errorf("free slots after cancellation = %d, want 0", got)
	}
	if got := p.OpenBuyRemaining(1); got != 0 {
		t.Errorf("open remaining after cancellation = %d, want 0: a terminal buy fills no more", got)
	}
	if got, unc, res := p.FreeCash(), p.UncollectedCash(), p.ReservedCash(); got != 0 || unc != 600 || res != 0 {
		t.Errorf("free %d uncollected %d reserved %d, want 0 / 600 / 0", got, unc, res)
	}
	if _, filled, ok := p.CollectBuy(b.SlotID); !ok || filled != 4 {
		t.Fatalf("CollectBuy = %d, %v; want 4 units", filled, ok)
	}
	if got := p.FreeCash(); got != 600 {
		t.Errorf("free cash after collection = %d, want 600", got)
	}

	s, _ := p.OpenSell(1, 4, 110, 2, 2700, 4500)
	p.ApplySellFill(s.SlotID, 3000, 4)
	p.FinishSell(s.SlotID, 3000)
	if got := p.FreeCash(); got != 600 {
		t.Errorf("free cash after the sell completed = %d, want 600 until collection", got)
	}
	if gp, unsold, departed, ok := p.CollectSell(s.SlotID); !ok || !departed || gp != 432 || unsold != 0 {
		t.Errorf("CollectSell = %d gp, %d unsold, departed %v, ok %v; want 432, 0, true, true", gp, unsold, departed, ok)
	}
	if got := p.FreeSlots(); got != 1 {
		t.Errorf("free slots after Departure = %d, want 1", got)
	}
}

// TestControlledClockManualRevisitReport runs the policy through Run on the
// controlled-clock fixture: the report names the policy and its resolved
// schedule, the clock identity is the zero-delay arm's (the policy is not
// part of when decisions happen), and every collection, cancellation and
// sell placement in the trace lands on a revisit.
func TestControlledClockManualRevisitReport(t *testing.T) {
	path := seedClockStore(t, nil)
	serveClockMapping(t)
	cfg := clockCfg(t, path, 1, 1)
	zero := runClock(t, cfg, clockSchedule())
	sched := clockSchedule()
	sched.Revisit = &RevisitSchedule{OffsetSeconds: 1800, EverySeconds: 2 * 3600}
	manual := runClock(t, cfg, sched)

	if !reflect.DeepEqual(zero.Revisit, RevisitPolicy{Mode: RevisitZeroDelay, Sensitivity: true}) {
		t.Errorf("zero-delay arm revisit = %+v, want the labelled sensitivity case", zero.Revisit)
	}
	first := clockBase + 26*3600 + 1800
	wantPolicy := RevisitPolicy{Mode: RevisitManual, Actions: []string{"collect", "cancel", "place-sell"},
		Schedule: &RevisitResolved{OffsetSeconds: 1800, EverySeconds: 7200, Count: 7, FirstTS: first, LastTS: first + 6*7200}}
	if !reflect.DeepEqual(manual.Revisit, wantPolicy) {
		t.Errorf("manual revisit = %+v (schedule %+v), want %+v", manual.Revisit, manual.Revisit.Schedule, wantPolicy.Schedule)
	}
	if !reflect.DeepEqual(manual.Clock, zero.Clock) {
		t.Errorf("the revisit policy moved the clock: %+v vs %+v", manual.Clock, zero.Clock)
	}
	if !manual.HasBuyTouch {
		t.Fatal("the manual arm placed no Offer, so the fixture tests nothing")
	}
	if reflect.DeepEqual(manual.Trace, zero.Trace) {
		t.Error("the manual and zero-delay arms traded identically, so the policy changed nothing")
	}

	var revisits []int64
	for ts := first; ts <= sched.CutoffTS; ts += 7200 {
		revisits = append(revisits, ts)
	}
	onRevisit := func(name string, line TraceLine, ts int64) {
		if ts != 0 && !slices.Contains(revisits, ts) {
			t.Errorf("item %d decided at %d: %s at %d, which is not a revisit", line.ItemID, line.CycleTS, name, ts)
		}
	}
	placed := 0
	for _, line := range manual.Trace {
		onRevisit("buy collected", line, line.BuyDepartedTS)
		onRevisit("buy cancelled", line, line.BuyCancelledTS)
		onRevisit("sell placed", line, line.SellPlacedTS)
		onRevisit("sell cancelled", line, line.SellCancelledTS)
		onRevisit("sell collected", line, line.SellDepartedTS)
		if line.SellPlacedTS != 0 {
			placed++
			if line.SellPlacedTS != line.BuyDepartedTS || line.Bought == 0 {
				t.Errorf("item %d: sell placed at %d, buy collected at %d with %d bought; a sell starts at its buy's collection and needs units",
					line.ItemID, line.SellPlacedTS, line.BuyDepartedTS, line.Bought)
			}
		}
	}
	if placed == 0 {
		t.Error("no manual trade reached a sell, so placement is untested")
	}
}
