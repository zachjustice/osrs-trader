package backtest

import (
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// Holdings, valuation, liquidation and the conservation trace at
// replayState's clock, on literal buckets like revisit_test.go's. Every
// expected amount below is worked out by hand from the tables (0.10 of a
// bucket's volume, floored; Tax is 2% of the price, floored), never by
// calling the walk or the tax function.
//
// The schedule: decisions at +0, +3000, +6000 and +9000; revisits every 30
// minutes from +900 through the cutoff, +11700. Both windows are 30 minutes.
//
// A (10 at 100, sell 110, Tax 2) fills 6 at +300 (0.10 * 60), is cancelled
// at the +2700 revisit, and its 400 gp refund and 6 units are collected at
// +4500, which places a 6-unit sell. That sells 4 at +4800 (0.10 * 40) for
// 4 * 108 = 432 gp, is cancelled at +6300, and is collected at +8100: its 2
// unsold units become a Holding, still costing 200 gp.
//
// B (5 at 200, sell 220, Tax 4) is placed at +3000, fills all 5 at +3300 and
// is collected at +4500; its sell clears all 5 at +5100 for 5 * 216 = 1,080
// gp, collected at +6300.
//
// Spent 6 * 100 + 5 * 200 = 1,600; sold 4 * 110 + 5 * 220 = 1,540 gross,
// paying 4 * 2 + 5 * 4 = 28 Tax.

const hdCutoff = evT0 + 11700

var hdDecisions = []int64{evT0, evT0 + 3000, evT0 + 6000, evT0 + 9000}

func hdItemA(extra ...evBucket) itemSeries {
	return evItem(evItemA, "A", append([]evBucket{
		{DT: 300, Bid: 100, BidVol: 60},
		{DT: 4800, Ask: 110, AskVol: 40},
		{DT: 7000, Bid: 95, BidVol: 10},
	}, extra...))
}

func hdItemB() itemSeries {
	return evItem(evItemB, "B", []evBucket{
		{DT: 3300, Bid: 200, BidVol: 50},
		{DT: 5100, Ask: 220, AskVol: 50},
	})
}

// hdLiquidationAsks are A's asks after its Holding exists: 1 unit of
// eligible volume each at a 95 gp offer.
var hdLiquidationAsks = []evBucket{{DT: 10200, Ask: 100, AskVol: 10}, {DT: 10500, Ask: 100, AskVol: 10}}

func hdState(t *testing.T, liq *LiquidationSchedule) *replayState {
	t.Helper()
	sched := Schedule{Decisions: hdDecisions, CutoffTS: hdCutoff, Liquidation: liq,
		Revisit: &RevisitSchedule{OffsetSeconds: 900, EverySeconds: 1800}}
	grid, err := controlledGrid(sched, evT0-int64(evaluate.LookbackHours*3600), hdCutoff, nil)
	if err != nil {
		t.Fatalf("controlledGrid: %v", err)
	}
	return newReplayState(evCfg(2000, 2), grid)
}

// hdRun runs the decision loop the way replayOnGrid does -- drain, place
// this decision's Offers, record the point -- then drains to the cutoff and
// records the boundary.
func hdRun(t *testing.T, r *replayState, a, b *itemSeries) []ConservationPoint {
	t.Helper()
	var points []ConservationPoint
	for _, t0 := range hdDecisions {
		rvDrain(t, r, t0)
		switch t0 {
		case evT0:
			if err := r.openTrade(t0, a, evQuote()); err != nil {
				t.Fatal(err)
			}
		case evT0 + 3000:
			if err := r.openTrade(t0, b, evaluate.Quote{Buy: 200, Sell: 220, Qty: 5}); err != nil {
				t.Fatal(err)
			}
		}
		points = append(points, r.conservation(t0, pointDecision))
	}
	rvDrain(t, r, r.boundaryTS)
	return append(points, r.conservation(r.boundaryTS, pointBoundary))
}

// TestConservationPartialBuyPartialSell: purchased and sold units, Tax,
// reserved, spendable and uncollected gold, and occupied slots at every
// decision and at the boundary, against hand-computed values.
func TestConservationPartialBuyPartialSell(t *testing.T) {
	a, b := hdItemA(), hdItemB()
	r := hdState(t, nil)
	points := hdRun(t, r, &a, &b)

	base := ConservationPoint{StartGP: 2000, Slots: 2}
	at := func(dt int64, kind string, p ConservationPoint) ConservationPoint {
		p.TS, p.Kind, p.StartGP, p.Slots = evT0+dt, kind, base.StartGP, base.Slots
		return p
	}
	settled := ConservationPoint{SpendableGP: 1912, SpentGP: 1600, SoldGrossGP: 1540, TaxGP: 28,
		UnitsBought: 11, UnitsSold: 9, UnitsHeld: 2, HoldingsCostGP: 200}
	want := []ConservationPoint{
		// A's 1,000 gp order is reserved; nothing has filled.
		at(0, "decision", ConservationPoint{SpendableGP: 1000, ReservedGP: 1000, SlotsActive: 1}),
		// A was cancelled at +2700 holding 6 units and a 400 gp refund it
		// has not been collected; B's order reserves the last 1,000 gp.
		at(3000, "decision", ConservationPoint{ReservedGP: 1000, UncollectedRefundsGP: 400, SpentGP: 600,
			UnitsBought: 6, UnitsAwaitingCollection: 6, SlotsActive: 1, SlotsAwaitingCollection: 1}),
		// Both sells have filled and neither's proceeds are collected: A's
		// active sell still offers 2 units, B's completed one none.
		at(6000, "decision", ConservationPoint{SpendableGP: 400, UncollectedProceedsGP: 1512, SpentGP: 1600,
			SoldGrossGP: 1540, TaxGP: 28, UnitsBought: 11, UnitsSold: 9, UnitsInActiveOffers: 2,
			SlotsActive: 1, SlotsAwaitingCollection: 1}),
		// Every Offer has departed; A's 2 unsold units are held at cost.
		at(9000, "decision", settled),
		at(11700, "boundary", settled),
	}
	if !reflect.DeepEqual(points, want) {
		for i := range want {
			if i < len(points) && points[i] != want[i] {
				t.Errorf("point %d:\n got %+v\nwant %+v", i, points[i], want[i])
			}
		}
		if len(points) != len(want) {
			t.Errorf("%d points, want %d", len(points), len(want))
		}
	}
	for _, p := range points {
		if err := p.check(); err != nil {
			t.Errorf("+%d: %v", p.TS-evT0, err)
		}
	}
}

// TestHoldingsSurviveDecisionsAndValuationMovesEquityOnly: A's Holding
// exists from +8100, is still there at the +9000 decision and at the
// boundary, and the three boundary valuations change Equity and nothing
// else.
func TestHoldingsSurviveDecisionsAndValuationMovesEquityOnly(t *testing.T) {
	type outcome struct {
		equity      *int64
		valued      int64
		unvalued    int
		spendable   int64
		holdings    []Holding
		conservaton ConservationPoint
	}
	run := func(mark HoldingMark) (outcome, *BoundaryState) {
		a, b := hdItemA(hdLiquidationAsks...), hdItemB()
		r := hdState(t, nil)
		r.mark = mark
		points := hdRun(t, r, &a, &b)
		if got := points[3].UnitsHeld; got != 2 {
			t.Errorf("%s: units held at the +9000 decision = %d, want 2", mark, got)
		}
		bs := r.closeBoundary()
		if bs == nil {
			t.Fatalf("%s: no boundary, want A's Holding", mark)
		}
		if r.trades[0].status != "held" || r.trades[0].held != 2 {
			t.Errorf("%s: A status %q held %d, want held 2", mark, r.trades[0].status, r.trades[0].held)
		}
		return outcome{bs.Equity.EquityGP, bs.Equity.InventoryValueGP, bs.Equity.UnvaluedUnits,
			r.pf.FreeCash(), r.pf.Holdings(), points[len(points)-1]}, bs
	}

	bid, bs := run(MarkBid)
	wantHoldings := []Holding{{Lot: 0, ItemID: evItemA, Units: 2, UnitCost: 100, SinceTS: evT0 + 8100}}
	if !reflect.DeepEqual(bid.holdings, wantHoldings) {
		t.Errorf("holdings = %+v, want %+v", bid.holdings, wantHoldings)
	}
	mark, value := int64(95), int64(2*94)
	wantHolding := BoundaryHolding{ItemID: evItemA, ItemName: "A", CycleTS: evT0, SinceTS: evT0 + 8100,
		Units: 2, UnitCostGP: 100, CostGP: 200,
		Valuation: Valuation{Mark: MarkBid, Status: ValuationMarked, UnitGP: &mark, MarkTS: evT0 + 7000, TaxUnitGP: 1, ValueGP: &value}}
	if len(bs.Holdings) != 1 || !reflect.DeepEqual(bs.Holdings[0], wantHolding) {
		t.Errorf("boundary holdings = %+v, want [%+v]", bs.Holdings, wantHolding)
	}
	if bs.FreeCashGP != 1912 || bs.InventoryUnits != 2 || bs.InventoryCostGP != 200 || len(bs.Offers) != 0 {
		t.Errorf("boundary = %+v, want 1,912 free, 2 units at 200 gp, no Offer", bs)
	}

	ask, _ := run(MarkAsk)
	none, _ := run(MarkNone)
	for _, c := range []struct {
		name     string
		got      outcome
		equity   *int64
		valued   int64
		unvalued int
	}{
		{"bid", bid, ptr(int64(1912 + 2*94)), 2 * 94, 0}, // 95 less 1 gp Tax
		{"ask", ask, ptr(int64(1912 + 2*98)), 2 * 98, 0}, // 100 at +10500 less 2
		{"none", none, nil, 0, 2},                        // unknown, not zero
	} {
		if !reflect.DeepEqual(c.got.equity, c.equity) || c.got.valued != c.valued || c.got.unvalued != c.unvalued {
			t.Errorf("%s: equity %v valued %d unvalued %d, want %v / %d / %d",
				c.name, deref(c.got.equity), c.got.valued, c.got.unvalued, deref(c.equity), c.valued, c.unvalued)
		}
		if c.got.spendable != bid.spendable || !reflect.DeepEqual(c.got.holdings, bid.holdings) || c.got.conservaton != bid.conservaton {
			t.Errorf("%s: the valuation moved spendable gold or units: %+v vs bid %+v", c.name, c.got, bid)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func deref(p *int64) any {
	if p == nil {
		return "null"
	}
	return *p
}

// TestLiquidationConsumesVolumeTimeAndTax: a liquidation declared at the
// +9900 revisit offers A's 2 held units at A's last bid, 95 (Tax 1, so 94 gp
// net). The sell fills against the window's own ask volume, one unit per
// 10-unit bucket, so it takes time; what it cannot sell returns to the
// Holdings at its Departure.
func TestLiquidationConsumesVolumeTimeAndTax(t *testing.T) {
	liq := &LiquidationSchedule{AtTS: evT0 + 9900, WindowSeconds: 1800}
	base := LiquidationRecord{ItemID: evItemA, ItemName: "A", CycleTS: evT0, AtTS: evT0 + 9900, Units: 2,
		UnitCostGP: 100, PriceGP: 95, PriceTS: evT0 + 7000, UnitTaxGP: 1, DeadlineTS: evT0 + 11700}

	t.Run("two buckets of volume clear both units", func(t *testing.T) {
		a, b := hdItemA(hdLiquidationAsks...), hdItemB()
		r := hdState(t, liq)
		points := hdRun(t, r, &a, &b)
		want := base
		want.Sold, want.GrossGP, want.TaxGP, want.PnL = 2, 190, 2, -12
		want.CompletedTS, want.DepartedTS, want.Status = evT0+10500, evT0+11700, "sold"
		if got := r.liquidationRecords(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
			t.Errorf("records = %+v, want [%+v]", got, want)
		}
		end := points[len(points)-1]
		if end.SpendableGP != 1912+188 || end.UnitsSold != 11 || end.UnitsHeld != 0 || end.SoldGrossGP != 1540+190 || end.TaxGP != 28+2 {
			t.Errorf("boundary point = %+v, want 2,100 spendable, 11 sold, none held, 1,730 gross, 30 Tax", end)
		}
		if bs := r.closeBoundary(); bs != nil {
			t.Errorf("boundary = %+v, want nil: the liquidation sold and departed", bs)
		}
		trA := r.trades[0]
		if trA.status != "liquidated" || trA.liqSold != 2 || trA.pnl != 4*8-12 {
			t.Errorf("A status %q liquidated %d pnl %v, want liquidated 2 for %d", trA.status, trA.liqSold, trA.pnl, 4*8-12)
		}
		// The loss lands at the fills, in the +9000 decision's cycle.
		if got := r.cyclePnl; got[3] != -12 {
			t.Errorf("cycle P&L = %v, want -12 in the last cycle", got)
		}
	})

	t.Run("one bucket of volume clears one unit", func(t *testing.T) {
		a, b := hdItemA(hdLiquidationAsks[0]), hdItemB()
		r := hdState(t, liq)
		hdRun(t, r, &a, &b)
		want := base
		want.Sold, want.GrossGP, want.TaxGP, want.PnL = 1, 95, 1, -6
		want.CancelledTS, want.DepartedTS, want.Status = evT0+11700, 0, "unsold"
		if got := r.liquidationRecords(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
			t.Errorf("records = %+v, want [%+v]", got, want)
		}
		// The cutoff revisit collects the 94 gp first and only then cancels,
		// so the unsold unit waits in the slot: an Offer at the boundary,
		// not yet a Holding.
		bs := r.closeBoundary()
		if bs == nil || len(bs.Offers) != 1 || !bs.Offers[0].Liquidation || bs.Offers[0].State != "awaiting-collection" ||
			bs.Offers[0].Units != 1 || bs.FreeCashGP != 1912+94 || len(bs.Holdings) != 0 {
			t.Errorf("boundary = %+v, want the cancelled liquidation holding 1 unit, and 2,006 gp free", bs)
		}
	})

	t.Run("a revisit-less liquidation is refused under manual", func(t *testing.T) {
		sched := Schedule{Decisions: hdDecisions, CutoffTS: hdCutoff,
			Revisit:     &RevisitSchedule{OffsetSeconds: 900, EverySeconds: 1800},
			Liquidation: &LiquidationSchedule{AtTS: evT0 + 9000, WindowSeconds: 1800}}
		if _, err := sched.Resolve(); err == nil || !strings.Contains(err.Error(), "is not a revisit") {
			t.Errorf("Resolve = %v, want a not-a-revisit refusal", err)
		}
	})
}

func TestLiquidationScheduleRejections(t *testing.T) {
	for _, c := range []struct {
		l    LiquidationSchedule
		want string
	}{
		{LiquidationSchedule{AtTS: evT0 + 600, WindowSeconds: 0}, "window must be greater than zero"},
		{LiquidationSchedule{AtTS: evT0 - 1, WindowSeconds: 60}, "outside the replay"},
		{LiquidationSchedule{AtTS: hdCutoff, WindowSeconds: 60}, "outside the replay"},
	} {
		sched := Schedule{Decisions: hdDecisions, CutoffTS: hdCutoff, Liquidation: &c.l}
		if _, err := sched.Resolve(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: error %v, want containing %q", c.l, err, c.want)
		}
	}
}

// TestBoundaryDistinguishesInactivityCoverageAndAbsentMark: on the
// collection record, an Offer whose window was fully collected and quiet,
// one whose window was not fully collected, and a Holding with no mark on
// its side are three different things in the boundary output.
//
// Zero-delay, a 2h buy window and a cutoff at +3600, so two buys are still
// active there. The collector missed +900. P's buy, placed at +0, saw that
// gap; Q's, placed at +1800, saw none. R fills 10 at +300 and its sell,
// which never sees an ask, leaves them held from +2100.
func TestBoundaryDistinguishesInactivityCoverageAndAbsentMark(t *testing.T) {
	sched := Schedule{Decisions: []int64{evT0, evT0 + 1800}, CutoffTS: evT0 + 3600}
	grid, err := controlledGrid(sched, evT0-int64(evaluate.LookbackHours*3600), evT0+3600, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := evItem(90011, "P", nil)
	q := evItem(90012, "Q", nil)
	rr := evItem(90013, "R", []evBucket{{DT: 300, Bid: 100, BidVol: 100}})
	run := func(mark HoldingMark) *BoundaryState {
		r := newReplayState(evCfgWindows(10_000, 4, 2, 0.5), grid)
		r.causal, r.mark = true, mark
		r.collected = map[int64]struct{}{}
		for ts := evT0 + 300; ts <= evT0+3600; ts += 300 {
			if ts != evT0+900 {
				r.collected[ts] = struct{}{}
			}
		}
		for _, o := range []struct {
			t0 int64
			it *itemSeries
		}{{evT0, &p}, {evT0, &rr}, {evT0 + 1800, &q}} {
			rvDrain(t, r, o.t0)
			if err := r.openTrade(o.t0, o.it, evQuote()); err != nil {
				t.Fatal(err)
			}
		}
		rvDrain(t, r, r.boundaryTS)
		return r.closeBoundary()
	}

	bs := run(MarkAsk)
	if bs == nil || len(bs.Offers) != 2 || len(bs.Holdings) != 1 {
		t.Fatalf("boundary = %+v, want P's and Q's buys and R's Holding", bs)
	}
	coverage := map[int64]WindowCoverage{}
	for _, o := range bs.Offers {
		if o.Side != "buy" || o.State != "active" || o.Filled != 0 || o.Valuation != nil || o.Window == nil {
			t.Errorf("offer %+v, want an active, unfilled buy with its window", o)
			continue
		}
		coverage[o.ItemID] = *o.Window
	}
	if w := coverage[90011]; w.Coverage != "partial" || w.Collected != 11 || w.Expected != 12 || w.ItemRows != 0 {
		t.Errorf("P's window = %+v, want 11 of 12 collected: missing coverage", w)
	}
	if w := coverage[90012]; w.Coverage != "complete" || w.Expected != 6 || w.ItemRows != 0 {
		t.Errorf("Q's window = %+v, want 6 of 6 collected with no row: known inactivity", w)
	}
	h := bs.Holdings[0].Valuation
	if h.Status != ValuationAbsent || h.Reason != MarkNoTradeOnSide || h.UnitGP != nil || h.ValueGP != nil {
		t.Errorf("R's ask valuation = %+v, want absent (it traded, never on the ask), with no value", h)
	}
	if bs.Equity.EquityGP != nil || bs.Equity.UnvaluedUnits != 10 {
		t.Errorf("equity = %+v, want unknown with 10 unvalued units", bs.Equity)
	}
	if got := run(MarkBid).Holdings[0].Valuation; got.Status != ValuationMarked || *got.ValueGP != 10*98 {
		t.Errorf("R's bid valuation = %+v, want marked at 100 less 2 gp Tax", got)
	}

	// The remaining reasons need a lot whose window holds no row at all,
	// which a replayed buy cannot have; value reads only the window.
	quiet := &replayTrade{cycleTS: evT0 + 1800, item: &q}
	for _, c := range []struct {
		name      string
		collected map[int64]struct{}
		want      string
	}{
		{"collected and quiet", map[int64]struct{}{evT0 + 2100: {}, evT0 + 2400: {}, evT0 + 2700: {}, evT0 + 3000: {}, evT0 + 3300: {}, evT0 + 3600: {}}, MarkInactive},
		{"a gap in collection", map[int64]struct{}{evT0 + 2100: {}}, MarkNoCoverage},
		{"no collection record", nil, MarkUnobserved},
	} {
		r := newReplayState(evCfg(0, 1), grid)
		r.collected = c.collected
		if v := r.value(quiet, 1); v.Status != ValuationAbsent || v.Reason != c.want || v.ValueGP != nil {
			t.Errorf("%s: valuation %+v, want absent for %q", c.name, v, c.want)
		}
	}
}

// TestConservationCheckCatchesALeak: a gp or a unit out of place fails the
// check that runs after every event.
func TestConservationCheckCatchesALeak(t *testing.T) {
	ok := ConservationPoint{StartGP: 2000, SpendableGP: 400, UncollectedProceedsGP: 1512, SpentGP: 1600,
		SoldGrossGP: 1540, TaxGP: 28, UnitsBought: 11, UnitsSold: 9, UnitsInActiveOffers: 2, Slots: 2, SlotsActive: 2}
	if err := ok.check(); err != nil {
		t.Fatalf("a balanced point failed: %v", err)
	}
	for _, c := range []struct {
		name string
		leak func(*ConservationPoint)
		want string
	}{
		{"a refund credited twice", func(p *ConservationPoint) { p.SpendableGP++ }, "gold does not conserve"},
		{"Tax not charged", func(p *ConservationPoint) { p.TaxGP-- }, "gold does not conserve"},
		{"a unit dropped", func(p *ConservationPoint) { p.UnitsInActiveOffers-- }, "units do not conserve"},
		{"a slot taken twice", func(p *ConservationPoint) { p.SlotsAwaitingCollection++ }, "slots do not conserve"},
	} {
		p := ok
		c.leak(&p)
		if err := p.check(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}
