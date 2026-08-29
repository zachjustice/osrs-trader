package e2e

import (
	"strconv"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// TestQuote503WithoutConfig documents a case from the plan's API case table
// that this suite CANNOT exercise as a black box, and why.
//
// internal/tradelog/web's `NewServer` with a nil Hooks does return 503 from
// /api/quote (see the Hooks doc comment in shortlist.go), but that code path
// is only reachable by constructing a Server directly with nil Hooks -- a
// white-box Go call this suite must never make. The real `flip web` CLI
// command (cmd/flip/web.go's `newWebCmd`) ALWAYS resolves a Config via
// `resolveConfig` before constructing the Server/Hooks, and `resolveConfig`/
// `config.LoadConfig` either return a real Config or fail (crashing the
// process with a nonzero exit, never starting a server) -- there is no
// CLI flag or config state that leaves `Hooks` nil while still serving
// requests. So a real `flip web` subprocess can never produce this 503;
// it is not a harness bug, just a case the CLI's own contract makes
// unreachable from outside. Left as a documented skip rather than deleted,
// so a future CLI change that DOES add such a path (e.g. "start without a
// config") has a place to plug the real assertion back in.
func TestQuote503WithoutConfig(t *testing.T) {
	t.Skip("unreachable via the real `flip web` CLI: cfg is never nil " +
		"(load_config always returns a Config or raises before a server exists) -- see comment above")
}

func TestQuote404UnknownItem(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	// No SeedMarket: an item absent from /mapping 404s before market.db is
	// ever consulted, so a fully-seeded market.db adds nothing to this case.
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	status, _, err := srv.GetJSON("/api/quote/999999999" + defaultHorizonQuery)
	if err != nil {
		t.Fatalf("request error: %v", err)
	}
	if status != 404 {
		t.Errorf("status = %d, want 404 for an item id absent from /mapping", status)
	}
}

// TestQuoteRejectedItemStillPriced: an item that fails an evaluate() check
// still gets a real buy/sell/qty from `best` (checks run AFTER best is
// fitted, see evaluate.Evaluation.rejected), so the quote endpoint must
// still price it -- `rejected` flags it as unvetted, it does not blank the
// numbers. Confirmed against the real pipeline by hand (`flip explain 554`
// with the DEFAULT config): Fire rune passes every check except
// min_profit (cycle profit 26,133 < the 50,000 floor), landing on
// buy=4 sell=5 qty=5319.
func TestQuoteRejectedItemStillPriced(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))
	// Default config (min_profit_per_slot: 50,000) -- deliberately NOT
	// loosened, so Fire rune fails min_profit while still getting priced.
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	status, body, err := srv.GetJSON("/api/quote/554" + defaultHorizonQuery)
	if err != nil || status != 200 {
		t.Fatalf("GET /api/quote/554: status=%d err=%v body=%s", status, err, body)
	}
	q := decodeJSON[map[string]any](t, body)
	if q["rejected"] == nil {
		t.Fatalf("expected Fire rune to be rejected under the default config, got %+v", q)
	}
	if q["buy"] == nil || q["sell"] == nil || q["qty"] == nil {
		t.Errorf("a rejected item must still be priced (buy/sell/qty non-null), got %+v", q)
	}
}

// TestQuoteLiveCappingAndBuyLimit covers live_capped, the remaining_slots==0
// force-to-zero rule, and buy-limit capping, all against the real evaluate()
// pipeline for item 561 (Nature rune, buy_limit=18000 per testdata/wiki's
// trimmed mapping) with a loosened profit floor so it reliably clears every
// evaluate() gate (verified by hand: `flip explain 561` with
// min_profit_per_slot/min_net_margin at 0 -> buy=145 sell=149 qty=11929).
func TestQuoteLiveCappingAndBuyLimit(t *testing.T) {
	const itemID = 561
	const fullQty = 11929 // the pipeline's raw, uncapped size at this fixture snapshot

	t.Run("gold-capped but survives: live_capped true, qty < full_qty", func(t *testing.T) {
		w := harness.NewWorkdir(t)
		fw := harness.NewFakeWiki(t, "testdata/wiki")
		w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))
		// available_gold(100,000) / buy_price(145) ~= 689 units, far below
		// full_qty -- gold, not the buy limit, must be the binding
		// constraint here.
		w.WriteRawConfig(t, "min_profit_per_slot: 0\nmin_net_margin: 0\navailable_gold: 100000\n")
		srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

		status, body, err := srv.GetJSON("/api/quote/561" + defaultHorizonQuery)
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v body=%s", status, err, body)
		}
		q := decodeJSON[map[string]any](t, body)
		qty, _ := q["qty"].(float64)
		full, _ := q["full_qty"].(float64)
		if q["live_capped"] != true {
			t.Errorf("live_capped = %v, want true (gold-capped)", q["live_capped"])
		}
		if !(qty > 0 && qty < full) {
			t.Errorf("expected 0 < qty(%v) < full_qty(%v)", qty, full)
		}
		if q["buy"] == nil || q["sell"] == nil || q["net_unit"] == nil {
			t.Errorf("buy/sell/net_unit must remain the raw fitted values even when qty is capped: %+v", q)
		}
	})

	t.Run("remaining_slots == 0 forces qty/e_profit/score to 0 but keeps buy/sell/net_unit", func(t *testing.T) {
		w := harness.NewWorkdir(t)
		fw := harness.NewFakeWiki(t, "testdata/wiki")
		w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))
		w.WriteRawConfig(t, "min_profit_per_slot: 0\nmin_net_margin: 0\n")
		// Fill all 8 GE slots with open (non-terminal) offers so
		// _live_remaining computes remaining_slots = 0.
		offers := make([]harness.GEOffer, 0, 8)
		for slot := 0; slot < 8; slot++ {
			o := harness.OfferRow(
				"open-slot-"+strconv.Itoa(slot), true, 1, 0, "BUYING", nil,
				harness.OfferRowOpts{ItemID: 9999, ItemName: "Placeholder", QtyTotal: int64ptr(1)},
			)
			s := slot
			o.Slot = &s
			offers = append(offers, o)
		}
		w.SeedOffers(t, offers)
		srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

		status, body, err := srv.GetJSON("/api/quote/561" + defaultHorizonQuery)
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v body=%s", status, err, body)
		}
		q := decodeJSON[map[string]any](t, body)
		if q["remaining_slots"] != float64(0) {
			t.Fatalf("test setup failed: remaining_slots = %v, want 0", q["remaining_slots"])
		}
		if q["qty"] != float64(0) || q["e_profit"] != float64(0) || q["score"] != float64(0) {
			t.Errorf("expected qty/e_profit/score all 0 with no free slots, got qty=%v e_profit=%v score=%v",
				q["qty"], q["e_profit"], q["score"])
		}
		if q["live_capped"] != true {
			t.Errorf("live_capped should be true (qty 0 != full_qty), got %v", q["live_capped"])
		}
		if q["buy"] == nil || q["sell"] == nil || q["net_unit"] == nil {
			t.Errorf("buy/sell/net_unit must stay the raw fitted reference values even at qty 0: %+v", q)
		}
	})

	t.Run("buy-limit capping: remaining_buy_limit binds below full_qty", func(t *testing.T) {
		w := harness.NewWorkdir(t)
		fw := harness.NewFakeWiki(t, "testdata/wiki")
		w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))
		w.WriteRawConfig(t, "min_profit_per_slot: 0\nmin_net_margin: 0\n")
		// 17,990 of the 18,000 buy limit already consumed within the
		// trailing 4h window (BUY_LIMIT_WINDOW_HOURS) -- only 10 left,
		// far below full_qty(11929) and comfortably affordable in gold.
		recentBuyCompletedAt := int64(1787273002_000 - 1_000_000) // well within the last 4h
		w.SeedOffers(t, []harness.GEOffer{
			harness.OfferRow("recent-buy", true, 145, 17990, "BOUGHT", &recentBuyCompletedAt,
				harness.OfferRowOpts{ItemID: itemID, ItemName: "Nature rune"}),
		})
		srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

		status, body, err := srv.GetJSON("/api/quote/561" + defaultHorizonQuery)
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v body=%s", status, err, body)
		}
		q := decodeJSON[map[string]any](t, body)
		if q["remaining_buy_limit"] != float64(10) {
			t.Fatalf("test setup failed: remaining_buy_limit = %v, want 10 (18000 - 17990)", q["remaining_buy_limit"])
		}
		qty, _ := q["qty"].(float64)
		if qty > 10 {
			t.Errorf("qty(%v) must not exceed remaining_buy_limit(10)", qty)
		}
		if q["live_capped"] != true {
			t.Errorf("live_capped should be true (buy-limit capped), got %v", q["live_capped"])
		}
	})
}
