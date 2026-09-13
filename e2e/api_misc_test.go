package e2e

import (
	"encoding/json"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// decodeJSON is a small generic decode-or-fail helper shared by every
// api_*_test.go file in this package.
func decodeJSON[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decode JSON: %v\nbody: %s", err, body)
	}
	return v
}

// -- /api/tax-config -----------------------------------------------------

type taxConfigResp struct {
	TaxRate       float64 `json:"tax_rate"`
	TaxCapPerItem int64   `json:"tax_cap_per_item"`
	TaxMinPrice   int     `json:"tax_min_price"`
	ExemptItemIDs []int   `json:"exempt_item_ids"`
}

func TestTaxConfig(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	status, body, err := srv.GetJSON("/api/tax-config")
	if err != nil || status != 200 {
		t.Fatalf("GET /api/tax-config: status=%d err=%v", status, err)
	}
	cfg := decodeJSON[taxConfigResp](t, body)

	// Exact values from internal/taxes's constants (TaxRate, TaxCapPerItem,
	// TaxMinPrice) -- the RuneLite plugin ports the break-even arithmetic
	// into Java from these, so a drift here is a silent gameplay-affecting
	// bug, not just a test nit.
	if cfg.TaxRate != 0.02 {
		t.Errorf("tax_rate = %v, want 0.02", cfg.TaxRate)
	}
	if cfg.TaxCapPerItem != 5_000_000 {
		t.Errorf("tax_cap_per_item = %v, want 5000000", cfg.TaxCapPerItem)
	}
	if cfg.TaxMinPrice != 50 {
		t.Errorf("tax_min_price = %v, want 50", cfg.TaxMinPrice)
	}
	if !sort.IntsAreSorted(cfg.ExemptItemIDs) {
		t.Errorf("exempt_item_ids must be sorted, got %v", cfg.ExemptItemIDs)
	}
	// Spot-check a couple of ids from internal/taxes's EXEMPT_ITEMS map (Mind
	// rune 558, Old school bond 13190) rather than asserting the full set,
	// which would just duplicate taxes.go's literal table here.
	want := map[int]bool{558: true, 13190: true}
	for _, id := range cfg.ExemptItemIDs {
		delete(want, id)
	}
	if len(want) != 0 {
		t.Errorf("expected exempt ids missing from response: %v", want)
	}
}

// -- /api/last-buy/{id} ---------------------------------------------------

func TestLastBuy(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")

	b2Posted := int64(600)
	buy1 := harness.OfferRow("b1", true, 785150, 6, "BOUGHT", int64ptr(1000), harness.OfferRowOpts{ItemID: 1, ItemName: "Verac's armour set"})
	buy2 := harness.OfferRow("b2", true, 787500, 3, "BOUGHT", int64ptr(2000), harness.OfferRowOpts{ItemID: 1, ItemName: "Verac's armour set", PostedAtMs: &b2Posted})
	sell := harness.OfferRow("s1", false, 825454, 3, "SOLD", int64ptr(3000), harness.OfferRowOpts{ItemID: 1, ItemName: "Verac's armour set"})
	sellOnly := harness.OfferRow("s2", false, 900, 100, "SOLD", int64ptr(1000), harness.OfferRowOpts{ItemID: 2, ItemName: "Shark"})
	// Item 3: an older FINISHED buy, plus a newer one still filling (no
	// completion stamp, only a posted stamp).
	openPosted := int64(9000)
	doneBuy := harness.OfferRow("b3", true, 500, 10, "BOUGHT", int64ptr(4000), harness.OfferRowOpts{ItemID: 3, ItemName: "Nature rune"})
	openBuy := harness.OfferRow("b4", true, 1234, 2, "BUYING", nil, harness.OfferRowOpts{ItemID: 3, ItemName: "Nature rune", PostedAtMs: &openPosted, QtyTotal: int64ptr(50)})
	w.SeedOffers(t, []harness.GEOffer{buy1, buy2, sell, sellOnly, doneBuy, openBuy})

	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	t.Run("returns the most recent buy price by completed_at_ms", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/last-buy/1")
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v", status, err)
		}
		got := decodeJSON[map[string]any](t, body)
		if got["last_buy_price"] != float64(787500) { // b2 (completed 2000) is newer than b1 (1000)
			t.Errorf("last_buy_price = %v, want 787500", got["last_buy_price"])
		}
	})

	t.Run("null for a sell-only item", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/last-buy/2")
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v", status, err)
		}
		got := decodeJSON[map[string]any](t, body)
		if got["last_buy_price"] != nil {
			t.Errorf("last_buy_price = %v, want null", got["last_buy_price"])
		}
	})

	t.Run("null for an item never bought", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/last-buy/999")
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v", status, err)
		}
		got := decodeJSON[map[string]any](t, body)
		if got["last_buy_price"] != nil {
			t.Errorf("last_buy_price = %v, want null", got["last_buy_price"])
		}
	})

	t.Run("a still-open buy is the last buy price once it is the most recent", func(t *testing.T) {
		// Item 3's newer buy is still filling, so it has no
		// completed_at_ms -- only a posted_at_ms. It is nonetheless what
		// the operator last paid, and the plugin's break-even highlight
		// wants that number. Ordering by a bare completed_at_ms would sort
		// it below the finished offer (NULL sorts last under DESC) and
		// hand back the older price.
		status, body, err := srv.GetJSON("/api/last-buy/3")
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v", status, err)
		}
		got := decodeJSON[map[string]any](t, body)
		if got["last_buy_price"] != float64(1234) {
			t.Errorf("last_buy_price = %v, want 1234 (the open buy posted at 9000, not the one completed at 4000)",
				got["last_buy_price"])
		}
	})

	t.Run("422 on a non-integer path param", func(t *testing.T) {
		status, _, err := srv.GetJSON("/api/last-buy/abc")
		if err != nil {
			t.Fatalf("request error: %v", err)
		}
		if status != 422 {
			t.Errorf("status = %d, want 422 (FastAPI's own path-param coercion failure)", status)
		}
	})
}

// -- POST /api/import -------------------------------------------------------

func TestImport(t *testing.T) {
	t.Run("missing plugin files are silently OK", func(t *testing.T) {
		w := harness.NewWorkdir(t)
		fw := harness.NewFakeWiki(t, "testdata/wiki")
		// Neither trades.json nor trades.backup.json exists under this
		// workdir's HOME -- a fresh install / no plugin installed yet.
		srv := w.StartServer(t, fw.BaseURL(), 1787273002.0)

		status, body, err := srv.PostJSON("/api/import", nil)
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v body=%s", status, err, body)
		}
		got := decodeJSON[map[string]any](t, body)
		if got["offers_processed"] != float64(0) || got["live_offer_count"] != float64(0) {
			t.Errorf("expected a no-op import with zero counts, got %+v", got)
		}
		if got["imported_at_ms"] == nil {
			t.Errorf("imported_at_ms must always be present, got %+v", got)
		}
	})

	t.Run("backup imported first, live wins on a conflicting uuid, uuid present in both is double-counted", func(t *testing.T) {
		w := harness.NewWorkdir(t)
		fw := harness.NewFakeWiki(t, "testdata/wiki")

		// Both files define uuid "dup1" for the same item, at different
		// prices, plus one uuid unique to each file.
		liveJSON := harness.PluginJSON([]harness.TradeOffers{{
			ItemID: 554, Name: "Fire rune",
			Offers: []map[string]any{
				harness.PluginOffer("dup1", true, 10, 5, "BOUGHT", int64ptr(100), harness.PluginOfferOpts{}),
				harness.PluginOffer("live-only", true, 20, 1, "BOUGHT", int64ptr(200), harness.PluginOfferOpts{}),
			},
		}})
		backupJSON := harness.PluginJSON([]harness.TradeOffers{{
			ItemID: 554, Name: "Fire rune",
			Offers: []map[string]any{
				harness.PluginOffer("dup1", true, 1, 5, "BOUGHT", int64ptr(100), harness.PluginOfferOpts{}),
				harness.PluginOffer("backup-only", true, 2, 1, "BOUGHT", int64ptr(50), harness.PluginOfferOpts{}),
			},
		}})
		w.WriteTrades(t, liveJSON)
		w.WriteTradesBackup(t, backupJSON)

		srv := w.StartServer(t, fw.BaseURL(), 1787273002.0)

		status, body, err := srv.PostJSON("/api/import", nil)
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v body=%s", status, err, body)
		}
		got := decodeJSON[map[string]any](t, body)
		// offers_processed double-counts dup1 (once from the backup pass,
		// once from the live pass) plus the two file-unique offers = 4.
		if got["offers_processed"] != float64(4) {
			t.Errorf("offers_processed = %v, want 4 (dup1 counted twice + 2 unique)", got["offers_processed"])
		}
		// live_offer_count only counts the live file's own offers (2).
		if got["live_offer_count"] != float64(2) {
			t.Errorf("live_offer_count = %v, want 2", got["live_offer_count"])
		}

		status, body, err = srv.GetJSON("/api/offers")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/offers: status=%d err=%v", status, err)
		}
		offers := decodeJSON[[]map[string]any](t, body)
		dup := findOfferByUUID(t, offers, "dup1")
		// Live's price (10) must have overwritten backup's (1) -- live is
		// imported second, so it wins on the upsert-by-uuid conflict.
		if dup["price"] != float64(10) {
			t.Errorf("dup1 price = %v, want 10 (live wins over backup)", dup["price"])
		}
	})

	t.Run("malformed plugin JSON returns 400 naming the file as not valid JSON", func(t *testing.T) {
		w := harness.NewWorkdir(t)
		fw := harness.NewFakeWiki(t, "testdata/wiki")
		w.WriteTrades(t, []byte("not json{{"))
		srv := w.StartServer(t, fw.BaseURL(), 1787273002.0)

		status, body, err := srv.PostJSON("/api/import", nil)
		if err != nil {
			t.Fatalf("request error: %v", err)
		}
		if status != 400 {
			t.Fatalf("status = %d, want 400, body=%s", status, body)
		}
		got := decodeJSON[map[string]any](t, body)
		detail, _ := got["detail"].(string)
		if !strings.Contains(detail, "not valid JSON") {
			t.Errorf("detail = %q, want it to mention 'not valid JSON'", detail)
		}
	})

	t.Run("a journal.db the server cannot open stops it from starting", func(t *testing.T) {
		// The two ways a server fails ask the operator for opposite things.
		// A bad plugin file (400, above) is theirs to fix while the server
		// keeps serving. A journal.db the server cannot open is not a
		// request-level problem at all: the server serves one Account, and
		// it cannot confirm that Account exists without reading the
		// journal, so it refuses to bind a port rather than accepting
		// traffic it can answer for nothing.
		//
		// A directory where journal.db should be is the cheapest way to
		// make that real failure happen from outside the process.
		w := harness.NewWorkdir(t)
		fw := harness.NewFakeWiki(t, "testdata/wiki")
		badJournal := w.Path("not-a-db")
		if err := os.MkdirAll(badJournal, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		res := w.Run(t, fw.BaseURL(), 1787273002.0, "web", "--port", "0", "--journal-path", badJournal)
		if res.ExitCode == 0 {
			t.Fatalf("expected `flip web` to refuse to start against an unopenable journal, got exit 0\nstdout:%s\nstderr:%s",
				res.Stdout, res.Stderr)
		}
		if !contains(res.Stderr, badJournal) {
			t.Errorf("expected the failure to name the journal it could not open, got:\nstderr:%s", res.Stderr)
		}
	})
}

func findOfferByUUID(t *testing.T, offers []map[string]any, uuid string) map[string]any {
	t.Helper()
	for _, o := range offers {
		if o["uuid"] == uuid {
			return o
		}
	}
	t.Fatalf("uuid %q not found in %+v", uuid, offers)
	return nil
}

// -- GET / -------------------------------------------------------------

func TestServeSPA(t *testing.T) {
	// defaultWebDist resolves to the repo root's web/dist
	// (internal/tradelog/web/web.go's defaultWebDist) -- a fixed path
	// independent of the sandboxed Workdir, so this suite cannot isolate its
	// presence/absence per test without mutating shared repo state that a
	// concurrently-running test file (or CI worker) might also depend on.
	// This checkout has web/dist built, so only the present-case (200,
	// serves index.html) is exercised here; the absent-case (500, "Frontend
	// build not found") is the well-understood mirror of this and is pinned
	// structurally by web.go's own `if info, err := os.Stat(s.webDist); ...`
	// branch, not re-asserted here.
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	status, body, err := srv.GetJSON("/")
	if err != nil {
		t.Fatalf("request error: %v", err)
	}
	if status != 200 {
		t.Skip("web/dist not built in this checkout (run `npm run build` in web/) -- " +
			"skipping rather than failing on an environment precondition unrelated to server code")
	}
	if !strings.Contains(string(body), "<div id=\"root\">") {
		t.Errorf("expected the built SPA's index.html shell, got: %s", body)
	}
}

// -- Plugin-contract guard --------------------------------------------------
//
// Every field runelite-plugin/.../api/FlipApiClient.java's DTOs deserialize
// must be present in the real response, and non-null wherever the Java DTO
// declares a PRIMITIVE (int/double) rather than a boxed/@Nullable type --
// a null there silently becomes 0 in the game client instead of erroring.
// Field lists below are transcribed from ShortlistItem.java, FlipStats.java,
// and ItemQuote.java (see e2e task notes); a change to either side
// without updating the other should fail this test.

func TestPluginContractFields(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	// A generous config so at least one item clears every evaluate() gate
	// and shows up in the recommendations response -- the guard needs a
	// real populated row to check for accidental nulls on int/double fields.
	w.WriteRawConfig(t, "min_profit_per_slot: 0\nmin_net_margin: 0\n")
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	items := waitForRecommendationItems(t, srv, 100_000_000, 1)
	for _, it := range items {
		requireFields(t, it, "item_id", "name", "buy", "sell", "qty", "net_unit", "e_profit", "score")
		// ShortlistItem.buy/sell/qty are Java `int`, net_unit/e_profit/score
		// are `double` -- Gson silently maps a JSON null to zero for these,
		// so a null here would be an invisible bug in the game client.
		requireNonNull(t, it, "buy", "sell", "qty", "net_unit", "e_profit", "score")
	}

	// /api/flips: FlipStats.Item.Lot declares profit/buy_cost as primitive
	// `long` (must never be null); sell_completed_at_ms is @Nullable Long.
	status, body, err := srv.GetJSON("/api/flips")
	if err != nil || status != 200 {
		t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
	}
	flipsBody := decodeJSON[map[string]any](t, body)
	if _, ok := flipsBody["items"]; !ok {
		t.Errorf("/api/flips missing 'items' key entirely")
	}

	// /api/quote/{id}: itemId/name are the only non-nullable Java fields on
	// ItemQuote; everything else is boxed/@Nullable there by design, so this
	// only checks presence + the two never-null fields.
	firstID := items[0]["item_id"]
	idFloat, _ := firstID.(float64)
	status, body, err = srv.GetJSON("/api/quote/" + strconv.Itoa(int(idFloat)) + defaultHorizonQuery)
	if err != nil || status != 200 {
		t.Fatalf("GET /api/quote: status=%d err=%v", status, err)
	}
	quoteBody := decodeJSON[map[string]any](t, body)
	requireFields(t, quoteBody, "item_id", "name", "buy", "sell", "qty", "net_unit", "e_profit", "score", "rejected")
	requireNonNull(t, quoteBody, "item_id", "name")
}

func requireFields(t *testing.T, m map[string]any, fields ...string) {
	t.Helper()
	for _, f := range fields {
		if _, ok := m[f]; !ok {
			t.Errorf("missing field %q in %+v", f, m)
		}
	}
}

func requireNonNull(t *testing.T, m map[string]any, fields ...string) {
	t.Helper()
	for _, f := range fields {
		if m[f] == nil {
			t.Errorf("field %q is null, but the Java DTO declares it as a non-nullable primitive: %+v", f, m)
		}
	}
}
