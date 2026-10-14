package matching

import (
	"errors"
	"math"
	"strconv"
	"testing"
	"time"
)

// nyc is the zone most timeseries tests bucket days in. It differs from
// time.Local, which TestMain sets to UTC+14.
var nyc = mustZone("America/New_York")

func mustZone(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

// localMsFull returns epoch ms for a wall-clock datetime in nyc.
func localMsFull(y int, mo, d, h, mi, s int) int64 {
	return zoneMs(nyc, y, mo, d, h, mi, s)
}

// zoneMs returns epoch ms for a wall-clock datetime in loc.
func zoneMs(loc *time.Location, y int, mo, d, h, mi, s int) int64 {
	return time.Date(y, time.Month(mo), d, h, mi, s, 0, loc).UnixMilli()
}

// offerRow builds one OfferRow with sensible defaults, so test scenarios
// stay terse. completedAtMs == math.MinInt64 is this helper's "nil"
// sentinel, since Go has no way to express a default of "no value" for a
// required positional int64 parameter.
const noTime = math.MinInt64

func offerRow(uuid string, isBuy bool, price, qtyFilled int64, state string, completedAtMs int64, opts ...func(*OfferRow)) OfferRow {
	o := OfferRow{
		UUID: uuid, ItemID: 1, ItemName: "Item", IsBuy: isBuy,
		Price: price, QtyFilled: qtyFilled, State: state,
	}
	if completedAtMs != noTime {
		v := completedAtMs
		o.CompletedAtMs = &v
	}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

func withItem(id int, name string) func(*OfferRow) {
	return func(o *OfferRow) { o.ItemID = id; o.ItemName = name }
}

func withPosted(ms int64) func(*OfferRow) {
	return func(o *OfferRow) { v := ms; o.PostedAtMs = &v }
}

func withSpent(v int64) func(*OfferRow) {
	return func(o *OfferRow) { o.Spent = int64p(v) }
}

func int64p(v int64) *int64 { return &v }

// -- GE tax --------------------------------------------------------------

func TestSellTaxPerUnit(t *testing.T) {
	cases := []struct {
		name   string
		price  int64
		itemID int
		want   int64
	}{
		{"basic 2pct floored", 808500, -1, 16170},
		{"floor rounds down", 825454, -1, 16509},
		{"price 49 no tax", 49, -1, 0},
		{"price 50 taxed", 50, -1, 1},
		{"price 1 below boundary", 1, -1, 0},
		{"price 6 below boundary (fire rune)", 6, -1, 0},
		{"5m cap", 300_000_000, -1, 5_000_000},
		{"just under cap", 249_999_999, -1, 4_999_999},
		{"exempt bond", 1000, 13190, 0},
		{"exempt mind rune", 1000, 558, 0},
		{"non-exempt rune dart", 206, 811, 4},
		{"default item id never exempt", 1000, -1, 20},
		{"mithril ore anchor", 160, -1, 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := SellTaxPerUnit(c.price, c.itemID); got != c.want {
				t.Errorf("SellTaxPerUnit(%d, %d) = %d, want %d", c.price, c.itemID, got, c.want)
			}
		})
	}
}

func TestTaxRulesConfigDrivenExemption(t *testing.T) {
	rules := TaxRules{
		TaxRate: DefaultTaxRules.TaxRate, TaxCapPerItem: DefaultTaxRules.TaxCapPerItem,
		TaxMinPrice: DefaultTaxRules.TaxMinPrice, ExemptIDs: map[int]struct{}{999: {}},
	}
	if got := rules.PerUnit(1000, 999); got != 0 {
		t.Errorf("exempt custom id: got %d, want 0", got)
	}
	if got := rules.PerUnit(1000, 998); got != 20 {
		t.Errorf("non-exempt custom rules: got %d, want 20", got)
	}
}

// -- Basic matching (TestBasicMatching) ---------------------------------

func TestSingleBuySingleSell(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 10, "BOUGHT", 1000),
		offerRow("s1", false, 150, 10, "SOLD", 2000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 1 {
		t.Fatalf("len(lots) = %d, want 1", len(r.Lots))
	}
	lot := r.Lots[0]
	if lot.Qty != 10 || lot.BuyPrice != 100 || lot.SellPrice != 150 {
		t.Fatalf("lot = %+v", lot)
	}
	if lot.BuyCost() != 1000 {
		t.Errorf("buy_cost = %d, want 1000", lot.BuyCost())
	}
	if lot.Tax() != 30 {
		t.Errorf("tax = %d, want 30", lot.Tax())
	}
	if want := int64(150*10 - 30 - 1000); lot.Profit() != want {
		t.Errorf("profit = %d, want %d", lot.Profit(), want)
	}
	if len(r.UnmatchedBuys) != 0 || len(r.UnmatchedSells) != 0 {
		t.Errorf("expected no unmatched, got buys=%+v sells=%+v", r.UnmatchedBuys, r.UnmatchedSells)
	}
}

func TestSellBeforeAnyBuyIsUnmatched(t *testing.T) {
	offers := []OfferRow{
		offerRow("s1", false, 150, 5, "SOLD", 1000),
		offerRow("b1", true, 100, 5, "BOUGHT", 2000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 0 {
		t.Fatalf("expected no lots, got %+v", r.Lots)
	}
	if len(r.UnmatchedSells) != 1 || r.UnmatchedSells[0].Qty != 5 {
		t.Fatalf("unmatched sells = %+v", r.UnmatchedSells)
	}
	if len(r.UnmatchedBuys) != 1 || r.UnmatchedBuys[0].Qty != 5 {
		t.Fatalf("unmatched buys = %+v", r.UnmatchedBuys)
	}
}

func TestSellOnlyItemYieldsNoLots(t *testing.T) {
	offers := []OfferRow{offerRow("s1", false, 150, 5, "SOLD", 1000)}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 0 || len(r.UnmatchedSells) != 1 {
		t.Fatalf("r = %+v", r)
	}
}

func TestBuyOnlyItemYieldsNoLots(t *testing.T) {
	offers := []OfferRow{offerRow("b1", true, 100, 5, "BOUGHT", 1000)}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 0 || len(r.UnmatchedBuys) != 1 || r.UnmatchedBuys[0].Qty != 5 {
		t.Fatalf("r = %+v", r)
	}
}

// -- Participation rules (TestParticipation) ----------------------------

func TestInFlightExcluded(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 10, "BOUGHT", 1000),
		offerRow("s_flight", false, 150, 5, "SELLING", 2000),
		offerRow("b_flight", true, 100, 5, "BUYING", 500),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 0 {
		t.Fatalf("expected no lots, got %+v", r.Lots)
	}
	if len(r.UnmatchedBuys) != 1 || r.UnmatchedBuys[0].Qty != 10 {
		t.Fatalf("unmatched buys = %+v", r.UnmatchedBuys)
	}
}

func TestZeroFillCancelExcluded(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 10, "BOUGHT", 1000),
		offerRow("s_zero", false, 150, 0, "CANCELLED_SELL", 2000),
		offerRow("s1", false, 150, 10, "SOLD", 3000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 1 || r.Lots[0].Qty != 10 {
		t.Fatalf("r.Lots = %+v", r.Lots)
	}
}

func TestCancelledWithFillParticipates(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 6, "CANCELLED_BUY", 1000),
		offerRow("s1", false, 150, 6, "SOLD", 2000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 1 || r.Lots[0].Qty != 6 || r.Lots[0].BuyPrice != 100 {
		t.Fatalf("r.Lots = %+v", r.Lots)
	}
}

func TestCancelledSellWithFillParticipates(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 10, "BOUGHT", 1000),
		offerRow("s1", false, 150, 4, "CANCELLED_SELL", 2000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 1 || r.Lots[0].Qty != 4 {
		t.Fatalf("r.Lots = %+v", r.Lots)
	}
	if len(r.UnmatchedBuys) != 1 || r.UnmatchedBuys[0].Qty != 6 {
		t.Fatalf("r.UnmatchedBuys = %+v", r.UnmatchedBuys)
	}
}

// -- Quantity splits (TestQuantitySplits) -------------------------------

func TestOneBuySplitsAcrossTwoSells(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 10, "BOUGHT", 1000, withSpent(1001)),
		offerRow("s1", false, 150, 4, "SOLD", 2000),
		offerRow("s2", false, 160, 6, "SOLD", 3000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 2 {
		t.Fatalf("len(lots) = %d, want 2: %+v", len(r.Lots), r.Lots)
	}
	got := map[int64]bool{r.Lots[0].Qty: true, r.Lots[1].Qty: true}
	if !got[4] || !got[6] {
		t.Fatalf("lot qtys = %+v, want {4,6}", got)
	}
	var cost int64
	for _, lot := range r.Lots {
		if lot.BuyPrice != 100 {
			t.Errorf("rounded display buy price = %d, want 100", lot.BuyPrice)
		}
		cost += lot.BuyCost()
	}
	if cost != 1001 {
		t.Errorf("split exact buy cost = %d, want 1001", cost)
	}
	if len(r.UnmatchedBuys) != 0 || len(r.UnmatchedSells) != 0 {
		t.Fatalf("expected fully matched, got buys=%+v sells=%+v", r.UnmatchedBuys, r.UnmatchedSells)
	}
}

// -- Time ordering (TestTimeOrdering) ------------------------------------

func TestSellOnlyMatchesEarlierBuys(t *testing.T) {
	offers := []OfferRow{
		offerRow("b_early", true, 100, 5, "BOUGHT", 1000),
		offerRow("s1", false, 150, 10, "SOLD", 1500),
		offerRow("b_late", true, 100, 5, "BOUGHT", 2000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	var lotQty int64
	for _, l := range r.Lots {
		lotQty += l.Qty
	}
	if lotQty != 5 {
		t.Errorf("matched qty = %d, want 5", lotQty)
	}
	var sellRemaining int64
	for _, u := range r.UnmatchedSells {
		sellRemaining += u.Qty
	}
	if sellRemaining != 5 {
		t.Errorf("unmatched sell qty = %d, want 5", sellRemaining)
	}
	var buyRemaining int64
	for _, u := range r.UnmatchedBuys {
		buyRemaining += u.Qty
	}
	if buyRemaining != 5 {
		t.Errorf("unmatched buy qty = %d, want 5", buyRemaining)
	}
	if len(r.UnmatchedBuys) != 1 || r.UnmatchedBuys[0].UUID != "b_late" {
		t.Errorf("unmatched buys = %+v, want b_late", r.UnmatchedBuys)
	}
}

// TestSellStrictlyBeforeAnyBuyYieldsZeroLots is the "sell at 1000, buy at
// 2000" case the e2e suite and the parent task both call out
// explicitly: the time gate must produce ZERO lots, not silently zip
// independently-sorted buy/sell lists together.
func TestSellStrictlyBeforeAnyBuyYieldsZeroLots(t *testing.T) {
	offers := []OfferRow{
		offerRow("s1", false, 100, 5, "SOLD", 1000),
		offerRow("b1", true, 50, 5, "BOUGHT", 2000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 0 {
		t.Fatalf("expected zero lots for a sell that completed before the only buy, got %+v", r.Lots)
	}
}

func TestFIFOOldestBuyFirst(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", 1000),
		offerRow("b2", true, 200, 5, "BOUGHT", 1500),
		offerRow("s1", false, 300, 5, "SOLD", 2000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 1 || r.Lots[0].BuyUUID != "b1" || r.Lots[0].BuyPrice != 100 {
		t.Fatalf("r.Lots = %+v", r.Lots)
	}
	if len(r.UnmatchedBuys) != 1 || r.UnmatchedBuys[0].UUID != "b2" {
		t.Fatalf("r.UnmatchedBuys = %+v", r.UnmatchedBuys)
	}
}

// TestPartiallyFilledBuyingStateNeverParticipates isolates the STATE check
// from the qty_filled>0 check: a BUYING row with qty_filled=4 and a real
// completed_at_ms would sort into FIFO if only the timestamp/qty mattered.
// A sell of 14 that would exactly consume 10 (real) + 4 (in-flight) if the
// state filter were missing must instead leave 4 unmatched.
func TestPartiallyFilledBuyingStateNeverParticipates(t *testing.T) {
	offers := []OfferRow{
		offerRow("buy-full", true, 50, 10, "BOUGHT", 1000, withItem(7, "Uncut sapphire")),
		offerRow("buy-partial", true, 55, 4, "BUYING", 1500, withItem(7, "Uncut sapphire")),
		offerRow("sell", false, 80, 14, "SOLD", 2000, withItem(7, "Uncut sapphire")),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 1 || r.Lots[0].Qty != 10 {
		t.Fatalf("expected exactly one 10-qty lot, got %+v", r.Lots)
	}
	if r.Lots[0].BuyPrice != 50 {
		t.Errorf("lot must be sourced from the BOUGHT row (price 50), got price %d", r.Lots[0].BuyPrice)
	}
	if len(r.UnmatchedSells) != 1 || r.UnmatchedSells[0].Qty != 4 {
		t.Fatalf("expected 4 leftover unmatched sell qty, got %+v", r.UnmatchedSells)
	}
}

// -- Standing time (TestStandingTime) ------------------------------------

func TestStandingTimeComputed(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", 1000, withPosted(500)),
		offerRow("s1", false, 150, 5, "SOLD", 3000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	standing := r.Lots[0].StandingMs()
	if standing == nil || *standing != 3000-500 {
		t.Fatalf("standing_ms = %v, want %d", standing, 3000-500)
	}
}

func TestStandingTimeNoneWhenPostedUnknown(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", 1000),
		offerRow("s1", false, 150, 5, "SOLD", 3000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if standing := r.Lots[0].StandingMs(); standing != nil {
		t.Fatalf("standing_ms = %v, want nil", *standing)
	}
}

func TestStandingTimeNoneNotNegative(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", 1000, withPosted(5000)),
		offerRow("s1", false, 150, 5, "SOLD", 3000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if standing := r.Lots[0].StandingMs(); standing != nil {
		t.Fatalf("standing_ms = %v, want nil (negative delta)", *standing)
	}
}

// -- Cross-contamination (TestCrossContamination) ------------------------

func TestExtraSellsBecomeUnmatchedIncome(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", 1000),
		offerRow("s1", false, 150, 8, "SOLD", 2000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	var matched int64
	for _, l := range r.Lots {
		matched += l.Qty
	}
	if matched != 5 {
		t.Errorf("matched qty = %d, want 5", matched)
	}
	var unmatchedSellQty int64
	for _, u := range r.UnmatchedSells {
		unmatchedSellQty += u.Qty
	}
	if unmatchedSellQty != 3 {
		t.Errorf("unmatched sell qty = %d, want 3", unmatchedSellQty)
	}
	if len(r.UnmatchedBuys) != 0 {
		t.Errorf("unmatched buys = %+v, want none", r.UnmatchedBuys)
	}
}

// -- Overrides extension point (TestExcludedUuids) ------------------------

func TestExcludedBuyDropsFromPool(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", 1000),
		offerRow("s1", false, 150, 5, "SOLD", 2000),
	}
	r := MatchOffers(offers, toSet([]string{"b1"}), nil, DefaultTaxRules)
	if len(r.Lots) != 0 {
		t.Fatalf("expected no lots, got %+v", r.Lots)
	}
	if len(r.UnmatchedSells) != 1 {
		t.Fatalf("expected 1 unmatched sell, got %+v", r.UnmatchedSells)
	}
}

// -- Range filter + summarize (TestRangeAndSummary) -----------------------

func TestFilterLotsBySellCompletion(t *testing.T) {
	lots := []MatchedLot{
		{ItemID: 1, ItemName: "X", Qty: 5, BuyPrice: 100, SellPrice: 150, SellCompletedAtMs: 1000, BuyUUID: "b", SellUUID: "s"},
		{ItemID: 1, ItemName: "X", Qty: 5, BuyPrice: 100, SellPrice: 150, SellCompletedAtMs: 5000, BuyUUID: "b", SellUUID: "s"},
	}
	kept := FilterLots(lots, nil, int64p(2000), nil)
	if len(kept) != 1 || kept[0].SellCompletedAtMs != 5000 {
		t.Fatalf("kept = %+v", kept)
	}
}

func TestSummarizeTotals(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 10, "BOUGHT", 1000, withItem(1, "A")),
		offerRow("s1", false, 150, 10, "SOLD", 2000, withItem(1, "A")),
		offerRow("b2", true, 50, 4, "BOUGHT", 1000, withItem(2, "B")),
		offerRow("s2", false, 80, 4, "SOLD", 2000, withItem(2, "B")),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	s := Summarize(r.Lots)
	if len(s.Items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(s.Items))
	}
	var wantProfit int64
	for _, l := range r.Lots {
		wantProfit += l.Profit()
	}
	if s.Totals.Profit != wantProfit {
		t.Errorf("totals.profit = %d, want %d", s.Totals.Profit, wantProfit)
	}
	if s.Totals.Qty != 14 {
		t.Errorf("totals.qty = %d, want 14", s.Totals.Qty)
	}
	if s.Items[0].Profit < s.Items[1].Profit {
		t.Errorf("items not sorted by profit desc: %+v", s.Items)
	}
}

// -- Unknown completion time (TestUnknownCompletion) -----------------------

func TestNoneCompletedBuyIsUnmatchedWithReason(t *testing.T) {
	offers := []OfferRow{
		offerRow("b_none", true, 100, 5, "BOUGHT", noTime),
		offerRow("s1", false, 150, 5, "SOLD", 2000),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 0 {
		t.Fatalf("expected no lots, got %+v", r.Lots)
	}
	if len(r.UnmatchedSells) != 1 {
		t.Fatalf("expected 1 unmatched sell, got %+v", r.UnmatchedSells)
	}
	if len(r.UnmatchedBuys) != 1 || r.UnmatchedBuys[0].UUID != "b_none" || r.UnmatchedBuys[0].Reason != "unknown_completion" {
		t.Fatalf("unmatched buys = %+v", r.UnmatchedBuys)
	}
}

func TestNoneCompletedSellIsUnmatchedWithReason(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", 1000),
		offerRow("s_none", false, 150, 5, "SOLD", noTime),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 0 {
		t.Fatalf("expected no lots, got %+v", r.Lots)
	}
	if r.UnmatchedBuys[0].UUID != "b1" {
		t.Fatalf("unmatched buys = %+v", r.UnmatchedBuys)
	}
	if r.UnmatchedSells[0].UUID != "s_none" || r.UnmatchedSells[0].Reason != "unknown_completion" {
		t.Fatalf("unmatched sells = %+v", r.UnmatchedSells)
	}
}

func TestKnownCompletionPairsNormally(t *testing.T) {
	offers := []OfferRow{
		offerRow("b_none", true, 100, 5, "BOUGHT", noTime),
		offerRow("s_none", false, 150, 5, "SOLD", noTime),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.Lots) != 0 {
		t.Fatalf("expected no lots, got %+v", r.Lots)
	}
	for _, u := range append(append([]Unmatched{}, r.UnmatchedBuys...), r.UnmatchedSells...) {
		if u.Reason != "unknown_completion" {
			t.Errorf("reason = %q, want unknown_completion: %+v", u.Reason, u)
		}
	}
}

// -- force_flip (TestForceFlip) -------------------------------------------

func TestForceFlipReadmitsUnknownCompletionBuy(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", noTime, withPosted(1000)),
		offerRow("s1", false, 200, 5, "SOLD", 2000),
	}
	base := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(base.Lots) != 0 {
		t.Fatalf("without force: expected no lots, got %+v", base.Lots)
	}
	if base.UnmatchedBuys[0].Reason != "unknown_completion" {
		t.Fatalf("unmatched buys = %+v", base.UnmatchedBuys)
	}

	r := MatchOffers(offers, nil, toSet([]string{"b1"}), DefaultTaxRules)
	if len(r.Lots) != 1 {
		t.Fatalf("with force: expected 1 lot, got %+v", r.Lots)
	}
	lot := r.Lots[0]
	if lot.BuyUUID != "b1" || lot.SellUUID != "s1" {
		t.Fatalf("lot = %+v", lot)
	}
	if lot.BuyPrice != 100 || lot.SellPrice != 200 {
		t.Fatalf("lot prices = %+v", lot)
	}
	for _, u := range r.UnmatchedBuys {
		if u.Reason == "unknown_completion" {
			t.Errorf("unexpected leftover unknown_completion buy: %+v", u)
		}
	}
}

func TestForceFlipWithoutPostedTimeStaysExcluded(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", noTime),
		offerRow("s1", false, 200, 5, "SOLD", 2000),
	}
	r := MatchOffers(offers, nil, toSet([]string{"b1"}), DefaultTaxRules)
	if len(r.Lots) != 0 {
		t.Fatalf("expected no lots, got %+v", r.Lots)
	}
	if r.UnmatchedBuys[0].UUID != "b1" || r.UnmatchedBuys[0].Reason != "unknown_completion" {
		t.Fatalf("unmatched buys = %+v", r.UnmatchedBuys)
	}
}

func TestForceFlipOnCompletedOfferIsNoop(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", 1000),
		offerRow("s1", false, 200, 5, "SOLD", 2000),
	}
	base := MatchOffers(offers, nil, nil, DefaultTaxRules)
	forced := MatchOffers(offers, nil, toSet([]string{"b1"}), DefaultTaxRules)
	if len(base.Lots) != 1 || len(forced.Lots) != 1 {
		t.Fatalf("base=%+v forced=%+v", base.Lots, forced.Lots)
	}
	if base.Lots[0].Profit() != forced.Lots[0].Profit() {
		t.Errorf("profit differs: base=%d forced=%d", base.Lots[0].Profit(), forced.Lots[0].Profit())
	}
}

func TestNotFlipBeatsForceFlip(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", noTime, withPosted(1000)),
		offerRow("s1", false, 200, 5, "SOLD", 2000),
	}
	r := MatchOffers(offers, toSet([]string{"b1"}), toSet([]string{"b1"}), DefaultTaxRules)
	if len(r.Lots) != 0 {
		t.Fatalf("expected no lots, got %+v", r.Lots)
	}
	found := false
	for _, u := range r.UnmatchedBuys {
		if u.UUID == "b1" && u.Reason == "not_flip" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected b1 unmatched with reason not_flip, got %+v", r.UnmatchedBuys)
	}
}

// -- not_flip x unknown-completion intersection ----------------------------

func TestOfferLandsInUnmatchedExactlyOnce(t *testing.T) {
	offers := []OfferRow{
		offerRow("b_both", true, 100, 5, "BOUGHT", noTime, withItem(1, "Item")),
		offerRow("b1", true, 100, 5, "BOUGHT", 1000, withItem(2, "Item")),
		offerRow("s1", false, 200, 5, "SOLD", 2000, withItem(2, "Item")),
	}
	r := MatchOffers(offers, toSet([]string{"b_both"}), nil, DefaultTaxRules)
	var bBoth []Unmatched
	for _, u := range r.UnmatchedBuys {
		if u.UUID == "b_both" {
			bBoth = append(bBoth, u)
		}
	}
	if len(bBoth) != 1 {
		t.Fatalf("b_both appears %d times, want 1: %+v", len(bBoth), bBoth)
	}
	if bBoth[0].Reason != "not_flip" {
		t.Errorf("reason = %q, want not_flip", bBoth[0].Reason)
	}
	if len(r.Lots) != 1 || r.Lots[0].ItemID != 2 {
		t.Fatalf("expected 1 real flip on item 2, got %+v", r.Lots)
	}
}

func TestTimeseriesConsistencyInvariantHolds(t *testing.T) {
	localMs := func(y int, mo, d, h int) int64 { return localMsHelper(y, mo, d, h) }
	offers := []OfferRow{
		offerRow("b_both", true, 100, 5, "BOUGHT", noTime, withItem(1, "Item")),
		offerRow("b1", true, 100, 5, "BOUGHT", localMs(2026, 8, 1, 10), withItem(2, "Item")),
		offerRow("s1", false, 200, 5, "SOLD", localMs(2026, 8, 1, 12), withItem(2, "Item")),
	}
	r := MatchOffers(offers, toSet([]string{"b_both"}), nil, DefaultTaxRules)
	ts := mustBuildTimeseries(t, r.Lots, r.UnmatchedBuys, r.UnmatchedSells, nil, nil, nyc, DefaultTaxRules)

	var seriesProfit, lotProfit int64
	for _, d := range ts.Days {
		seriesProfit += d.FlipProfit
	}
	for _, l := range r.Lots {
		lotProfit += l.Profit()
	}
	if seriesProfit != lotProfit {
		t.Errorf("series flip profit = %d, want %d", seriesProfit, lotProfit)
	}
	if ts.UnrecognizedSpend != 500 {
		t.Errorf("unrecognized_spend = %d, want 500", ts.UnrecognizedSpend)
	}
	var daySpend int64
	for _, d := range ts.Days {
		daySpend += d.NonFlipSpend
	}
	if daySpend != 0 {
		t.Errorf("day non_flip_spend total = %d, want 0", daySpend)
	}
}

// -- Config-driven tax threading (TestTaxThreading) -------------------------

func TestMatchOffersUsesCustomTaxRules(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 10, "BOUGHT", 1000, withItem(42, "Item")),
		offerRow("s1", false, 150, 10, "SOLD", 2000, withItem(42, "Item")),
	}
	rules := TaxRules{
		TaxRate: DefaultTaxRules.TaxRate, TaxCapPerItem: DefaultTaxRules.TaxCapPerItem,
		TaxMinPrice: DefaultTaxRules.TaxMinPrice, ExemptIDs: map[int]struct{}{42: {}},
	}
	r := MatchOffers(offers, nil, nil, rules)
	if r.Lots[0].Tax() != 0 {
		t.Errorf("tax = %d, want 0 (exempt via custom rules)", r.Lots[0].Tax())
	}
	if want := int64(150*10 - 100*10); r.Lots[0].Profit() != want {
		t.Errorf("profit = %d, want %d", r.Lots[0].Profit(), want)
	}
}

// -- FilterLots (TestFilterLots) --------------------------------------------

func testLots() []MatchedLot {
	return []MatchedLot{
		{ItemID: 1, ItemName: "Fire rune", Qty: 5, BuyPrice: 4, SellPrice: 6, SellCompletedAtMs: 1000, BuyUUID: "b", SellUUID: "s"},
		{ItemID: 2, ItemName: "Mithril ore", Qty: 5, BuyPrice: 150, SellPrice: 160, SellCompletedAtMs: 5000, BuyUUID: "b", SellUUID: "s"},
	}
}

func TestFilterLotsItemIsExactName(t *testing.T) {
	item := "Mithril ore"
	kept := FilterLots(testLots(), &item, nil, nil)
	if len(kept) != 1 || kept[0].ItemID != 2 {
		t.Fatalf("kept = %+v", kept)
	}
}

// The old lookup accepted a case-insensitive substring, a numeric item id,
// and surrounding whitespace; the contract is an exact name, so each of
// those now selects nothing rather than everything or a neighbour.
func TestFilterLotsItemRejectsLooseSpellings(t *testing.T) {
	for _, item := range []string{"mithril", "Mithril", "mithril ore", "2", " Mithril ore", "Mithril ore ", "rune", "", "   "} {
		item := item
		if kept := FilterLots(testLots(), &item, nil, nil); len(kept) != 0 {
			t.Errorf("item %q kept %+v, want no lots", item, kept)
		}
	}
}

func TestFilterLotsRangeSingleBound(t *testing.T) {
	kept := FilterLots(testLots(), nil, int64p(2000), nil)
	if len(kept) != 1 || kept[0].ItemID != 2 {
		t.Fatalf("kept = %+v", kept)
	}
}

func TestFilterLotsCombinedItemAndRange(t *testing.T) {
	item := "Fire rune"
	kept := FilterLots(testLots(), &item, nil, int64p(2000))
	if len(kept) != 1 || kept[0].ItemID != 1 {
		t.Fatalf("kept = %+v", kept)
	}
}

// FilterLots is half-open, [start, end): a lot sold exactly at start is in,
// one sold exactly at end is out, and equal bounds select nothing.
func TestFilterLotsIsHalfOpen(t *testing.T) {
	lots := testLots() // sells at 1000 and 5000
	for _, tc := range []struct {
		name       string
		start, end *int64
		want       []int64
	}{
		{"start inclusive", int64p(1000), nil, []int64{1000, 5000}},
		{"end exclusive", nil, int64p(5000), []int64{1000}},
		{"end one past", nil, int64p(5001), []int64{1000, 5000}},
		{"exact window", int64p(1000), int64p(5000), []int64{1000}},
		{"equal bounds at a sell", int64p(1000), int64p(1000), nil},
		{"equal bounds at another sell", int64p(5000), int64p(5000), nil},
		{"unbounded", nil, nil, []int64{1000, 5000}},
	} {
		kept := FilterLots(lots, nil, tc.start, tc.end)
		var got []int64
		for _, lot := range kept {
			got = append(got, lot.SellCompletedAtMs)
		}
		if len(got) != len(tc.want) {
			t.Errorf("%s: kept sells %v, want %v", tc.name, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s: kept sells %v, want %v", tc.name, got, tc.want)
			}
		}
	}
}

// Filtering happens after matching, so a window that holds only the sell
// still prices it from the earlier buy outside the window.
func TestFilterAfterMatchingKeepsEarlierCostBasis(t *testing.T) {
	offers := []OfferRow{
		offerRow("b-old", true, 100, 10, "BOUGHT", 1_000, withItem(1, "Fire rune")),
		offerRow("b-new", true, 900, 10, "BOUGHT", 9_000, withItem(1, "Fire rune")),
		offerRow("s1", false, 300, 10, "SOLD", 10_000, withItem(1, "Fire rune")),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	item := "Fire rune"
	kept := FilterLots(r.Lots, &item, int64p(9_500), int64p(10_001))
	if len(kept) != 1 || kept[0].BuyUUID != "b-old" || kept[0].BuyPrice != 100 {
		t.Fatalf("kept = %+v, want the in-range sell priced from the oldest buy", kept)
	}
}

// -- rank_items (TestRankItems) ---------------------------------------------

func TestRankItemsROIAndProfitPerUnit(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 10, "BOUGHT", 1000, withItem(1, "A")),
		offerRow("s1", false, 150, 10, "SOLD", 2000, withItem(1, "A")),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	ranked := RankItems(r.Lots)
	if len(ranked) != 1 {
		t.Fatalf("len(ranked) = %d, want 1", len(ranked))
	}
	row := ranked[0]
	if row.Profit != 470 || row.BuyCost != 1000 {
		t.Fatalf("row = %+v", row)
	}
	if row.ROI == nil || math.Abs(*row.ROI-0.47) > 1e-9 {
		t.Errorf("roi = %v, want 0.47", row.ROI)
	}
	if row.ProfitPerUnit == nil || math.Abs(*row.ProfitPerUnit-47) > 1e-9 {
		t.Errorf("profit_per_unit = %v, want 47", row.ProfitPerUnit)
	}
	if row.Qty != 10 || row.LotCount != 1 {
		t.Errorf("row = %+v", row)
	}
}

func TestRankItemsZeroBuyCostDoesNotDivideByZero(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 0, 5, "BOUGHT", 1000, withItem(1, "Freebie")),
		offerRow("s1", false, 100, 5, "SOLD", 2000, withItem(1, "Freebie")),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	ranked := RankItems(r.Lots)
	if len(ranked) != 1 || ranked[0].BuyCost != 0 {
		t.Fatalf("ranked = %+v", ranked)
	}
	if ranked[0].ROI != nil {
		t.Errorf("roi = %v, want nil", *ranked[0].ROI)
	}
	if ranked[0].ProfitPerUnit == nil {
		t.Error("profit_per_unit should still be computable when qty > 0")
	}
}

func TestRankItemsMultipleItemsIndependent(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 10, "BOUGHT", 1000, withItem(1, "A")),
		offerRow("s1", false, 150, 10, "SOLD", 2000, withItem(1, "A")),
		offerRow("b2", true, 50, 4, "BOUGHT", 1000, withItem(2, "B")),
		offerRow("s2", false, 80, 4, "SOLD", 2000, withItem(2, "B")),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	ranked := RankItems(r.Lots)
	names := map[string]bool{}
	for _, row := range ranked {
		names[row.ItemName] = true
		if row.ROI == nil {
			t.Fatalf("roi missing for %+v", row)
		}
		want := float64(row.Profit) / float64(row.BuyCost)
		if math.Abs(*row.ROI-want) > 1e-9 {
			t.Errorf("roi = %v, want %v", *row.ROI, want)
		}
	}
	if !names["A"] || !names["B"] {
		t.Errorf("names = %+v, want A and B", names)
	}
}

// -- build_timeseries (TestBuildTimeseries) ---------------------------------

func localMsHelper(y int, mo, d, h int) int64 {
	return localMsFull(y, mo, d, h, 0, 0)
}

func TestBuildTimeseriesFlipSeriesSumsToLotProfit(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 10, "BOUGHT", localMsFull(2026, 8, 1, 10, 0, 0)),
		offerRow("s1", false, 150, 10, "SOLD", localMsFull(2026, 8, 1, 14, 0, 0)),
		offerRow("b2", true, 200, 5, "BOUGHT", localMsFull(2026, 8, 2, 9, 0, 0), withItem(2, "Item")),
		offerRow("s2", false, 300, 5, "SOLD", localMsFull(2026, 8, 2, 11, 0, 0), withItem(2, "Item")),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	ts := mustBuildTimeseries(t, r.Lots, r.UnmatchedBuys, r.UnmatchedSells, nil, nil, nyc, DefaultTaxRules)
	var total int64
	for _, d := range ts.Days {
		total += d.FlipProfit
	}
	var wantProfit int64
	for _, l := range r.Lots {
		wantProfit += l.Profit()
	}
	if total != wantProfit {
		t.Errorf("total series profit = %d, want %d", total, wantProfit)
	}
	if summTotal := Summarize(r.Lots).Totals.Profit; total != summTotal {
		t.Errorf("total series profit = %d, want summarize totals.profit = %d", total, summTotal)
	}
}

func TestBuildTimeseriesBucketingBoundary(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 1, "BOUGHT", localMsFull(2026, 8, 1, 0, 0, 0)),
		offerRow("s1", false, 150, 1, "SOLD", localMsFull(2026, 8, 1, 23, 59, 0)),
		offerRow("b2", true, 100, 1, "BOUGHT", localMsFull(2026, 8, 1, 0, 0, 0), withItem(2, "Item")),
		offerRow("s2", false, 150, 1, "SOLD", localMsFull(2026, 8, 2, 0, 1, 0), withItem(2, "Item")),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	ts := mustBuildTimeseries(t, r.Lots, r.UnmatchedBuys, r.UnmatchedSells, nil, nil, nyc, DefaultTaxRules)
	byDate := map[string]int64{}
	for _, d := range ts.Days {
		byDate[d.Date] = d.FlipProfit
	}
	if byDate["2026-08-01"] != 47 {
		t.Errorf("2026-08-01 flip_profit = %d, want 47", byDate["2026-08-01"])
	}
	if byDate["2026-08-02"] != 47 {
		t.Errorf("2026-08-02 flip_profit = %d, want 47", byDate["2026-08-02"])
	}
}

func TestBuildTimeseriesZeroFillWhenRangeBounded(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 1, "BOUGHT", localMsFull(2026, 8, 1, 10, 0, 0)),
		offerRow("s1", false, 150, 1, "SOLD", localMsFull(2026, 8, 1, 12, 0, 0)),
		offerRow("b2", true, 100, 1, "BOUGHT", localMsFull(2026, 8, 5, 10, 0, 0), withItem(2, "Item")),
		offerRow("s2", false, 150, 1, "SOLD", localMsFull(2026, 8, 5, 12, 0, 0), withItem(2, "Item")),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	startMs := localMsFull(2026, 8, 1, 0, 0, 0)
	endMs := localMsFull(2026, 8, 5, 23, 59, 59)
	ts := mustBuildTimeseries(t, r.Lots, r.UnmatchedBuys, r.UnmatchedSells, &startMs, &endMs, nyc, DefaultTaxRules)
	wantDates := []string{"2026-08-01", "2026-08-02", "2026-08-03", "2026-08-04", "2026-08-05"}
	if len(ts.Days) != len(wantDates) {
		t.Fatalf("days = %+v, want %v", ts.Days, wantDates)
	}
	for i, d := range ts.Days {
		if d.Date != wantDates[i] {
			t.Errorf("days[%d].Date = %s, want %s", i, d.Date, wantDates[i])
		}
	}
	for _, gap := range []string{"2026-08-02", "2026-08-03", "2026-08-04"} {
		for _, d := range ts.Days {
			if d.Date == gap {
				if d.FlipProfit != 0 || d.NonFlipIncome != 0 || d.NonFlipSpend != 0 {
					t.Errorf("gap day %s not zeroed: %+v", gap, d)
				}
			}
		}
	}
}

func TestBuildTimeseriesEmptyInputNoDays(t *testing.T) {
	ts := mustBuildTimeseries(t, nil, nil, nil, nil, nil, nyc, DefaultTaxRules)
	if len(ts.Days) != 0 {
		t.Errorf("days = %+v, want empty", ts.Days)
	}
	if ts.UnrecognizedIncome != 0 || ts.UnrecognizedSpend != 0 {
		t.Errorf("unrecognized income/spend = %d/%d, want 0/0", ts.UnrecognizedIncome, ts.UnrecognizedSpend)
	}
}

func TestBuildTimeseriesRangeFiltersOutOfBoundActivity(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 1, "BOUGHT", localMsFull(2026, 8, 1, 10, 0, 0)),
		offerRow("s1", false, 150, 1, "SOLD", localMsFull(2026, 8, 1, 12, 0, 0)),
		offerRow("b2", true, 100, 1, "BOUGHT", localMsFull(2026, 8, 10, 10, 0, 0), withItem(2, "Item")),
		offerRow("s2", false, 150, 1, "SOLD", localMsFull(2026, 8, 10, 12, 0, 0), withItem(2, "Item")),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	startMs := localMsFull(2026, 8, 1, 0, 0, 0)
	endMs := localMsFull(2026, 8, 1, 23, 59, 59)
	ts := mustBuildTimeseries(t, r.Lots, r.UnmatchedBuys, r.UnmatchedSells, &startMs, &endMs, nyc, DefaultTaxRules)
	if len(ts.Days) != 1 || ts.Days[0].Date != "2026-08-01" {
		t.Fatalf("days = %+v", ts.Days)
	}
	if ts.Days[0].FlipProfit != 47 {
		t.Errorf("flip_profit = %d, want 47", ts.Days[0].FlipProfit)
	}
}

func TestBuildTimeseriesNonFlipIncomeAndSpend(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", localMsFull(2026, 8, 1, 8, 0, 0)),
		offerRow("s1", false, 150, 5, "SOLD", localMsFull(2026, 8, 1, 9, 0, 0)),
		offerRow("b2", true, 500, 2, "BOUGHT", localMsFull(2026, 8, 1, 10, 0, 0), withItem(2, "Item")),
		offerRow("s3", false, 1000, 1, "SOLD", localMsFull(2026, 8, 1, 11, 0, 0), withItem(3, "Item")),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if len(r.UnmatchedBuys) != 1 || len(r.UnmatchedSells) != 1 {
		t.Fatalf("r = %+v", r)
	}
	ts := mustBuildTimeseries(t, r.Lots, r.UnmatchedBuys, r.UnmatchedSells, nil, nil, nyc, DefaultTaxRules)
	day := ts.Days[0]
	if want := int64((150-3)*5 - 100*5); day.FlipProfit != want {
		t.Errorf("flip_profit = %d, want %d", day.FlipProfit, want)
	}
	if day.NonFlipSpend != 1000 {
		t.Errorf("non_flip_spend = %d, want 1000", day.NonFlipSpend)
	}
	if day.NonFlipIncome != 980 {
		t.Errorf("non_flip_income = %d, want 980", day.NonFlipIncome)
	}
}

func TestBuildTimeseriesUnknownCompletionExcludedButReported(t *testing.T) {
	offers := []OfferRow{
		offerRow("b1", true, 100, 5, "BOUGHT", noTime, withItem(1, "Item")),
		offerRow("s1", false, 200, 3, "SOLD", noTime, withItem(2, "Item")),
	}
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	if r.UnmatchedBuys[0].Reason != "unknown_completion" || r.UnmatchedSells[0].Reason != "unknown_completion" {
		t.Fatalf("r = %+v", r)
	}
	ts := mustBuildTimeseries(t, r.Lots, r.UnmatchedBuys, r.UnmatchedSells, nil, nil, nyc, DefaultTaxRules)
	if len(ts.Days) != 0 {
		t.Errorf("days = %+v, want empty", ts.Days)
	}
	if ts.UnrecognizedSpend != 100*5 {
		t.Errorf("unrecognized_spend = %d, want %d", ts.UnrecognizedSpend, 100*5)
	}
	if want := int64(200*3) - SellTaxPerUnit(200, 2)*3; ts.UnrecognizedIncome != want {
		t.Errorf("unrecognized_income = %d, want %d", ts.UnrecognizedIncome, want)
	}
}

// testMaxDays is the dense-series budget the ordinary timeseries tests run
// under: far larger than any of their fixtures span, so only the tests
// about the budget itself ever reach it.
const testMaxDays = 10_000

func mustBuildTimeseries(t *testing.T, lots []MatchedLot, unmatchedBuys, unmatchedSells []Unmatched, startMs, endMs *int64, loc *time.Location, taxRules TaxRules) Timeseries {
	t.Helper()
	ts, err := BuildTimeseries(lots, unmatchedBuys, unmatchedSells, startMs, endMs, loc, taxRules, testMaxDays)
	if err != nil {
		t.Fatalf("BuildTimeseries: %v", err)
	}
	return ts
}

func dayDates(days []Day) []string {
	out := make([]string, 0, len(days))
	for _, d := range days {
		out = append(out, d.Date)
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// flipAt is one matched lot of profit 47 (buy 100, sell 150, qty 1) whose
// sell completes at sellMs, on its own item so lots never interact.
func flipAt(item int, sellMs int64) []OfferRow {
	name := "Item " + string(rune('A'+item))
	return []OfferRow{
		offerRow("b"+name, true, 100, 1, "BOUGHT", sellMs-1, withItem(item, name)),
		offerRow("s"+name, false, 150, 1, "SOLD", sellMs, withItem(item, name)),
	}
}

func timeseriesOf(t *testing.T, offers []OfferRow, startMs, endMs *int64) Timeseries {
	t.Helper()
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	return mustBuildTimeseries(t, r.Lots, r.UnmatchedBuys, r.UnmatchedSells, startMs, endMs, nyc, DefaultTaxRules)
}

// The dated filter is [start, end): a sell exactly at start counts, a sell
// exactly at end does not -- for realized lots and for unmatched cashflow
// alike.
func TestBuildTimeseriesHalfOpenBounds(t *testing.T) {
	start := localMsFull(2026, 8, 1, 10, 0, 0)
	end := localMsFull(2026, 8, 2, 10, 0, 0)
	offers := append(flipAt(1, start), flipAt(2, end)...)
	offers = append(offers,
		offerRow("loot-at-start", false, 1000, 1, "SOLD", start, withItem(3, "Loot")),
		offerRow("loot-at-end", false, 1000, 1, "SOLD", end, withItem(4, "Loot")),
		offerRow("hold-at-start", true, 70, 1, "BOUGHT", start, withItem(5, "Hold")),
		offerRow("hold-at-end", true, 70, 1, "BOUGHT", end, withItem(6, "Hold")),
	)
	ts := timeseriesOf(t, offers, &start, &end)
	if want := []string{"2026-08-01", "2026-08-02"}; !equalStrings(dayDates(ts.Days), want) {
		t.Fatalf("days = %v, want %v", dayDates(ts.Days), want)
	}
	first, second := ts.Days[0], ts.Days[1]
	// The flip whose buy lands at start-1 is still realized at start.
	if first.FlipProfit != 47 || first.NonFlipIncome != 980 || first.NonFlipSpend != 70 {
		t.Errorf("start day = %+v, want profit 47, income 980, spend 70", first)
	}
	// Day 2 is shown (the window reaches 10:00 on it) but holds nothing:
	// every event exactly at end is outside [start, end).
	if second.FlipProfit != 0 || second.NonFlipIncome != 0 || second.NonFlipSpend != 0 {
		t.Errorf("end day = %+v, want all zero", second)
	}
}

// Equal bounds are an empty interval: no dated day at all, even when
// activity lands exactly at that instant, while unknown-time cashflow stays
// the all-history total it always is.
func TestBuildTimeseriesEqualBoundsIsEmpty(t *testing.T) {
	at := localMsFull(2026, 8, 1, 10, 0, 0)
	offers := append(flipAt(1, at), offerRow("unk", true, 100, 5, "BOUGHT", noTime, withItem(9, "Unknown")))
	ts := timeseriesOf(t, offers, &at, &at)
	if ts.Days == nil || len(ts.Days) != 0 {
		t.Fatalf("days = %#v, want an empty, non-nil list", ts.Days)
	}
	if ts.UnrecognizedSpend != 500 {
		t.Errorf("unrecognized_spend = %d, want the all-history 500", ts.UnrecognizedSpend)
	}
}

// An exclusive end exactly at local midnight closes the previous day: the
// day it begins is not introduced, zero-filled or otherwise.
func TestBuildTimeseriesEndAtLocalMidnightAddsNoDay(t *testing.T) {
	start := localMsFull(2026, 8, 1, 0, 0, 0)
	end := localMsFull(2026, 8, 3, 0, 0, 0)
	offers := append(flipAt(1, end-1), flipAt(2, end)...)
	ts := timeseriesOf(t, offers, &start, &end)
	if want := []string{"2026-08-01", "2026-08-02"}; !equalStrings(dayDates(ts.Days), want) {
		t.Fatalf("days = %v, want %v", dayDates(ts.Days), want)
	}
	if ts.Days[1].FlipProfit != 47 {
		t.Errorf("2026-08-02 = %+v, want the sell one millisecond before midnight", ts.Days[1])
	}
}

// Calendar days across both 2026 America/New_York transitions: the 23-hour spring-forward day and the 25-hour
// fall-back day each get exactly one bucket, and the bucket boundary is
// local midnight rather than any multiple of 24 hours.
func TestBuildTimeseriesDaylightSavingDays(t *testing.T) {
	springStart := localMsFull(2026, 3, 8, 0, 0, 0)
	springNext := localMsFull(2026, 3, 9, 0, 0, 0)
	if springNext-springStart != 23*3600*1000 {
		t.Fatalf("fixture premise: 2026-03-08 is %d ms long, want 23 hours", springNext-springStart)
	}
	fallStart := localMsFull(2026, 11, 1, 0, 0, 0)
	fallNext := localMsFull(2026, 11, 2, 0, 0, 0)
	if fallNext-fallStart != 25*3600*1000 {
		t.Fatalf("fixture premise: 2026-11-01 is %d ms long, want 25 hours", fallNext-fallStart)
	}

	offers := append(flipAt(1, springNext-1), flipAt(2, springNext)...)
	offers = append(offers, flipAt(3, fallStart+24*3600*1000)...) // 23:00 local on the 25-hour day
	offers = append(offers, flipAt(4, fallNext)...)

	start := localMsFull(2026, 3, 7, 0, 0, 0)
	end := localMsFull(2026, 3, 10, 0, 0, 0)
	spring := timeseriesOf(t, offers, &start, &end)
	if want := []string{"2026-03-07", "2026-03-08", "2026-03-09"}; !equalStrings(dayDates(spring.Days), want) {
		t.Fatalf("spring days = %v, want %v", dayDates(spring.Days), want)
	}
	if spring.Days[1].FlipProfit != 47 || spring.Days[2].FlipProfit != 47 {
		t.Errorf("spring days = %+v, want one flip on each side of the 23-hour day's midnight", spring.Days)
	}

	fallFrom := fallStart
	fallTo := fallNext + 1
	fall := timeseriesOf(t, offers, &fallFrom, &fallTo)
	if want := []string{"2026-11-01", "2026-11-02"}; !equalStrings(dayDates(fall.Days), want) {
		t.Fatalf("fall days = %v, want %v", dayDates(fall.Days), want)
	}
	if fall.Days[0].FlipProfit != 47 || fall.Days[1].FlipProfit != 47 {
		t.Errorf("fall days = %+v, want 23:00 on the 25-hour day kept on that day", fall.Days)
	}
}

// The zone is the request's, not the machine's or any fixed one: the same
// instants fall on different calendar days in different zones. Sydney's
// 2026-04-05 is the 25-hour day that ends daylight saving (+11 to +10), a
// change New York does not share, in a process whose time.Local is neither.
func TestBuildTimeseriesDaysFollowTheRequestedZone(t *testing.T) {
	sydney := mustZone("Australia/Sydney")
	at := func(d, h, mi int) int64 { return zoneMs(sydney, 2026, 4, d, h, mi, 0) }
	if got := at(6, 0, 0) - at(5, 0, 0); got != 25*3600*1000 {
		t.Fatalf("fixture premise: Sydney 2026-04-05 is %d ms long, want 25 hours", got)
	}
	offers := append(flipAt(1, at(4, 23, 59)), flipAt(2, at(5, 0, 0))...)
	offers = append(offers, flipAt(3, at(5, 23, 30))...) // the 25th hour's last half hour
	offers = append(offers, flipAt(4, at(6, 0, 0))...)
	offers = append(offers, flipAt(5, at(7, 0, 0))...) // exactly the exclusive end
	start, end := at(3, 0, 0), at(7, 0, 0)

	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	build := func(loc *time.Location) Timeseries {
		return mustBuildTimeseries(t, r.Lots, r.UnmatchedBuys, r.UnmatchedSells, &start, &end, loc, DefaultTaxRules)
	}

	got := build(sydney)
	if want := []string{"2026-04-03", "2026-04-04", "2026-04-05", "2026-04-06"}; !equalStrings(dayDates(got.Days), want) {
		t.Fatalf("Sydney days = %v, want %v", dayDates(got.Days), want)
	}
	for i, want := range []int64{0, 47, 94, 47} {
		if got.Days[i].FlipProfit != want {
			t.Errorf("Sydney %s flip_profit = %d, want %d", got.Days[i].Date, got.Days[i].FlipProfit, want)
		}
	}

	// The same instants in New York start on 2026-04-02 and bucket the
	// midnight sell on the previous day.
	ny := build(nyc)
	if want := []string{"2026-04-02", "2026-04-03", "2026-04-04", "2026-04-05", "2026-04-06"}; !equalStrings(dayDates(ny.Days), want) {
		t.Errorf("New York days = %v, want %v", dayDates(ny.Days), want)
	}
	if utc := build(time.UTC); equalStrings(dayDates(utc.Days), dayDates(got.Days)) {
		t.Errorf("UTC days = %v, want a different series from Sydney's", dayDates(utc.Days))
	}
}

// Only start given fills through "today" in the requested zone: the same
// frozen instant is already tomorrow in Sydney while still today in New York.
func TestBuildTimeseriesTodayIsTheRequestedZonesDay(t *testing.T) {
	sydney := mustZone("Australia/Sydney")
	now := zoneMs(nyc, 2026, 8, 3, 22, 0, 0) // 2026-08-04 12:00 in Sydney
	t.Setenv("FLIP_NOW", strconv.FormatFloat(float64(now)/1000, 'f', -1, 64))
	start := zoneMs(sydney, 2026, 8, 1, 0, 0, 0)
	forZone := func(loc *time.Location) []string {
		return dayDates(mustBuildTimeseries(t, nil, nil, nil, &start, nil, loc, DefaultTaxRules).Days)
	}
	if want := []string{"2026-08-01", "2026-08-02", "2026-08-03", "2026-08-04"}; !equalStrings(forZone(sydney), want) {
		t.Errorf("Sydney days = %v, want %v", forZone(sydney), want)
	}
	if want := []string{"2026-07-31", "2026-08-01", "2026-08-02", "2026-08-03"}; !equalStrings(forZone(nyc), want) {
		t.Errorf("New York days = %v, want %v", forZone(nyc), want)
	}
}

// Only start given: the series is zero-filled from start's day through
// today, but the event filter itself stays unbounded above -- a sell dated
// after today still counts, on its own day.
func TestBuildTimeseriesStartOnlyFillsToTodayWithoutNarrowingEvents(t *testing.T) {
	today := localMsFull(2026, 8, 3, 12, 0, 0)
	t.Setenv("FLIP_NOW", strconv.FormatFloat(float64(today)/1000, 'f', -1, 64))
	start := localMsFull(2026, 8, 1, 0, 0, 0)
	offers := append(flipAt(1, localMsFull(2026, 8, 1, 9, 0, 0)), flipAt(2, localMsFull(2026, 8, 6, 9, 0, 0))...)
	ts := timeseriesOf(t, offers, &start, nil)
	if want := []string{"2026-08-01", "2026-08-02", "2026-08-03", "2026-08-06"}; !equalStrings(dayDates(ts.Days), want) {
		t.Fatalf("days = %v, want %v", dayDates(ts.Days), want)
	}
}

// Omitted bounds keep their established presentation: neither bound spans
// the first to the last active day, and only end spans the first active day
// to end's last included day.
func TestBuildTimeseriesOmittedBoundsPresentation(t *testing.T) {
	offers := append(flipAt(1, localMsFull(2026, 8, 1, 9, 0, 0)), flipAt(2, localMsFull(2026, 8, 4, 9, 0, 0))...)
	all := timeseriesOf(t, offers, nil, nil)
	if want := []string{"2026-08-01", "2026-08-02", "2026-08-03", "2026-08-04"}; !equalStrings(dayDates(all.Days), want) {
		t.Errorf("unbounded days = %v, want %v", dayDates(all.Days), want)
	}
	end := localMsFull(2026, 8, 6, 0, 0, 0)
	endOnly := timeseriesOf(t, offers, nil, &end)
	if want := []string{"2026-08-01", "2026-08-02", "2026-08-03", "2026-08-04", "2026-08-05"}; !equalStrings(dayDates(endOnly.Days), want) {
		t.Errorf("end-only days = %v, want %v", dayDates(endOnly.Days), want)
	}
	if empty := timeseriesOf(t, nil, nil, &end); len(empty.Days) != 0 {
		t.Errorf("end-only with no activity = %v, want no days", dayDates(empty.Days))
	}
}

// The dense budget is checked from the window's endpoints, before anything
// is iterated or allocated per day: the widest safe-integer range over a
// tiny fixture fails at once instead of building ~10^8 days.
func TestBuildTimeseriesRefusesSpansOverBudget(t *testing.T) {
	const maxSafe = int64(1)<<53 - 1
	offers := flipAt(1, localMsFull(2026, 8, 1, 9, 0, 0))
	r := MatchOffers(offers, nil, nil, DefaultTaxRules)
	build := func(start, end *int64, maxDays int) error {
		_, err := BuildTimeseries(r.Lots, r.UnmatchedBuys, r.UnmatchedSells, start, end, nyc, DefaultTaxRules, maxDays)
		return err
	}

	zero, top := int64(0), maxSafe
	if err := build(&zero, &top, testMaxDays); !errors.Is(err, ErrTimeseriesTooLarge) {
		t.Errorf("[0, max safe) err = %v, want ErrTimeseriesTooLarge", err)
	}
	if err := build(&zero, nil, testMaxDays); !errors.Is(err, ErrTimeseriesTooLarge) {
		t.Errorf("[0, unbounded) err = %v, want ErrTimeseriesTooLarge", err)
	}
	// Equal bounds stay empty however far out they are.
	if err := build(&top, &top, testMaxDays); err != nil {
		t.Errorf("[max safe, max safe) err = %v, want the empty interval", err)
	}

	// The budget is exact: five days fit a budget of five, not of four.
	start := localMsFull(2026, 8, 1, 0, 0, 0)
	end := localMsFull(2026, 8, 6, 0, 0, 0)
	if err := build(&start, &end, 5); err != nil {
		t.Errorf("five days under a budget of five: %v", err)
	}
	if err := build(&start, &end, 4); !errors.Is(err, ErrTimeseriesTooLarge) {
		t.Errorf("five days under a budget of four: err = %v, want ErrTimeseriesTooLarge", err)
	}

	// Omitted bounds span the data itself, so two activity days far apart
	// are as wide as the range between them.
	far := append(flipAt(1, localMsFull(1971, 1, 1, 9, 0, 0)), flipAt(2, localMsFull(2026, 8, 1, 9, 0, 0))...)
	rf := MatchOffers(far, nil, nil, DefaultTaxRules)
	if _, err := BuildTimeseries(rf.Lots, rf.UnmatchedBuys, rf.UnmatchedSells, nil, nil, nyc, DefaultTaxRules, testMaxDays); !errors.Is(err, ErrTimeseriesTooLarge) {
		t.Errorf("unbounded over 55 years of activity: err = %v, want ErrTimeseriesTooLarge", err)
	}
}

// A day past year 9999 has no YYYY-MM-DD spelling, so a window reaching one
// is refused like an oversized one rather than answered with a malformed date.
func TestBuildTimeseriesRefusesDatesPastYear9999(t *testing.T) {
	const maxSafe = int64(1)<<53 - 1
	start, end := maxSafe-1, maxSafe
	if _, err := BuildTimeseries(nil, nil, nil, &start, &end, nyc, DefaultTaxRules, testMaxDays); !errors.Is(err, ErrTimeseriesTooLarge) {
		t.Errorf("err = %v, want ErrTimeseriesTooLarge", err)
	}
}

// -- fill price (Change 6: spent vs. offer price) -------------------------

// TestFillPriceUsedOverOfferPriceWhenSpentPresent pins Change 6: the GE
// fills a buy at the offer price or below and refunds the difference, so
// the real cost (Spent) can differ from the typed offer Price. A lot whose
// buy fill carries Spent must compute BuyPrice -- and therefore Profit --
// from Spent/QtyFilled, not from the raw offer Price. SellPrice is
// unchanged (no Spent on the sell side) so this isolates the buy side.
func TestFillPriceUsedOverOfferPriceWhenSpentPresent(t *testing.T) {
	withoutSpent := []OfferRow{
		offerRow("b1", true, 100, 10, "BOUGHT", 1000),
		offerRow("s1", false, 150, 10, "SOLD", 2000),
	}
	rWithout := MatchOffers(withoutSpent, nil, nil, DefaultTaxRules)
	if len(rWithout.Lots) != 1 {
		t.Fatalf("len(lots) = %d, want 1", len(rWithout.Lots))
	}
	lotWithout := rWithout.Lots[0]
	if lotWithout.BuyPrice != 100 {
		t.Fatalf("buy_price without spent = %d, want 100 (offer price)", lotWithout.BuyPrice)
	}

	// The buy filled at an average of 80/unit (spent=800 for qty=10), well
	// below the typed offer price of 100 -- the GE refunded the difference.
	withSpentOffers := []OfferRow{
		offerRow("b2", true, 100, 10, "BOUGHT", 1000, withSpent(800)),
		offerRow("s2", false, 150, 10, "SOLD", 2000),
	}
	rWith := MatchOffers(withSpentOffers, nil, nil, DefaultTaxRules)
	if len(rWith.Lots) != 1 {
		t.Fatalf("len(lots) = %d, want 1", len(rWith.Lots))
	}
	lotWith := rWith.Lots[0]
	if lotWith.BuyPrice != 80 {
		t.Fatalf("buy_price with spent=800 qty_filled=10 = %d, want 80 (spent/qty_filled)", lotWith.BuyPrice)
	}
	if lotWith.BuyCost() != 800 {
		t.Errorf("buy_cost = %d, want 800", lotWith.BuyCost())
	}
	if lotWith.Profit() <= lotWithout.Profit() {
		t.Errorf("a cheaper real fill price should raise profit: with_spent=%d without_spent=%d",
			lotWith.Profit(), lotWithout.Profit())
	}
}

// TestFillPriceFallsBackToPriceWhenSpentAbsent pins the "old row" /
// not-yet-filled case: a row imported before Spent existed (or an offer
// with a zero fill) must behave exactly as it did before this field was
// added.
func TestFillPriceFallsBackToPriceWhenSpentAbsent(t *testing.T) {
	o := offerRow("b1", true, 100, 10, "BOUGHT", 1000)
	if got := o.FillPrice(); got != 100 {
		t.Errorf("FillPrice() with no Spent = %v, want 100 (Price)", got)
	}
}

// TestFillPriceGuardsZeroQtyFilled pins the divide-by-zero guard: a Spent
// value paired with QtyFilled==0 must fall back to Price rather than divide
// by zero. Exercised directly against OfferRow.FillPrice() -- not reachable
// through MatchOffers itself, since isParticipating already drops every
// QtyFilled==0 row before a Fill is ever built.
func TestFillPriceGuardsZeroQtyFilled(t *testing.T) {
	o := offerRow("b1", true, 100, 0, "CANCELLED_BUY", 1000, withSpent(0))
	if got := o.FillPrice(); got != 100 {
		t.Errorf("FillPrice() with qty_filled=0 = %v, want 100 (fall back to Price)", got)
	}
}
