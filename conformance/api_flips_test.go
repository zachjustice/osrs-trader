package conformance

import (
	"testing"

	"github.com/zachjustice/osrs-trader/conformance/harness"
)

// TestFlips exercises GET /api/flips: FIFO cost basis, lot splitting, partial
// fills, per-unit tax, standing_ms, item filtering, and range filtering.
//
// The server is a real `flip web` subprocess (@app.on_event("startup") only
// fires under a real ASGI server -- a bare TestClient does not run it), but
// none of these subtests exercise the wiki-backed pipeline directly. The
// background evaluated-set scheduler still starts unconditionally though
// (cfg is never nil when launched via the real CLI, so /api/quote and
// /api/recommendations never hit their nil-Hooks 503 case), so every server
// still needs a reachable FLIP_API_BASE to stay hermetic (no real network
// calls) even here.
func TestFlipsFIFOAndFiltering(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	now := 1787273002.0

	buyPost1 := int64(900_000)
	buy1 := harness.OfferRow("buy-1", true, 100, 10, "BOUGHT", int64ptr(1_000_000), harness.OfferRowOpts{
		ItemID: 1, ItemName: "Fire rune", PostedAtMs: &buyPost1,
	})
	buyPost2 := int64(1_900_000)
	buy2 := harness.OfferRow("buy-2", true, 200, 10, "BOUGHT", int64ptr(2_000_000), harness.OfferRowOpts{
		ItemID: 1, ItemName: "Fire rune", PostedAtMs: &buyPost2,
	})
	// Sells 15 of the 20 bought: FIFO must consume all 10 of buy-1 then 5 of
	// buy-2, producing two lots (a single sell splitting across a buy
	// boundary), not one lot of qty 15.
	sell := harness.OfferRow("sell-1", false, 300, 15, "SOLD", int64ptr(3_000_000), harness.OfferRowOpts{
		ItemID: 1, ItemName: "Fire rune",
	})

	// A second item, sold with a partial fill via CANCELLED_SELL: only
	// qty_filled participates (per matching.go's participatingStates).
	buy3Post := int64(500_000)
	buy3 := harness.OfferRow("buy-3", true, 50, 20, "BOUGHT", int64ptr(600_000), harness.OfferRowOpts{
		ItemID: 2, ItemName: "Nature rune", PostedAtMs: &buy3Post,
	})
	sell2 := harness.OfferRow("sell-2", false, 80, 5, "CANCELLED_SELL", int64ptr(700_000), harness.OfferRowOpts{
		ItemID: 2, ItemName: "Nature rune", QtyTotal: int64ptr(20), // only 5 of 20 requested filled before cancel
	})

	// A buy-only item: never sold, so it must produce zero lots (only an
	// unmatched buy).
	buyOnly := harness.OfferRow("buy-only", true, 10, 3, "BOUGHT", int64ptr(800_000), harness.OfferRowOpts{
		ItemID: 3, ItemName: "Cabbage",
	})

	// A buy with no posted_at_ms at all: standing_ms must be null for the
	// resulting lot, never a garbage value.
	buy4 := harness.OfferRow("buy-4", true, 40, 4, "BOUGHT", int64ptr(1_500_000), harness.OfferRowOpts{
		ItemID: 4, ItemName: "Swordfish", // PostedAtMs left nil
	})
	sell4 := harness.OfferRow("sell-4", false, 60, 4, "SOLD", int64ptr(1_600_000), harness.OfferRowOpts{
		ItemID: 4, ItemName: "Swordfish",
	})

	// A buy posted AFTER the sell completed (a data anomaly, e.g. clock
	// skew): standing_ms must be null (negative delta), not a negative
	// number.
	sell5Posted := int64(50_000)
	buy5 := harness.OfferRow("buy-5", true, 5, 1, "BOUGHT", int64ptr(100_000), harness.OfferRowOpts{
		ItemID: 5, ItemName: "Anchovies", PostedAtMs: int64ptr(200_000), // posted AFTER sell completed
	})
	sell5 := harness.OfferRow("sell-5", false, 6, 1, "SOLD", int64ptr(150_000), harness.OfferRowOpts{
		ItemID: 5, ItemName: "Anchovies", PostedAtMs: &sell5Posted,
	})

	// Item 6: a sell that COMPLETED before any buy on the same item
	// completed (completed_at_ms 1000 < 2000, not just posted-at skew like
	// buy-5/sell-5 above). matching.go's FIFO loop only admits a buy into
	// buys when keyOf(buy).le(sellKey) (matching.go:450) -- you cannot sell
	// stock you had not yet finished buying. A port that
	// sorts buys and sells independently and zips them without this time
	// gate would fabricate a lot (and invented profit) out of what is
	// really just an unmatched/loot sale. Expect zero lots for this item.
	sell6 := harness.OfferRow("sell-6", false, 100, 5, "SOLD", int64ptr(1000), harness.OfferRowOpts{
		ItemID: 6, ItemName: "Iron ore",
	})
	buy6 := harness.OfferRow("buy-6", true, 50, 5, "BOUGHT", int64ptr(2000), harness.OfferRowOpts{
		ItemID: 6, ItemName: "Iron ore",
	})

	// Item 7: a completed BOUGHT (10 units) plus a PARTIALLY FILLED offer
	// still in state "BUYING" (qty_filled=4, qty_total=10) that is given a
	// completed_at_ms so it WOULD sort into the FIFO order if the state
	// filter were missing -- this isolates the state check
	// (participatingStates, matching.go:64) from the qty_filled>0 check,
	// unlike api_quote_test.go's in-flight offers which all have
	// qty_filled=0 and so pass for the wrong reason. A completely routine
	// live state: an order sitting partially filled in a GE slot. Real GE
	// offers never carry a completion time while still BUYING, but a
	// black-box test is free to construct the input that isolates exactly
	// one gate; the point is that a port must reject this row on STATE
	// alone, before ever looking at its qty or timestamp. A sell of 14 that
	// would exactly consume both rows (10 + 4) if the partial fill were
	// wrongly admitted must instead only match the 10 real units, leaving 4
	// unmatched.
	buy7Full := harness.OfferRow("buy-7-full", true, 50, 10, "BOUGHT", int64ptr(1000), harness.OfferRowOpts{
		ItemID: 7, ItemName: "Uncut sapphire",
	})
	buy7Partial := harness.OfferRow("buy-7-partial", true, 55, 4, "BUYING", int64ptr(1500), harness.OfferRowOpts{
		ItemID: 7, ItemName: "Uncut sapphire", QtyTotal: int64ptr(10),
	})
	sell7 := harness.OfferRow("sell-7", false, 80, 14, "SOLD", int64ptr(2000), harness.OfferRowOpts{
		ItemID: 7, ItemName: "Uncut sapphire",
	})

	// Item 558 (Mind rune): EXEMPT_ITEMS in internal/taxes -- tax must be 0
	// regardless of price, distinct from the price-floor rule below. Sold
	// well above the 50gp tax_min_price floor so the exemption is the ONLY
	// thing that can be zeroing the tax here.
	buyExempt := harness.OfferRow("buy-exempt", true, 10, 5, "BOUGHT", int64ptr(1000), harness.OfferRowOpts{
		ItemID: 558, ItemName: "Mind rune",
	})
	sellExempt := harness.OfferRow("sell-exempt", false, 1000, 5, "SOLD", int64ptr(2000), harness.OfferRowOpts{
		ItemID: 558, ItemName: "Mind rune",
	})

	// Item 700 (not exempt): sell price 49 (< TaxMinPrice=50) but a large
	// qty (1000). internal/taxes's rule is PER-UNIT: tax_per_unit =
	// floor(49*0.02) = floor(0.98) = 0, then lot_tax = 0 * qty = 0. Note
	// this is where the price-floor check and an unconditional
	// min(floor(p*rate),cap) formula happen to AGREE for any single-unit
	// price under 50 (floor(p*0.02) is already 0 for all p in [0,49], since
	// 49*0.02=0.98<1) -- so a price alone below 50 can never discriminate a
	// port that dropped the "< 50" branch. What DOES discriminate is a port
	// that (incorrectly) computes tax off the LOT's total sell value instead
	// of per unit, e.g. floor(qty*price*rate): floor(1000*49*0.02) =
	// floor(980) = 980, wildly different from the correct 0. Large qty at a
	// sub-50 price is exactly the case that catches a per-unit-vs-aggregate
	// bug; the exempt-item case above is what actually isolates the
	// "sell_price < 50" OR-branch itself from the exemption OR-branch.
	buySub50 := harness.OfferRow("buy-sub50", true, 1, 1000, "BOUGHT", int64ptr(1000), harness.OfferRowOpts{
		ItemID: 700, ItemName: "Cheap ore",
	})
	sellSub50 := harness.OfferRow("sell-sub50", false, 49, 1000, "SOLD", int64ptr(2000), harness.OfferRowOpts{
		ItemID: 700, ItemName: "Cheap ore",
	})

	// Item 20997 (Twisted bow -- tools/capture deliberately captured this
	// very-high-price item for exactly this case): sell price 300,000,000
	// exercises the TAX_CAP_PER_ITEM=5,000,000 per-unit cap.
	// tax_per_unit = min(floor(300_000_000*0.02), 5_000_000)
	//              = min(6_000_000, 5_000_000) = 5_000_000
	// lot_tax = 5_000_000 * qty(2) = 10_000_000, NOT
	// floor(300_000_000*0.02)*qty = 6_000_000*2 = 12_000_000 (uncapped).
	buyCap := harness.OfferRow("buy-cap", true, 1, 2, "BOUGHT", int64ptr(1000), harness.OfferRowOpts{
		ItemID: 20997, ItemName: "Twisted bow",
	})
	sellCap := harness.OfferRow("sell-cap", false, 300_000_000, 2, "SOLD", int64ptr(2000), harness.OfferRowOpts{
		ItemID: 20997, ItemName: "Twisted bow",
	})

	w.SeedOffers(t, []harness.GEOffer{
		buy1, buy2, sell, buy3, sell2, buyOnly, buy4, sell4, buy5, sell5,
		sell6, buy6, buy7Full, buy7Partial, sell7,
		buyExempt, sellExempt, buySub50, sellSub50, buyCap, sellCap,
	})

	srv := w.StartServer(t, fw.BaseURL(), now, "--plugin-file", w.Path("no-such-plugin-file.json"))

	t.Run("FIFO split across buys and per-unit tax", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=Fire%20rune")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v body=%s", status, err, body)
		}
		result := decodeJSON[flipsResponse](t, body)
		fireRune := findItem(t, result.Items, 1)
		if len(fireRune.Lots) != 2 {
			t.Fatalf("expected 2 lots from one sell spanning two buys, got %d: %+v", len(fireRune.Lots), fireRune.Lots)
		}
		// Sort is not documented for lots within an item; find by qty instead
		// of assuming order.
		var lot10, lot5 *lot
		for i := range fireRune.Lots {
			switch fireRune.Lots[i].Qty {
			case 10:
				lot10 = &fireRune.Lots[i]
			case 5:
				lot5 = &fireRune.Lots[i]
			}
		}
		if lot10 == nil || lot5 == nil {
			t.Fatalf("expected one 10-qty and one 5-qty lot, got %+v", fireRune.Lots)
		}
		// tax = floor(sell_price * 0.02) per unit = floor(300*0.02) = 6/unit.
		if lot10.BuyPrice != 100 || lot10.SellPrice != 300 || lot10.Tax != 60 || lot10.Profit != 1940 {
			t.Errorf("lot10 mismatch: %+v (want buy_price=100 sell_price=300 tax=60 profit=1940)", lot10)
		}
		if lot5.BuyPrice != 200 || lot5.SellPrice != 300 || lot5.Tax != 30 || lot5.Profit != 470 {
			t.Errorf("lot5 mismatch: %+v (want buy_price=200 sell_price=300 tax=30 profit=470)", lot5)
		}
	})

	t.Run("partial fill via CANCELLED_SELL participates at qty_filled", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=Nature%20rune")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		nature := findItem(t, result.Items, 2)
		if len(nature.Lots) != 1 || nature.Lots[0].Qty != 5 {
			// Only 5 of the sell's tQIT=20 actually filled before the cancel;
			// only that filled portion is a real trade.
			t.Fatalf("expected one 5-qty lot (partial-fill cancel), got %+v", nature.Lots)
		}
	})

	t.Run("buy-only item yields no lots", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=Cabbage")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		if len(result.Items) != 0 {
			t.Errorf("a never-sold item must produce zero matched lots, got %+v", result.Items)
		}
		if result.Totals.LotCount != 0 {
			t.Errorf("totals.lot_count should be 0 for an item filter with no matched lots, got %d", result.Totals.LotCount)
		}
	})

	t.Run("standing_ms null when buy_posted_at_ms is null", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=Swordfish")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		item := findItem(t, result.Items, 4)
		if len(item.Lots) != 1 {
			t.Fatalf("expected 1 lot, got %+v", item.Lots)
		}
		if item.Lots[0].StandingMs != nil {
			t.Errorf("standing_ms must be null when buy_posted_at_ms is null, got %v", *item.Lots[0].StandingMs)
		}
	})

	t.Run("standing_ms null when delta is negative", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=Anchovies")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		item := findItem(t, result.Items, 5)
		if len(item.Lots) != 1 {
			t.Fatalf("expected 1 lot, got %+v", item.Lots)
		}
		// buy_posted_at_ms(200000) > sell_completed_at_ms(150000): a negative
		// "standing time" is nonsense, so the API must report null, not -50000.
		if item.Lots[0].StandingMs != nil {
			t.Errorf("standing_ms must be null on a negative delta, got %v", *item.Lots[0].StandingMs)
		}
	})

	t.Run("item filter: exact id", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=1")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		if len(result.Items) != 1 || result.Items[0].ItemID != 1 {
			t.Errorf("item=1 should match only item_id 1 exactly, got %+v", result.Items)
		}
	})

	t.Run("item filter: case-insensitive substring", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=fire")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		if len(result.Items) != 1 || result.Items[0].ItemName != "Fire rune" {
			t.Errorf("lowercase substring 'fire' should match 'Fire rune', got %+v", result.Items)
		}
	})

	t.Run("item filter: whitespace-only is ignored (no filter)", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=%20%20")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		// Every item with at least one matched lot should be present: 1, 2,
		// 4, 5, 7, 558, 700, 20997 (item 3 is buy-only and item 6's sell
		// precedes its buy, so neither produces a lot).
		if len(result.Items) != 8 {
			t.Errorf("whitespace-only item filter should behave as no filter (8 items with lots), got %d: %+v",
				len(result.Items), result.Items)
		}
	})

	t.Run("start/end epoch seconds, inclusive, on sell-completion time", func(t *testing.T) {
		// sell-1's sell_completed_at_ms is 3_000_000 -> 3000s. An inclusive
		// range ending exactly at 3000s must still include it.
		status, body, err := srv.GetJSON("/api/flips?item=Fire%20rune&start=3000&end=3000")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		if len(result.Items) != 1 || result.Items[0].Qty != 15 {
			t.Errorf("inclusive boundary at exactly the sell-completion second should include it, got %+v", result.Items)
		}

		// One second later excludes it entirely.
		status, body, err = srv.GetJSON("/api/flips?item=Fire%20rune&start=3001")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result = decodeJSON[flipsResponse](t, body)
		if len(result.Items) != 0 {
			t.Errorf("start one second after sell-completion should exclude the lot, got %+v", result.Items)
		}
	})

	t.Run("a sell completed before any buy on the item yields zero lots", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=Iron%20ore")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		if len(result.Items) != 0 {
			t.Errorf("a sell completed strictly before the item's only buy must not match it (loot, not a flip), got %+v", result.Items)
		}
	})

	t.Run("a partially filled BUYING offer never participates, regardless of qty_filled", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=Uncut%20sapphire")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		item := findItem(t, result.Items, 7)
		if len(item.Lots) != 1 || item.Lots[0].Qty != 10 {
			t.Fatalf("expected exactly one 10-qty lot (only the completed BOUGHT participates; "+
				"the in-flight BUYING row's qty_filled=4 must never enter FIFO), got %+v", item.Lots)
		}
		if item.Lots[0].BuyPrice != 50 {
			t.Errorf("the matched lot must be sourced from the BOUGHT row (price 50), not the BUYING row (price 55): %+v", item.Lots[0])
		}
	})

	t.Run("tax: item exempt (Mind rune 558) -> tax 0 regardless of price", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=558")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		item := findItem(t, result.Items, 558)
		if len(item.Lots) != 1 {
			t.Fatalf("expected 1 lot, got %+v", item.Lots)
		}
		lot := item.Lots[0]
		// sell_price=1000 is well above tax_min_price=50, so a non-exempt
		// item here would owe floor(1000*0.02)*5 = 100. EXEMPT_ITEMS
		// (internal/taxes) must zero this regardless.
		if lot.Tax != 0 {
			t.Errorf("Mind rune (558) is in EXEMPT_ITEMS; expected tax=0 even at sell_price=1000, got tax=%d", lot.Tax)
		}
		wantProfit := int64(1000*5 - 10*5) // sell_revenue_net(5000) - buy_cost(50), tax=0
		if lot.Profit != wantProfit {
			t.Errorf("profit = %d, want %d (tax-exempt profit)", lot.Profit, wantProfit)
		}
	})

	t.Run("tax: sub-50gp per-unit price is NOT the same as flooring the lot total", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=700")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		item := findItem(t, result.Items, 700)
		if len(item.Lots) != 1 {
			t.Fatalf("expected 1 lot, got %+v", item.Lots)
		}
		lot := item.Lots[0]
		// tax_per_unit = floor(49 * 0.02) = floor(0.98) = 0; lot_tax = 0*1000 = 0.
		// A buggy port computing floor(qty*price*rate) = floor(1000*49*0.02)
		// = floor(980) = 980 would fail this (and the profit check below).
		if lot.Tax != 0 {
			t.Errorf("tax = %d, want 0 (per-unit floor(49*0.02)=0, not floor(qty*price*rate))", lot.Tax)
		}
		wantProfit := int64(49*1000 - 1*1000) // sell_revenue_net(49000) - buy_cost(1000), tax=0
		if lot.Profit != wantProfit {
			t.Errorf("profit = %d, want %d", lot.Profit, wantProfit)
		}
	})

	t.Run("tax: 5,000,000 per-unit cap, not floor(price*rate) uncapped", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?item=20997")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		item := findItem(t, result.Items, 20997)
		if len(item.Lots) != 1 {
			t.Fatalf("expected 1 lot, got %+v", item.Lots)
		}
		lot := item.Lots[0]
		// tax_per_unit = min(floor(300_000_000*0.02), 5_000_000)
		//              = min(6_000_000, 5_000_000) = 5_000_000
		// lot_tax = 5_000_000 * qty(2) = 10_000_000.
		wantTax := int64(10_000_000)
		uncapped := int64(12_000_000) // floor(300_000_000*0.02)*2, what an uncapped port would give
		if lot.Tax != wantTax {
			if lot.Tax == uncapped {
				t.Errorf("tax = %d: the 5,000,000-per-unit cap (internal/taxes.TaxCapPerItem) was not applied", lot.Tax)
			} else {
				t.Errorf("tax = %d, want %d", lot.Tax, wantTax)
			}
		}
		wantProfit := int64(300_000_000*2 - wantTax - 1*2)
		if lot.Profit != wantProfit {
			t.Errorf("profit = %d, want %d", lot.Profit, wantProfit)
		}
	})

	t.Run("empty range yields zeroed totals, not an error", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/flips?start=9999999999&end=9999999999")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips with an out-of-range window must still be 200, got status=%d err=%v", status, err)
		}
		result := decodeJSON[flipsResponse](t, body)
		if len(result.Items) != 0 {
			t.Errorf("expected no items in an empty range, got %+v", result.Items)
		}
		if result.Totals.Qty != 0 || result.Totals.Profit != 0 || result.Totals.BuyCost != 0 ||
			result.Totals.Tax != 0 || result.Totals.LotCount != 0 {
			t.Errorf("expected zeroed totals for an empty range, got %+v", result.Totals)
		}
	})
}

// -- shared response shapes + small decode helpers used by the api_*_test.go files --

type lot struct {
	ItemID            int    `json:"item_id"`
	Qty               int64  `json:"qty"`
	BuyPrice          int64  `json:"buy_price"`
	SellPrice         int64  `json:"sell_price"`
	BuyPostedAtMs     *int64 `json:"buy_posted_at_ms"`
	SellCompletedAtMs *int64 `json:"sell_completed_at_ms"`
	BuyCost           int64  `json:"buy_cost"`
	Tax               int64  `json:"tax"`
	SellRevenueNet    int64  `json:"sell_revenue_net"`
	Profit            int64  `json:"profit"`
	StandingMs        *int64 `json:"standing_ms"`
}

type flipItem struct {
	ItemID   int    `json:"item_id"`
	ItemName string `json:"item_name"`
	Qty      int64  `json:"qty"`
	Profit   int64  `json:"profit"`
	BuyCost  int64  `json:"buy_cost"`
	Tax      int64  `json:"tax"`
	Lots     []lot  `json:"lots"`
	LotCount int    `json:"lot_count"`
}

type totals struct {
	Qty      int64 `json:"qty"`
	Profit   int64 `json:"profit"`
	BuyCost  int64 `json:"buy_cost"`
	Tax      int64 `json:"tax"`
	LotCount int   `json:"lot_count"`
}

type flipsResponse struct {
	Items  []flipItem `json:"items"`
	Totals totals     `json:"totals"`
}

func findItem(t *testing.T, items []flipItem, itemID int) flipItem {
	t.Helper()
	for _, it := range items {
		if it.ItemID == itemID {
			return it
		}
	}
	t.Fatalf("item_id %d not found in %+v", itemID, items)
	return flipItem{}
}

func int64ptr(v int64) *int64 { return &v }

// topItemJSON mirrors matching.go's RankItems output: summarize()'s
// per-item group plus the two derived ratios.
type topItemJSON struct {
	ItemID        int      `json:"item_id"`
	Name          string   `json:"name"`
	Qty           int64    `json:"qty"`
	Profit        int64    `json:"profit"`
	BuyCost       int64    `json:"buy_cost"`
	Tax           int64    `json:"tax"`
	LotCount      int      `json:"lot_count"`
	ROI           *float64 `json:"roi"`
	ProfitPerUnit *float64 `json:"profit_per_unit"`
}

// TestTopItems covers GET /api/top-items, the last web endpoint with no
// test. It is the per-item aggregate behind the Top Earners view, so a Go
// port that mis-grouped lots or mis-derived `roi` would ship a wrong
// leaderboard with nothing failing.
//
// Two items, deliberately asymmetric so grouping and both ratios are
// falsifiable:
//
//	item 1: buy 20 @ 100 (cost 2000), sell 20 @ 200 in TWO sells of 10.
//	        tax/unit = floor(200*0.02) = 4, so tax = 20*4 = 80.
//	        profit = 20*200 - 80 - 2000 = 4000 - 80 - 2000 = 1920.
//	        lot_count = 2 (one lot per sell), roi = 1920/2000 = 0.96,
//	        profit_per_unit = 1920/20 = 96.
//	item 2: buy 5 @ 1000 (cost 5000), sell 5 @ 1100.
//	        tax/unit = floor(1100*0.02) = 22, so tax = 5*22 = 110.
//	        profit = 5*1100 - 110 - 5000 = 5500 - 110 - 5000 = 390.
//	        lot_count = 1, roi = 390/5000 = 0.078.
//
// lot_count distinguishes per-lot grouping from per-offer grouping, and the
// two ROIs are far enough apart (0.96 vs 0.078) that a port computing
// profit/revenue instead of profit/buy_cost fails loudly.
func TestTopItems(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")

	buyA := int64(1_000_000)
	buyB := int64(2_000_000)
	w.SeedOffers(t, []harness.GEOffer{
		harness.OfferRow("t-buy-1", true, 100, 20, "BOUGHT", &buyA, harness.OfferRowOpts{
			ItemID: 1, ItemName: "Fire rune",
		}),
		harness.OfferRow("t-sell-1a", false, 200, 10, "SOLD", int64ptr(1_500_000), harness.OfferRowOpts{
			ItemID: 1, ItemName: "Fire rune",
		}),
		harness.OfferRow("t-sell-1b", false, 200, 10, "SOLD", int64ptr(1_600_000), harness.OfferRowOpts{
			ItemID: 1, ItemName: "Fire rune",
		}),
		harness.OfferRow("t-buy-2", true, 1000, 5, "BOUGHT", &buyB, harness.OfferRowOpts{
			ItemID: 2, ItemName: "Nature rune",
		}),
		harness.OfferRow("t-sell-2", false, 1100, 5, "SOLD", int64ptr(2_500_000), harness.OfferRowOpts{
			ItemID: 2, ItemName: "Nature rune",
		}),
	})
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	status, body, err := srv.GetJSON("/api/top-items")
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v body=%s", status, err, body)
	}
	got := decodeJSON[struct {
		Items []topItemJSON `json:"items"`
	}](t, body)
	if len(got.Items) != 2 {
		t.Fatalf("expected one group per item, got %d: %+v", len(got.Items), got.Items)
	}
	byID := map[int]topItemJSON{}
	for _, it := range got.Items {
		byID[it.ItemID] = it
	}

	one, ok := byID[1]
	if !ok {
		t.Fatalf("no group for item 1: %+v", got.Items)
	}
	if one.Qty != 20 || one.Profit != 1920 || one.BuyCost != 2000 || one.Tax != 80 {
		t.Errorf("item 1: got qty=%d profit=%d buy_cost=%d tax=%d, want 20/1920/2000/80",
			one.Qty, one.Profit, one.BuyCost, one.Tax)
	}
	if one.LotCount != 2 {
		t.Errorf("item 1 sold across two sells: lot_count must be 2, got %d", one.LotCount)
	}
	if one.ROI == nil {
		t.Errorf("item 1 has nonzero buy_cost: roi must not be null")
	} else {
		harness.ApproxEqual(t, *one.ROI, 0.96, 1e-6, "item 1 roi")
	}
	if one.ProfitPerUnit == nil {
		t.Errorf("item 1 profit_per_unit must not be null")
	} else {
		harness.ApproxEqual(t, *one.ProfitPerUnit, 96, 1e-6, "item 1 profit_per_unit")
	}

	two, ok := byID[2]
	if !ok {
		t.Fatalf("no group for item 2: %+v", got.Items)
	}
	if two.Qty != 5 || two.Profit != 390 || two.BuyCost != 5000 || two.Tax != 110 {
		t.Errorf("item 2: got qty=%d profit=%d buy_cost=%d tax=%d, want 5/390/5000/110",
			two.Qty, two.Profit, two.BuyCost, two.Tax)
	}
	if two.ROI == nil {
		t.Errorf("item 2 roi must not be null")
	} else {
		harness.ApproxEqual(t, *two.ROI, 0.078, 1e-6, "item 2 roi")
	}

	// The range filter is the same epoch-SECONDS contract as /api/flips:
	// a window after every sell completed must return no groups at all.
	status, body, err = srv.GetJSON("/api/top-items?start=3000")
	if err != nil || status != 200 {
		t.Fatalf("filtered: status=%d err=%v body=%s", status, err, body)
	}
	filtered := decodeJSON[struct {
		Items []topItemJSON `json:"items"`
	}](t, body)
	if len(filtered.Items) != 0 {
		t.Errorf("start=3000 is after every sell: expected no groups, got %+v", filtered.Items)
	}
}
