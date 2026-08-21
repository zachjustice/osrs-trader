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
// background live-shortlist scheduler still starts unconditionally though
// (cfg is never nil when launched via the real CLI -- see api_shortlist_test.go's
// note on the unreachable 503 case), so every server still needs a reachable
// FLIP_API_BASE to stay hermetic (no real network calls) even here.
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
	// qty_filled participates (per matching.py's _PARTICIPATING_STATES).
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

	w.SeedOffers(t, []harness.GEOffer{buy1, buy2, sell, buy3, sell2, buyOnly, buy4, sell4, buy5, sell5})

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
		// 4, 5 (item 3 is buy-only, produces no lot).
		if len(result.Items) != 4 {
			t.Errorf("whitespace-only item filter should behave as no filter (4 items with lots), got %d: %+v",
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
