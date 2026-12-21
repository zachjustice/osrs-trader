package backtest

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// The three critical cross-cycle resource cases, at the layer the
// cross-cycle resource policy actually lives: replayState's event clock
// (replay_events.go). portfolio_test.go already pins the same three
// boundaries on Portfolio's pure arithmetic; these pin that the CLOCK
// reaches them -- that a commitment made at one decision tick is still
// holding its slot and its gold at the next one, and that a trade's sell
// offer opens at its buy's close and nowhere else.
//
// They drive replayState directly rather than replayOnGrid because
// replayOnGrid's front half is evaluate.Evaluate, whose admission gates
// would have to be satisfied by hand-built market data before any of this
// file's behavior was reached at all. Feeding openTrade a literal Quote
// tests the orchestration and nothing else. Every expected timestamp and
// quantity below is derived by hand from the literal bucket tables and the
// documented walk (estimators.ReplayFillRate = 0.10 of a bucket's volume,
// floored to whole units), never by calling SimulateFlip inside an
// assertion.
//
// The grid is two ticks 30 minutes apart with a 30-minute buy window and a
// 30-minute sell window, so one cycle's offers reach into the next cycle's
// tick, which is the whole point.

const (
	evT0        = int64(1_800_000_000) // 5m-aligned
	evHalfHour  = int64(1800)
	evItemA     = int64(90001)
	evItemB     = int64(90002)
	evBuyPrice  = 100
	evSellPrice = 110
	// GE tax on a 110 gp sale is int(110*0.02) = 2, so a unit sold at the
	// quote credits 108 gp and earns 110-2-100 = 8 gp.
	evNetUnit  = int64(108)
	evUnitPnL  = 8.0
	evOrderQty = 10
)

// evBucket is one literal 5-minute row at evT0+DT. A zero volume means that
// side did not trade in that bucket at all.
type evBucket struct {
	DT     int64
	Bid    float64
	BidVol float64
	Ask    float64
	AskVol float64
}

func evRows(bs []evBucket) []series.Row {
	out := make([]series.Row, 0, len(bs))
	for _, b := range bs {
		r := series.Row{Timestamp: evT0 + b.DT}
		if b.BidVol > 0 {
			bid, vol := b.Bid, b.BidVol
			r.AvgLowPrice, r.LowPriceVolume = &bid, &vol
		}
		if b.AskVol > 0 {
			ask, vol := b.Ask, b.AskVol
			r.AvgHighPrice, r.HighPriceVolume = &ask, &vol
		}
		out = append(out, r)
	}
	return out
}

func evItem(id int64, name string, bs []evBucket) itemSeries {
	return itemSeries{
		Meta:      evaluate.ItemMeta{ID: id, Name: name, Limit: 1000},
		Buckets5m: evRows(bs),
	}
}

func evCfg(gold int64, slots int) *config.Config {
	return evCfgWindows(gold, slots, 0.5, 0.5)
}

// evCfgWindows is evCfg with the two windows stated. It exists so an
// asymmetric arm can be tested without moving evCfg's 30/30 minutes, which
// every case above is pinned against.
func evCfgWindows(gold int64, slots int, horizonH, sellWindowH float64) *config.Config {
	return &config.Config{
		AvailableGold:   gold,
		NSlots:          slots,
		HorizonHours:    horizonH,
		SellWindowHours: sellWindowH,
	}
}

func evGrid() decisionGrid {
	return decisionGrid{
		CycleStarts: []int64{evT0, evT0 + evHalfHour},
		LastStart:   evT0 + evHalfHour,
	}
}

// evGridOneTick is the single-decision grid, for a case whose subject is one
// trade's own two legs rather than what one cycle leaves for the next.
func evGridOneTick() decisionGrid {
	return decisionGrid{CycleStarts: []int64{evT0}, LastStart: evT0}
}

func evQuote() evaluate.Quote {
	return evaluate.Quote{Buy: evBuyPrice, Sell: evSellPrice, Qty: evOrderQty}
}

// evFullBuy fills the whole 10-unit order in the first bucket after the
// tick: 0.10 * 100 = 10 units at evT0+300, which is also the buy's
// completion, so the buy offer closes there rather than at its deadline.
var evFullBuy = []evBucket{{DT: 300, Bid: 100, BidVol: 100}}

// evQuietAsks builds buckets whose ask never reaches the 110 offer: the
// sell side is present but silent in each of them.
func evQuietAsks(dts ...int64) []evBucket {
	out := make([]evBucket, 0, len(dts))
	for _, dt := range dts {
		out = append(out, evBucket{DT: dt, Ask: 105, AskVol: 50})
	}
	return out
}

// TestReplayCycleOneCommitmentBlocksCycleTwo is the plan's first critical
// case: one slot, gold for exactly one order, and a cycle-one trade still
// live at cycle two.
//
// Note which leg is still live. A buy offer's deadline is exactly one
// horizon after its own tick, and the decision grid steps by that same
// horizon, so a buy offer ALWAYS closes on the next tick -- and
// drainThrough applies that close before the tick allocates. The commitment
// that actually survives a tick under this policy is the sell offer (plus
// the gold sunk into the inventory it is trying to clear), which is what
// this case pins: at evT0+1800 the only slot holds a sell placed at
// evT0+300, free cash is zero because all of it is in unsold inventory, and
// the cycle-two candidate is not opened.
func TestReplayCycleOneCommitmentBlocksCycleTwo(t *testing.T) {
	// Buy fills 10 at +300 and completes; the ask does not reach 110 until
	// +2100, which is the sell offer's own deadline (placed +300, 30-minute
	// window), so the sell is still open across the +1800 tick.
	a := evItem(evItemA, "A", append(append([]evBucket{}, evFullBuy...),
		append(evQuietAsks(600, 900, 1200, 1500, 1800),
			evBucket{DT: 2100, Ask: 110, AskVol: 100})...))
	b := evItem(evItemB, "B", []evBucket{
		{DT: 2100, Bid: 100, BidVol: 100},
		{DT: 2400, Ask: 110, AskVol: 100},
	})

	r := newReplayState(evCfg(1000, 1), evGrid())
	if got, want := r.boundaryTS, evT0+3*evHalfHour; got != want {
		t.Fatalf("boundary: got %d, want %d", got, want)
	}
	if err := r.openTrade(evT0, &a, evQuote()); err != nil {
		t.Fatalf("cycle one openTrade: %v", err)
	}

	// Cycle two's tick: every event at or before it is applied first.
	if err := r.drainThrough(evT0 + evHalfHour); err != nil {
		t.Fatalf("drain to cycle two: %v", err)
	}
	if got := r.pf.FreeSlots(); got != 0 {
		t.Errorf("free slots at cycle two: got %d, want 0", got)
	}
	if got := r.pf.FreeCash(); got != 0 {
		t.Errorf("free cash at cycle two: got %d, want 0 (all of it is in unsold inventory)", got)
	}
	if got := r.pf.ReservedCash(); got != 0 {
		t.Errorf("reserved cash at cycle two: got %d, want 0 (the buy filled in full, nothing was refunded)", got)
	}
	if buys := r.pf.OpenBuyOffers(); len(buys) != 0 {
		t.Errorf("open buys at cycle two: got %d, want 0", len(buys))
	}
	sells := r.pf.OpenSellOffers()
	if len(sells) != 1 {
		t.Fatalf("open sells at cycle two: got %d, want 1", len(sells))
	}
	if sells[0].SlotID != 0 || sells[0].ItemID != evItemA || sells[0].Qty != evOrderQty {
		t.Errorf("open sell: got %+v, want slot 0 / item %d / qty %d", sells[0], evItemA, evOrderQty)
	}
	if got, want := sells[0].PlacedTS, evT0+300; got != want {
		t.Errorf("sell placed: got %d, want %d (the buy's own fill bucket)", got, want)
	}
	if got, want := sells[0].DeadlineTS, evT0+2100; got != want {
		t.Errorf("sell deadline: got %d, want %d (30 minutes from PLACEMENT)", got, want)
	}

	// The cycle-two candidate is otherwise perfectly valid and is still not
	// opened: no slot, no cash. "No second trace line" is exactly this --
	// replayOnGrid builds one trace line per entry in r.trades.
	if err := r.openTrade(evT0+evHalfHour, &b, evQuote()); err != nil {
		t.Fatalf("cycle two openTrade: %v", err)
	}
	if got := len(r.trades); got != 1 {
		t.Fatalf("trades after cycle two: got %d, want 1 (no second trace line)", got)
	}

	if err := r.drainThrough(r.boundaryTS); err != nil {
		t.Fatalf("drain to boundary: %v", err)
	}
	tr := r.trades[0]
	if tr.bought != evOrderQty || tr.sold != evOrderQty {
		t.Errorf("cycle-one trade: bought %d sold %d, want %d/%d", tr.bought, tr.sold, evOrderQty, evOrderQty)
	}
	if got, want := tr.terminalTS, evT0+2100; got != want {
		t.Errorf("terminal ts: got %d, want %d", got, want)
	}
	if tr.status != "sold" {
		t.Errorf("status: got %q, want \"sold\"", tr.status)
	}
	if got, want := tr.pnl, float64(evOrderQty)*evUnitPnL; got != want {
		t.Errorf("pnl: got %v, want %v", got, want)
	}
	if got, want := r.pf.FreeCash(), int64(evOrderQty)*evNetUnit; got != want {
		t.Errorf("free cash at boundary: got %d, want %d", got, want)
	}
	if bs := r.closeBoundary(); bs != nil {
		t.Errorf("boundary state: got %+v, want nil (everything closed)", bs)
	}
}

// TestReplayTerminalRoundTripReleasesForCycleTwo is the complementary case:
// identical setup, but the round trip goes terminal BEFORE cycle two, so the
// slot and the sale proceeds are available and the second candidate is
// opened. This is a materially different edge from the one above -- it
// exercises release rather than reservation.
func TestReplayTerminalRoundTripReleasesForCycleTwo(t *testing.T) {
	// Same buy, but the ask reaches 110 at +600, inside the sell offer's
	// window, so the whole round trip is over well before the +1800 tick.
	a := evItem(evItemA, "A", append(append([]evBucket{}, evFullBuy...),
		evBucket{DT: 600, Ask: 110, AskVol: 100}))
	b := evItem(evItemB, "B", []evBucket{
		{DT: 2100, Bid: 100, BidVol: 100},
		{DT: 2400, Ask: 110, AskVol: 100},
	})

	r := newReplayState(evCfg(1000, 1), evGrid())
	if err := r.openTrade(evT0, &a, evQuote()); err != nil {
		t.Fatalf("cycle one openTrade: %v", err)
	}
	if err := r.drainThrough(evT0 + evHalfHour); err != nil {
		t.Fatalf("drain to cycle two: %v", err)
	}

	if got, want := r.trades[0].terminalTS, evT0+600; got != want {
		t.Fatalf("cycle-one terminal ts: got %d, want %d", got, want)
	}
	if got := r.pf.FreeSlots(); got != 1 {
		t.Errorf("free slots at cycle two: got %d, want 1", got)
	}
	// 1000 gp went out at the buy, 10 units came back at 108 net.
	if got, want := r.pf.FreeCash(), int64(evOrderQty)*evNetUnit; got != want {
		t.Errorf("free cash at cycle two: got %d, want %d", got, want)
	}

	if err := r.openTrade(evT0+evHalfHour, &b, evQuote()); err != nil {
		t.Fatalf("cycle two openTrade: %v", err)
	}
	if got := len(r.trades); got != 2 {
		t.Fatalf("trades after cycle two: got %d, want 2 (the released slot was reused)", got)
	}
	if got := r.trades[1].buyOffer.SlotID; got != 0 {
		t.Errorf("cycle-two buy slot: got %d, want 0 (the very slot cycle one gave back)", got)
	}

	if err := r.drainThrough(r.boundaryTS); err != nil {
		t.Fatalf("drain to boundary: %v", err)
	}
	tr := r.trades[1]
	if tr.bought != evOrderQty || tr.sold != evOrderQty {
		t.Errorf("cycle-two trade: bought %d sold %d, want %d/%d", tr.bought, tr.sold, evOrderQty, evOrderQty)
	}
	if got, want := tr.sellPlacedTS, evT0+2100; got != want {
		t.Errorf("cycle-two sell placed: got %d, want %d", got, want)
	}
	if got, want := tr.terminalTS, evT0+2400; got != want {
		t.Errorf("cycle-two terminal ts: got %d, want %d", got, want)
	}
	// 1080 in, 1000 out on the second buy, 1080 back.
	if got, want := r.pf.FreeCash(), int64(1160); got != want {
		t.Errorf("free cash at boundary: got %d, want %d", got, want)
	}
}

// TestReplaySellWaitsForTheBuyToClose pins the sequential rule that replaced
// partial selling: a buy that partially fills, then keeps filling, opens NO
// sell offer until it closes, and at that close the sell appears in the
// buy's own slot with a deadline one sell window later.
//
// It is run at one AND two slots on identical market data, because the point
// is that the slot count no longer changes the sell's timing. The two-slot
// arm is the one that would have sold early under the old policy: at +300
// slot 1 is idle, and a partial sell would have taken it and cleared 4 units
// against the +600 ask. It must not.
//
// The order is for 10 units. It acquires 4 at evT0+300 (0.10 * 40) and 2
// more at evT0+900 (0.10 * 20, taking the accumulator to 6.0), then the bid
// moves away, so the buy stays open with 4 units unfilled until its deadline
// at evT0+1800. Its sell window is (+1800, +3600], where the +2100 ask has
// capacity for all 6.
func TestReplaySellWaitsForTheBuyToClose(t *testing.T) {
	partialThenMore := []evBucket{
		{DT: 300, Bid: 100, BidVol: 40},  // 0.10*40 = 4 units, order not filled
		{DT: 600, Ask: 110, AskVol: 100}, // a partial sell would have cleared here
		{DT: 900, Bid: 100, BidVol: 20},  // 2 more units, still not filled
		{DT: 1200, Bid: 200, BidVol: 50}, // bid gone; nothing more fills
		{DT: 1500, Bid: 200, BidVol: 50},
		{DT: 1800, Bid: 200, BidVol: 50},
		{DT: 2100, Ask: 110, AskVol: 100}, // the sell's own window
	}

	for _, slots := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d slots", slots), func(t *testing.T) {
			c := evItem(evItemA, "A", partialThenMore)
			r := newReplayState(evCfg(1000, slots), evGrid())
			if err := r.openTrade(evT0, &c, evQuote()); err != nil {
				t.Fatalf("openTrade: %v", err)
			}

			// Partway through the buy: units are held, and no sell exists for
			// them however many slots are idle.
			if err := r.drainThrough(evT0 + 900); err != nil {
				t.Fatalf("drain into the buy window: %v", err)
			}
			tr := r.trades[0]
			if got := tr.bought; got != 6 {
				t.Errorf("units acquired by +900: got %d, want 6", got)
			}
			if tr.sellPlaced {
				t.Errorf("a sell offer was placed at %d, while the buy was still filling", tr.sellPlacedTS)
			}
			if got := len(r.pf.OpenSellOffers()); got != 0 {
				t.Errorf("open sells at +900: got %d, want 0 (the buy has not closed)", got)
			}
			if got := len(r.pf.OpenBuyOffers()); got != 1 {
				t.Errorf("open buys at +900: got %d, want 1", got)
			}
			if got, want := r.pf.FreeSlots(), slots-1; got != want {
				t.Errorf("free slots at +900: got %d, want %d (the trade holds exactly one)", got, want)
			}

			// The buy reaches its deadline at +1800 and hands its own slot
			// straight to its own sell, for everything it acquired.
			if err := r.drainThrough(evT0 + evHalfHour); err != nil {
				t.Fatalf("drain to buy deadline: %v", err)
			}
			if !tr.sellPlaced {
				t.Fatal("sell offer was not placed when the buy closed")
			}
			if got, want := tr.sellPlacedTS, evT0+1800; got != want {
				t.Errorf("sell placed: got %d, want %d (the buy's close, not its first fill)", got, want)
			}
			if got, want := tr.sellDeadline, evT0+3600; got != want {
				t.Errorf("sell deadline: got %d, want %d (30 minutes from the buy's close)", got, want)
			}
			if got := tr.sellOffer.SlotID; got != 0 {
				t.Errorf("sell slot: got %d, want 0 (the buy's own, just released)", got)
			}
			sells := r.pf.OpenSellOffers()
			if len(sells) != 1 || len(r.pf.OpenBuyOffers()) != 0 {
				t.Fatalf("open offers at +1800: got %d buys / %d sells, want 0/1",
					len(r.pf.OpenBuyOffers()), len(sells))
			}
			if got := sells[0].Qty; got != 6 {
				t.Errorf("sell offer qty: got %d, want 6 (exactly what the buy acquired)", got)
			}
			// The 4 units the order never bought are refunded when the buy
			// closes: 1000 reserved, 600 spent.
			if got, want := r.pf.FreeCash(), int64(400); got != want {
				t.Errorf("free cash at +1800: got %d, want %d", got, want)
			}

			if err := r.drainThrough(r.boundaryTS); err != nil {
				t.Fatalf("drain to boundary: %v", err)
			}
			if got, want := tr.terminalTS, evT0+2100; got != want {
				t.Errorf("terminal ts: got %d, want %d", got, want)
			}
			if tr.sold != 6 || tr.status != "sold" {
				t.Errorf("outcome: sold %d status %q, want 6/\"sold\"", tr.sold, tr.status)
			}
			if got, want := r.pf.FreeCash(), int64(400)+6*evNetUnit; got != want {
				t.Errorf("free cash at boundary: got %d, want %d", got, want)
			}
		})
	}
}

// TestReplayAsymmetricWindowsStrandNoUnits is the arm the two-slot policy got
// wrong, and the reason it was removed. The buy window is twice the sell
// window, so under partial selling the two legs ran on clocks that could
// close in the wrong order: the sell offer, placed at the buy's FIRST fill
// and deadlined 30 minutes later, expired while the buy was still filling.
// Everything the buy acquired after that was added to the trade and then
// dropped, because closeBoundary only reports unresolved units for trades
// that never reached a terminal event.
//
// On the old code this case reported bought=10 sold=1 unresolved=0,
// status="sold", a nil boundary, and an account 900 gp short -- nine units
// bought and never accounted for anywhere. That is what makes this the
// regression pin rather than another timing assertion.
//
// The data: a 10-unit order that fills 1 unit at +300 (0.10 * 10) and its
// remaining 9 at +3600 (0.10 * 90 takes the accumulator to 10.0), which is
// also its deadline. The +600 ask is in the sell window the OLD policy would
// have opened at +300, and outside the one the new policy opens at +3600.
func TestReplayAsymmetricWindowsStrandNoUnits(t *testing.T) {
	const gold = int64(1_000_000)
	a := evItem(evItemA, "A", []evBucket{
		{DT: 300, Bid: 100, BidVol: 10},   // 1 unit
		{DT: 600, Ask: 110, AskVol: 100},  // only the OLD sell window saw this
		{DT: 3600, Bid: 100, BidVol: 90},  // the other 9, at the buy's deadline
		{DT: 3900, Ask: 110, AskVol: 100}, // the sell's own window clears all 10
	})

	// Two slots, so a partial sell would have had one to take: the defect is
	// invisible at one slot, where the sell had to wait for the buy anyway.
	r := newReplayState(evCfgWindows(gold, 2, 1.0, 0.5), evGridOneTick())
	if got, want := r.boundaryTS, evT0+5400; got != want {
		t.Fatalf("boundary: got %d, want %d (one tick + 1h buy + 30m sell)", got, want)
	}
	if err := r.openTrade(evT0, &a, evQuote()); err != nil {
		t.Fatalf("openTrade: %v", err)
	}

	if err := r.drainThrough(evT0 + 600); err != nil {
		t.Fatalf("drain past the first fill: %v", err)
	}
	tr := r.trades[0]
	if tr.bought != 1 {
		t.Errorf("units acquired by +600: got %d, want 1", tr.bought)
	}
	// Errorf, not Fatalf: every assertion below it is part of the same
	// regression, and the reconciliation at the end is the load-bearing one.
	// A failure here should report the whole shape (-900, status "sold", nil
	// boundary), not just the first symptom.
	if tr.sellPlaced {
		t.Errorf("a sell offer was placed at %d, before the buy closed at its +3600 deadline", tr.sellPlacedTS)
	}

	if err := r.drainThrough(r.boundaryTS); err != nil {
		t.Fatalf("drain to boundary: %v", err)
	}
	if got, want := tr.sellPlacedTS, evT0+3600; got != want {
		t.Errorf("sell placed: got %d, want %d (the buy's completion)", got, want)
	}
	if got, want := tr.sellDeadline, evT0+5400; got != want {
		t.Errorf("sell deadline: got %d, want %d (30 minutes from the buy's close)", got, want)
	}
	if tr.bought != evOrderQty || tr.sold != evOrderQty {
		t.Errorf("outcome: bought %d sold %d, want %d/%d -- the sell covers every unit the buy got",
			tr.bought, tr.sold, evOrderQty, evOrderQty)
	}
	if got, want := tr.terminalTS, evT0+3900; got != want {
		t.Errorf("terminal ts: got %d, want %d", got, want)
	}
	if tr.status != "sold" {
		t.Errorf("status: got %q, want \"sold\"", tr.status)
	}
	bs := r.closeBoundary()
	// Not one unit is stranded: every acquired unit is sold, held, or
	// reported unresolved.
	if got := tr.sold + tr.held + tr.unresolved; got != tr.bought {
		t.Errorf("accounted for %d units (%d sold + %d held + %d unresolved) but bought %d",
			got, tr.sold, tr.held, tr.unresolved, tr.bought)
	}
	if bs != nil {
		t.Errorf("boundary state: got %+v, want nil (everything closed and sold)", bs)
	}
	// The reconciliation identity TestReplayPortfolioReconcilesToResult runs
	// over the pinned fixture, here on the arm that used to break it. This
	// asserted -900 on the old code.
	got := r.pf.FreeCash() + r.pf.ReservedCash()
	want := gold + int64(tr.pnl)
	if got != want {
		t.Errorf("account does not reconcile: free %d + reserved %d = %d, but start %d + pnl %.0f = %d (diff %d)",
			r.pf.FreeCash(), r.pf.ReservedCash(), got, gold, tr.pnl, want, got-want)
	}
}

// TestReplayPortfolioReconcilesToResult is the plan's own validation
// requirement ("reconcile starting cash plus realized proceeds, reserved
// gold, inventory cost/mark, and ending cash to the reported result") run
// over the package's real pinned fixture rather than a toy one.
//
// The identity is exact, and it is worth reading:
//
//	free cash + reserved gold + uncollected gold + inventory at cost
//	  == starting gold + Total
//
// Every gp that left the account bought a unit, and every unit is in
// exactly one of three places at the boundary -- sold (its proceeds are in
// free cash or waiting to be collected), still reserved against an open buy
// that never spent it, or owned (in Holdings or an Offer) at what it cost.
// Total is the difference. If the
// event clock ever double-refunded a reservation, credited a sell twice, or
// silently scored inventory it never disposed of, this is the assertion
// that catches it, and it catches it on the same data the aggregate
// fixtures are baselined on.
func TestReplayPortfolioReconcilesToResult(t *testing.T) {
	var cases []replayCoreCase
	loadFixture(t, "replay_core_parity.json", &cases)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			cfg := &config.Config{
				AvailableGold:    c.Cfg.AvailableGold,
				NSlots:           c.Cfg.NSlots,
				HorizonHours:     c.Cfg.HorizonHours,
				SellWindowHours:  c.Cfg.SellWindowHours,
				MinProfitPerSlot: c.Cfg.MinProfitPerSlot,
				MinNetMargin:     c.Cfg.MinNetMargin,
			}
			items := make([]itemSeries, len(c.Items))
			for i, it := range c.Items {
				b5 := make([]series.Row, len(it.Buckets5m))
				for j, r := range it.Buckets5m {
					b5[j] = r.toRow()
				}
				b1 := make([]series.Row, len(it.Buckets1h))
				for j, r := range it.Buckets1h {
					b1[j] = r.toRow()
				}
				items[i] = itemSeries{
					Meta:      evaluate.ItemMeta{ID: it.ID, Name: it.Name, Limit: it.Limit, Members: it.Members},
					Buckets5m: b5,
					Buckets1h: b1,
				}
			}
			res, pf, err := replayWithStartPortfolio(items, cfg, nil, c.EndTS, nil, false, "", evaluate.Experiment{}, false)
			if err != nil {
				if len(c.Want.ErrorLines) > 0 {
					return // an expected InsufficientDataError case
				}
				t.Fatalf("unexpected error: %v", err)
			}

			inventory := int64(0)
			if res.Boundary != nil {
				inventory = res.Boundary.InventoryCostGP
			}
			got := pf.FreeCash() + pf.ReservedCash() + pf.UncollectedCash() + inventory
			// Nothing in the walk rounds: every sale credits whole gold and
			// books the same whole gold as P&L, so the identity is exact.
			want := cfg.AvailableGold + int64(res.Total)
			if float64(int64(res.Total)) != res.Total || got != want {
				t.Errorf("account does not reconcile: free %d + reserved %d + uncollected %d + inventory %d = %d, but start %d + total %.2f = %d",
					pf.FreeCash(), pf.ReservedCash(), pf.UncollectedCash(), inventory, got,
					cfg.AvailableGold, res.Total, want)
			}

			// The economic contract reads the same account: sold profit is
			// Total, valuation-inclusive profit is the boundary's equity less
			// the starting gold, and occupancy fits in the period's slots.
			e := res.Economics
			if e.SoldProfitGP != res.Total {
				t.Errorf("sold profit %v, Total %v", e.SoldProfitGP, res.Total)
			}
			equity := float64(cfg.AvailableGold + int64(res.Total))
			if b := res.Boundary; b != nil && b.Equity.EquityGP != nil {
				equity = float64(*b.Equity.EquityGP)
			}
			if v := e.ValuationInclusiveProfitGP; v == nil || *v != equity-float64(cfg.AvailableGold) {
				t.Errorf("valuation-inclusive profit %v, want equity %v less %d", v, equity, cfg.AvailableGold)
			}
			if e.OccupiedSlotHours < 0 || e.OccupiedSlotHours > e.AvailableSlotHours+1e-9 ||
				e.IdleSlotHours != e.AvailableSlotHours-e.OccupiedSlotHours {
				t.Errorf("occupied %v, available %v, idle %v Slot-hours", e.OccupiedSlotHours, e.AvailableSlotHours, e.IdleSlotHours)
			}
			if (e.RealizedGPPerSlotHour == nil) != (e.OccupiedSlotHours == 0) {
				t.Errorf("realized gp/slot-hr %v over %v occupied Slot-hours: want it unavailable exactly when nothing occupied a slot",
					e.RealizedGPPerSlotHour, e.OccupiedSlotHours)
			}
		})
	}
}

// TestReplayBoundarySurfacesUnresolvedInventory pins ADR-0010's last clause:
// inventory the replay never sold must be surfaced explicitly, not silently
// scored.
//
// Every offer deadline is clamped to boundaryTS (see placeSell/openTrade),
// so drainThrough(boundaryTS) always leaves zero OPEN offers -- the only
// way BoundaryState is non-nil is owned units, which is exactly what this
// builds. The ask never reaches the 110 offer, so nothing sells, and the 10
// bought units become a Holding: inventory at cost that contributes nothing
// to pnl. The boundary values it at the last bid since the decision, the
// buy's own 100 at +300, less 2 gp of Tax -- a report, not a sale.
func TestReplayBoundarySurfacesUnresolvedInventory(t *testing.T) {
	// Buy fills 10 at +300. Sell window (+300, +2100] has asks that never
	// reach 110 and -- deliberately -- no bid on any bucket.
	a := evItem(evItemA, "A", append(append([]evBucket{}, evFullBuy...),
		evQuietAsks(600, 900, 1200, 1500, 1800, 2100)...))

	r := newReplayState(evCfg(1000, 1), evGrid())
	if err := r.openTrade(evT0, &a, evQuote()); err != nil {
		t.Fatalf("openTrade: %v", err)
	}
	if err := r.drainThrough(r.boundaryTS); err != nil {
		t.Fatalf("drain to boundary: %v", err)
	}

	tr := r.trades[0]
	if tr.bought != evOrderQty || tr.sold != 0 {
		t.Fatalf("trade: bought %d sold %d, want %d/0", tr.bought, tr.sold, evOrderQty)
	}
	if tr.pnl != 0 {
		t.Errorf("pnl: got %v, want 0 -- held units must not be scored", tr.pnl)
	}
	if got := r.pf.FreeCash(); got != 0 {
		t.Errorf("free cash: got %d, want 0 -- the Holding's cost stays committed", got)
	}

	bs := r.closeBoundary()
	if bs == nil {
		t.Fatal("boundary state: got nil, want the unresolved position surfaced")
	}
	if bs.TS != r.boundaryTS {
		t.Errorf("boundary ts: got %d, want %d", bs.TS, r.boundaryTS)
	}
	if bs.OpenBuys != 0 || bs.OpenSells != 0 {
		t.Errorf("open offers: got %d buys / %d sells, want 0/0 (deadlines are clamped to the boundary)",
			bs.OpenBuys, bs.OpenSells)
	}
	if bs.InventoryUnits != evOrderQty {
		t.Errorf("inventory units: got %d, want %d", bs.InventoryUnits, evOrderQty)
	}
	if want := int64(evOrderQty) * int64(evBuyPrice); bs.InventoryCostGP != want {
		t.Errorf("inventory cost: got %d, want %d (units at the buy price)", bs.InventoryCostGP, want)
	}
	// "held" specifically: the sell offer did close (at its deadline) and
	// departed, so this is not "unsold"/"open-sell".
	if tr.status != "held" {
		t.Errorf("status: got %q, want \"held\"", tr.status)
	}
	if tr.held != evOrderQty || tr.unresolved != 0 {
		t.Errorf("held %d unresolved %d, want %d/0", tr.held, tr.unresolved, evOrderQty)
	}
	mark, value := int64(100), int64(evOrderQty*98)
	want := []BoundaryHolding{{ItemID: evItemA, ItemName: "A", CycleTS: evT0, SinceTS: evT0 + 2100,
		Units: evOrderQty, UnitCostGP: evBuyPrice, CostGP: evOrderQty * evBuyPrice,
		Valuation: Valuation{Mark: MarkBid, Status: ValuationMarked, UnitGP: &mark, MarkTS: evT0 + 300, TaxUnitGP: 2, ValueGP: &value}}}
	if !reflect.DeepEqual(bs.Holdings, want) {
		t.Errorf("holdings:\n got %+v\nwant %+v", bs.Holdings, want)
	}
	if got := bs.Equity.EquityGP; got == nil || *got != value {
		t.Errorf("equity: got %v, want %d (no cash, the Holding at its mark)", got, value)
	}
}

// TestReplayStaleEventAfterSlotReuseChangesNothing: an event scheduled by
// cycle one's Offers, applied after cycle two's buy reused their slot, is
// refused, and neither that buy nor either trade changes.
func TestReplayStaleEventAfterSlotReuseChangesNothing(t *testing.T) {
	a := evItem(evItemA, "A", append(append([]evBucket{}, evFullBuy...),
		evBucket{DT: 600, Ask: 110, AskVol: 100}))
	b := evItem(evItemB, "B", []evBucket{
		{DT: 2100, Bid: 100, BidVol: 100},
		{DT: 2400, Ask: 110, AskVol: 100},
	})
	r := newReplayState(evCfg(1000, 1), evGrid())
	if err := r.openTrade(evT0, &a, evQuote()); err != nil {
		t.Fatalf("cycle one openTrade: %v", err)
	}
	if err := r.drainThrough(evT0 + evHalfHour); err != nil {
		t.Fatalf("drain to cycle two: %v", err)
	}
	if err := r.openTrade(evT0+evHalfHour, &b, evQuote()); err != nil {
		t.Fatalf("cycle two openTrade: %v", err)
	}
	old, cur := r.trades[0], r.trades[1]
	if old.buyOffer.SlotID != cur.buyOffer.SlotID {
		t.Fatalf("cycle two took slot %d, want cycle one's slot %d", cur.buyOffer.SlotID, old.buyOffer.SlotID)
	}

	ts := evT0 + evHalfHour
	for _, ev := range []replayEvent{
		{ts: ts, kind: evBuyFill, trade: old, offer: old.buyOffer, qty: 1},
		{ts: ts, kind: evBuyClose, trade: old, offer: old.buyOffer},
		{ts: ts, kind: evSellFill, trade: old, offer: old.sellOffer, qty: 1},
		{ts: ts, kind: evSellClose, trade: old, offer: old.sellOffer},
		// An event naming the slot's current Offer but carrying the old trade.
		{ts: ts, kind: evBuyFill, trade: old, offer: cur.buyOffer, qty: 1},
		{ts: ts, kind: evBuyClose, trade: old, offer: cur.buyOffer},
	} {
		oldBefore, curBefore := *old, *cur
		buysBefore, cashBefore := r.pf.OpenBuyOffers(), r.pf.FreeCash()
		if err := r.apply(ev); err == nil {
			t.Errorf("kind %d offer %+v: stale event applied, want an error", ev.kind, ev.offer)
		}
		if !reflect.DeepEqual(*old, oldBefore) || !reflect.DeepEqual(*cur, curBefore) {
			t.Errorf("kind %d offer %+v: a trade changed", ev.kind, ev.offer)
		}
		if got := r.pf.OpenBuyOffers(); !reflect.DeepEqual(got, buysBefore) || r.pf.FreeCash() != cashBefore {
			t.Errorf("kind %d offer %+v: the slot's Offer changed: %+v, want %+v", ev.kind, ev.offer, got, buysBefore)
		}
	}

	if err := r.drainThrough(r.boundaryTS); err != nil {
		t.Fatalf("drain to boundary: %v", err)
	}
	if cur.bought != evOrderQty || cur.sold != evOrderQty || cur.status != "sold" {
		t.Errorf("cycle-two trade: bought %d sold %d status %q, want %d/%d sold", cur.bought, cur.sold, cur.status, evOrderQty, evOrderQty)
	}
}
