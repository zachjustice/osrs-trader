package backtest

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// The economic result contract on the literal scenarios of holdings_test.go
// and revisit_test.go. Every expected amount is worked out by hand from
// those files' tables and timelines, never by calling the replay's own
// arithmetic.

// hdEconomics runs holdings_test.go's scenario under mark and reports its
// economics.
func hdEconomics(t *testing.T, mark HoldingMark, extra ...evBucket) Economics {
	t.Helper()
	a, b := hdItemA(extra...), hdItemB()
	r := hdState(t, nil)
	r.mark = mark
	hdRun(t, r, &a, &b)
	return r.economics(r.closeBoundary())
}

// TestEconomicsHandComputed: holdings_test.go's scenario, 2 slots from +0 to
// the +11700 cutoff.
//
// Slot time runs from placement to Departure: A's buy +0..+4500 and its sell
// +4500..+8100; B's buy +3000..+4500 and its sell +4500..+6300 (it completed
// at +5100 and waited for collection). That is 4500 + 3600 + 1500 + 1800 =
// 11,400 slot-seconds of 2 * 11,700 available.
//
// Sold profit is A's 4 units at 110 - 2 - 100 = 8 and B's 5 at 220 - 4 - 200
// = 16: 32 + 80 = 112. A's 2 held units cost 200 and mark at the 95 bid less
// 1 gp Tax, 188, so valuation-inclusive profit is 112 - 12 = 100.
//
// Committed capital (gold that is not spendable: reserved, uncollected, or
// in owned units at cost) is 1,000 over +0..+3000, 2,000 to +4500, 1,600 to
// +4800 (A's 400 refund collected), 1,632 to +5100 (A's sales leave 432 gp
// uncollected for 400 of cost), 1,712 to +6300 (B's), then 200, A's
// Holding, to the cutoff.
func TestEconomicsHandComputed(t *testing.T) {
	e := hdEconomics(t, MarkBid)

	slotSeconds := 4500.0 + 3600 + 1500 + 1800
	capital := 1000.0*3000 + 2000*1500 + 1600*300 + 1632*300 + 1712*1200 + 200*5400
	rate := 112 / (slotSeconds / 3600)
	unrealized := int64(188 - 200)
	want := Economics{
		Version:       EconomicsVersion,
		PeriodStartTS: evT0, PeriodEndTS: hdCutoff, Slots: 2,
		SoldProfitGP:               112,
		ValuationInclusiveProfitGP: ptr(100.0),
		Mark:                       MarkBid,
		Terminal: TerminalInventory{Units: 2, CostGP: 200, MarkedUnits: 2, MarkedValueGP: 188,
			UnrealizedGP: &unrealized},
		OccupiedSlotHours:     slotSeconds / 3600,
		AvailableSlotHours:    2 * 11700.0 / 3600,
		IdleSlotHours:         2*11700.0/3600 - slotSeconds/3600,
		RealizedGPPerSlotHour: &rate,
		CapitalGPHours:        capital / 3600,
		Losses:                LossTail{WorstTradeGP: ptr(32.0), WorstCycleGP: ptr(0.0)},
		Concentration: Concentration{Items: 2,
			// Spent: A 600, B 1,000.
			SpentGP: &ConcentrationShare{TopItemID: evItemB, TopShare: 1000.0 / 1600,
				HHI: (600.0*600 + 1000*1000) / (1600 * 1600)},
			// Slot time: A 8,100 seconds, B 3,300.
			SlotHours: &ConcentrationShare{TopItemID: evItemA, TopShare: 8100 / slotSeconds,
				HHI: (8100*8100 + 3300*3300) / (slotSeconds * slotSeconds)},
		},
	}
	if !economicsEqual(e, want) {
		t.Errorf("economics:\n got %s\nwant %s", jsonOf(t, e), jsonOf(t, want))
	}
}

// TestEconomicsUnrealizedAppreciationIsNotSold: a later 130 ask marks A's
// held units above their 100 cost under --holding-mark ask. That gain moves
// valuation-inclusive profit and nothing realized; with no mark it is
// unknown, not zero.
func TestEconomicsUnrealizedAppreciationIsNotSold(t *testing.T) {
	appreciated := evBucket{DT: 11000, Ask: 130, AskVol: 10}
	bid := hdEconomics(t, MarkBid, appreciated)
	ask := hdEconomics(t, MarkAsk, appreciated)
	none := hdEconomics(t, MarkNone, appreciated)

	// 130 less 2 gp Tax, for 2 units costing 100 each.
	gain := int64(2*128 - 200)
	if ask.Terminal.UnrealizedGP == nil || *ask.Terminal.UnrealizedGP != gain {
		t.Fatalf("ask unrealized = %v, want +%d", deref(ask.Terminal.UnrealizedGP), gain)
	}
	if v := ask.ValuationInclusiveProfitGP; v == nil || *v != 112+float64(gain) {
		t.Errorf("ask valuation-inclusive profit = %v, want %d", v, 112+gain)
	}
	if none.ValuationInclusiveProfitGP != nil || none.Terminal.UnrealizedGP != nil || none.Terminal.UnvaluedUnits != 2 {
		t.Errorf("none: valuation-inclusive %v unrealized %v unvalued %d, want unknown with 2 unvalued units",
			none.ValuationInclusiveProfitGP, deref(none.Terminal.UnrealizedGP), none.Terminal.UnvaluedUnits)
	}
	for name, e := range map[string]Economics{"ask": ask, "none": none} {
		if e.SoldProfitGP != 112 || !reflect.DeepEqual(e.RealizedGPPerSlotHour, bid.RealizedGPPerSlotHour) ||
			!reflect.DeepEqual(e.Losses, bid.Losses) || e.CapitalGPHours != bid.CapitalGPHours {
			t.Errorf("%s: the mark moved realized economics: %s vs bid %s", name, jsonOf(t, e), jsonOf(t, bid))
		}
	}
}

// TestEconomicsNoBuyHasNoSellOccupancy: a buy that never fills, under
// manual revisits, holds its slot from +0 until the +4500 revisit collects
// it and never creates a sell, so its trade's whole occupancy is 4,500
// seconds. Nothing sold over a real denominator is a rate of zero, which is
// available.
func TestEconomicsNoBuyHasNoSellOccupancy(t *testing.T) {
	a := evItem(evItemA, "A", evQuietAsks(300, 600, 2100, 3000))
	r := newReplayState(evCfg(1000, 1), rvGrid(t, evT0))
	if err := r.openTrade(evT0, &a, evQuote()); err != nil {
		t.Fatal(err)
	}
	rvDrain(t, r, r.boundaryTS)
	e := r.economics(r.closeBoundary())
	if got, want := e.OccupiedSlotHours, 4500.0/3600; got != want {
		t.Errorf("occupied = %v h, want %v h: the buy until its Departure, and no sell", got, want)
	}
	if e.RealizedGPPerSlotHour == nil || *e.RealizedGPPerSlotHour != 0 {
		t.Errorf("realized gp/slot-hr = %v, want 0 over 1.25 occupied hours", e.RealizedGPPerSlotHour)
	}
	if got, want := e.AvailableSlotHours, 8100.0/3600; got != want {
		t.Errorf("available = %v h, want %v h (1 slot, +0 to the +8100 cutoff)", got, want)
	}
	// The 1,000 gp order is reserved, then uncollected, until +4500.
	if got, want := e.CapitalGPHours, 1000*4500.0/3600; got != want {
		t.Errorf("capital-time = %v gp-h, want %v", got, want)
	}
}

// TestEconomicsNoOfferIsUnavailable: a replay that placed nothing has no
// occupied Slot-hours, so its realized gp/slot-hr is unavailable -- null in
// the JSON, never 0 -- while its available Slot-hours are still the fixed
// period's, all of them idle.
func TestEconomicsNoOfferIsUnavailable(t *testing.T) {
	r := newReplayState(evCfg(1000, 2), rvGrid(t, evT0))
	rvDrain(t, r, r.boundaryTS)
	e := r.economics(r.closeBoundary())
	want := Economics{Version: EconomicsVersion, PeriodStartTS: evT0, PeriodEndTS: rvCutoff, Slots: 2,
		ValuationInclusiveProfitGP: ptr(0.0), Mark: MarkBid, Terminal: TerminalInventory{UnrealizedGP: ptr(int64(0))},
		AvailableSlotHours: 2 * 8100.0 / 3600, IdleSlotHours: 2 * 8100.0 / 3600,
		Losses: LossTail{WorstCycleGP: ptr(0.0)}}
	if !economicsEqual(e, want) {
		t.Errorf("economics:\n got %s\nwant %s", jsonOf(t, e), jsonOf(t, want))
	}
	raw := jsonOf(t, e)
	for _, field := range []string{`"realized_gp_per_slot_hour":null`, `"version":1`} {
		if !strings.Contains(raw, field) {
			t.Errorf("JSON lacks %s: %s", field, raw)
		}
	}
}

// TestEconomicsCountsOffersAwaitingDeparture: revisit_test.go's buy that
// completes and is never collected before the +1800 cutoff holds its slot
// for the whole period. Its occupancy is counted through the cutoff, and it
// is reported as an Offer without a Departure rather than given one.
func TestEconomicsCountsOffersAwaitingDeparture(t *testing.T) {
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
	e := r.economics(r.closeBoundary())
	if e.OccupiedSlotHours != 0.5 || e.AvailableSlotHours != 0.5 || e.IdleSlotHours != 0 {
		t.Errorf("occupied %v of %v h, idle %v; want the whole half hour occupied", e.OccupiedSlotHours, e.AvailableSlotHours, e.IdleSlotHours)
	}
	if e.UndepartedOffers != 1 || e.UndepartedSlotHours != 0.5 {
		t.Errorf("undeparted = %d Offers for %v h, want 1 for 0.5 h", e.UndepartedOffers, e.UndepartedSlotHours)
	}
	// 10 units cost 1,000 and mark at 100 less 2 gp Tax.
	if v := e.ValuationInclusiveProfitGP; e.SoldProfitGP != 0 || v == nil || *v != -20 {
		t.Errorf("sold %v, valuation-inclusive %v; want 0 and -20", e.SoldProfitGP, v)
	}
}

// TestEconomicsLossTail: zero-delay, two slots. A sells all 10 at a profit
// of 8 each. B buys 10 at 100 and its sell never fills, so a liquidation at
// its Departure offers them at its last bid, 90 (Tax 1): 10 * (89 - 100) =
// -110. B's sale lands in the second cycle.
func TestEconomicsLossTail(t *testing.T) {
	a := evItem(evItemA, "A", []evBucket{{DT: 300, Bid: 100, BidVol: 100}, {DT: 600, Ask: 110, AskVol: 100}})
	b := evItem(evItemB, "B", []evBucket{
		{DT: 300, Bid: 100, BidVol: 100}, {DT: 1200, Bid: 90, BidVol: 5},
		{DT: 2400, Ask: 95, AskVol: 100},
	})
	sched := Schedule{Decisions: []int64{evT0, evT0 + 1800}, CutoffTS: evT0 + 5400,
		Liquidation: &LiquidationSchedule{AtTS: evT0 + 2100, WindowSeconds: 1800}}
	grid, err := controlledGrid(sched, evT0-int64(evaluate.LookbackHours*3600), sched.CutoffTS, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := newReplayState(evCfg(2000, 2), grid)
	for _, it := range []*itemSeries{&a, &b} {
		if err := r.openTrade(evT0, it, evQuote()); err != nil {
			t.Fatal(err)
		}
	}
	rvDrain(t, r, r.boundaryTS)
	e := r.economics(r.closeBoundary())
	want := LossTail{LosingTrades: 1, LossGP: -110, WorstTradeGP: ptr(-110.0), WorstCycleGP: ptr(-110.0), MaxDrawdownGP: 110}
	if !reflect.DeepEqual(e.Losses, want) {
		t.Errorf("losses = %s, want %s", jsonOf(t, e.Losses), jsonOf(t, want))
	}
	if e.SoldProfitGP != 80-110 {
		t.Errorf("sold profit = %v, want -30", e.SoldProfitGP)
	}
}

// A liquidation's sell window the collector did not fully cover bounds the
// report even when every selected Offer's own windows are complete.
func TestEconomicsEvidenceCountsLiquidationWindows(t *testing.T) {
	for _, tc := range []struct {
		name string
		gap  bool
		want OutcomeEvidence
	}{{"covered", false, EvidenceComplete}, {"gap in liquidation window", true, EvidenceBounded}} {
		t.Run(tc.name, func(t *testing.T) {
			a := evItem(evItemA, "A", []evBucket{{DT: 300, Bid: 100, BidVol: 100}, {DT: 600, Ask: 110, AskVol: 100}})
			b := evItem(evItemB, "B", []evBucket{
				{DT: 300, Bid: 100, BidVol: 100}, {DT: 1200, Bid: 90, BidVol: 5},
				{DT: 2400, Ask: 95, AskVol: 100},
			})
			sched := Schedule{Decisions: []int64{evT0, evT0 + 1800}, CutoffTS: evT0 + 5400,
				Liquidation: &LiquidationSchedule{AtTS: evT0 + 2100, WindowSeconds: 1800}}
			grid, err := controlledGrid(sched, evT0-int64(evaluate.LookbackHours*3600), sched.CutoffTS, nil)
			if err != nil {
				t.Fatal(err)
			}
			r := newReplayState(evCfg(2000, 2), grid)
			r.collected = map[int64]struct{}{}
			for ts := evT0; ts <= sched.CutoffTS+bucketSeconds5m; ts += bucketSeconds5m {
				r.collected[ts] = struct{}{}
			}
			if tc.gap {
				delete(r.collected, evT0+2400)
			}
			for _, it := range []*itemSeries{&a, &b} {
				if err := r.openTrade(evT0, it, evQuote()); err != nil {
					t.Fatal(err)
				}
			}
			rvDrain(t, r, r.boundaryTS)
			r.finishEvidence()
			for _, tr := range r.trades {
				if tc.gap && tr.evidence != EvidenceComplete {
					t.Fatalf("trade %d evidence = %v; the gap must lie only in the liquidation window", tr.item.Meta.ID, tr.evidence)
				}
			}
			e := r.economics(r.closeBoundary())
			if e.Evidence != tc.want {
				t.Errorf("evidence = %q, want %q", e.Evidence, tc.want)
			}
		})
	}
}

// economicsEqual compares two contracts, allowing float rounding in the
// derived hours and ratios.
func economicsEqual(a, b Economics) bool {
	near := func(x, y float64) bool { return math.Abs(x-y) <= 1e-9*math.Max(1, math.Abs(y)) }
	nearPtr := func(x, y *float64) bool { return (x == nil) == (y == nil) && (x == nil || near(*x, *y)) }
	shares := func(x, y *ConcentrationShare) bool {
		return (x == nil) == (y == nil) && (x == nil || x.TopItemID == y.TopItemID && near(x.TopShare, y.TopShare) && near(x.HHI, y.HHI))
	}
	if !near(a.OccupiedSlotHours, b.OccupiedSlotHours) || !near(a.AvailableSlotHours, b.AvailableSlotHours) ||
		!near(a.IdleSlotHours, b.IdleSlotHours) || !near(a.CapitalGPHours, b.CapitalGPHours) ||
		!near(a.UndepartedSlotHours, b.UndepartedSlotHours) ||
		!nearPtr(a.RealizedGPPerSlotHour, b.RealizedGPPerSlotHour) ||
		!nearPtr(a.ValuationInclusiveProfitGP, b.ValuationInclusiveProfitGP) ||
		!shares(a.Concentration.SpentGP, b.Concentration.SpentGP) ||
		!shares(a.Concentration.SlotHours, b.Concentration.SlotHours) {
		return false
	}
	a.OccupiedSlotHours, a.AvailableSlotHours, a.IdleSlotHours, a.CapitalGPHours, a.UndepartedSlotHours = 0, 0, 0, 0, 0
	b.OccupiedSlotHours, b.AvailableSlotHours, b.IdleSlotHours, b.CapitalGPHours, b.UndepartedSlotHours = 0, 0, 0, 0, 0
	a.RealizedGPPerSlotHour, a.ValuationInclusiveProfitGP, b.RealizedGPPerSlotHour, b.ValuationInclusiveProfitGP = nil, nil, nil, nil
	a.Concentration.SpentGP, a.Concentration.SlotHours, b.Concentration.SpentGP, b.Concentration.SlotHours = nil, nil, nil, nil
	return reflect.DeepEqual(a, b)
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
