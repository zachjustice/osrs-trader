package conformance

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/conformance/harness"
)

// waitForRecommendationItems polls /api/recommendations?gold=<gold> until
// its "items" array holds at least min entries, or fails the test after a
// generous timeout. This doubles as "wait for the background scheduler's
// first tick to land": before that tick, s.liveShortlistPicks is empty, so
// /api/recommendations answers 200 with an empty items array rather than
// erroring -- the poll below just keeps retrying until enough items show up.
func waitForRecommendationItems(t *testing.T, srv *harness.Server, gold int64, min int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var lastBody []byte
	for time.Now().Before(deadline) {
		status, body, err := srv.GetJSON(fmt.Sprintf("/api/recommendations?gold=%d", gold))
		if err == nil && status == 200 {
			resp := decodeJSON[map[string]any](t, body)
			if items, ok := resp["items"].([]any); ok && len(items) >= min {
				out := make([]map[string]any, len(items))
				for i, it := range items {
					out[i] = it.(map[string]any)
				}
				return out
			}
			lastBody = body
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("recommendations never reached %d items within 15s; last body: %s", min, lastBody)
	return nil
}

// newDelayedWiki wraps a FakeWiki behind a reverse proxy that stalls the
// FIRST /mapping request for `delay`, then forwards everything (including
// later /mapping requests) straight through. This exists to make the
// "nulls before the first scheduler tick" case deterministic: without an
// artificial stall, the tick (a handful of localhost HTTP calls) can
// complete before the test's very first poll, making that race untestable.
func newDelayedWiki(t *testing.T, fw *harness.FakeWiki, delay time.Duration) string {
	t.Helper()
	target, err := url.Parse(fw.BaseURL())
	if err != nil {
		t.Fatalf("parse fake wiki URL: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	// The delayed /mapping request often outlives the test (the server
	// subprocess gets killed by t.Cleanup mid-sleep), which logs a noisy
	// "context canceled" to the default logger -- silence it, it's expected.
	proxy.ErrorLog = log.New(io.Discard, "", 0)
	var once sync.Once
	mux := http.NewServeMux()
	mux.HandleFunc("/mapping", func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { time.Sleep(delay) })
		proxy.ServeHTTP(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestRecommendationsBeforeFirstTick asserts the documented pre-tick shape:
// run_id/generated_at null, items empty (internal/tradelog/web's
// Server.liveShortlist initial value, shortlist.go, which /api/recommendations
// reads run_id/generated_at from -- see handleRecommendations's own doc
// comment).
func TestRecommendationsBeforeFirstTick(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	delayedBase := newDelayedWiki(t, fw, 3*time.Second)

	srv := w.StartServer(t, delayedBase, 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))
	// StartServer only waits on /api/tax-config, which has no dependency on
	// the scheduler's first pipeline run -- so this request should race
	// ahead of the (deliberately stalled) first tick.
	status, body, err := srv.GetJSON("/api/recommendations?gold=1000000")
	if err != nil || status != 200 {
		t.Fatalf("GET /api/recommendations: status=%d err=%v", status, err)
	}
	resp := decodeJSON[map[string]any](t, body)
	if resp["run_id"] != nil {
		t.Errorf("run_id should be null before the first scheduler tick, got %v", resp["run_id"])
	}
	if resp["generated_at"] != nil {
		t.Errorf("generated_at should be null before the first scheduler tick, got %v", resp["generated_at"])
	}
	items, ok := resp["items"].([]any)
	if !ok || len(items) != 0 {
		t.Errorf("items should be an empty array before the first scheduler tick, got %v", resp["items"])
	}
}

// TestRecommendationsItemFields asserts the full populated shape once the
// scheduler's first tick lands: run_id/generated_at set, and every item
// carries every field _serialize_shortlist emits.
func TestRecommendationsItemFields(t *testing.T) {
	srv := startRecommendationsServer(t)

	items := waitForRecommendationItems(t, srv, 100_000_000, 1)

	status, body, err := srv.GetJSON("/api/recommendations?gold=100000000")
	if err != nil || status != 200 {
		t.Fatalf("GET /api/recommendations: status=%d err=%v", status, err)
	}
	resp := decodeJSON[map[string]any](t, body)
	if resp["run_id"] == nil {
		t.Error("run_id should be populated after the first scheduler tick")
	}
	if resp["generated_at"] == nil {
		t.Error("generated_at should be populated after the first scheduler tick")
	}

	wantFields := []string{
		"item_id", "name", "buy", "sell", "qty", "net_unit", "e_profit", "score",
		"insta_buy", "insta_sell", "last_buy_price", "last_sell_price",
	}
	for _, it := range items {
		for _, f := range wantFields {
			if _, ok := it[f]; !ok {
				t.Errorf("recommendation item missing field %q: %+v", f, it)
			}
		}
	}
}

// TestRecommendationsRunIDStableAcrossOfferPush pins that run_id/generated_at
// only ever move on a new scheduler tick, never on an offer push -- the
// RuneLite plugin resets its skip pointer whenever run_id changes, and a
// budget-only refresh (refreshLiveBudget, triggered by POST /api/offers)
// must not trigger that, since the item scores/prices it reads run_id/
// generated_at from are unchanged; only the allocated qty/e_profit/score in
// the response body can move with the caller's own gold.
func TestRecommendationsRunIDStableAcrossOfferPush(t *testing.T) {
	srv := startRecommendationsServer(t)

	waitForRecommendationItems(t, srv, 100_000_000, 1)
	before := decodeJSON[map[string]any](t, func() []byte {
		_, body, err := srv.GetJSON("/api/recommendations?gold=100000000")
		if err != nil {
			t.Fatalf("GET /api/recommendations: %v", err)
		}
		return body
	}())

	status, _, err := srv.PostJSON("/api/offers", []map[string]any{
		{"id": 554, "name": "Fire rune", "offer": harness.PluginOffer(
			"pushed-1", true, 4, 10, "BOUGHT", int64ptr(1787273000000), harness.PluginOfferOpts{},
		)},
	})
	if err != nil || status != 200 {
		t.Fatalf("POST /api/offers: status=%d err=%v", status, err)
	}

	_, body, err := srv.GetJSON("/api/recommendations?gold=100000000")
	if err != nil {
		t.Fatalf("GET /api/recommendations: %v", err)
	}
	after := decodeJSON[map[string]any](t, body)
	if after["run_id"] != before["run_id"] {
		t.Errorf("run_id changed after POST /api/offers (%v -> %v); an offer push must not change it "+
			"(the RuneLite plugin resets its skip pointer on run_id change)", before["run_id"], after["run_id"])
	}
	if after["generated_at"] != before["generated_at"] {
		t.Errorf("generated_at changed after POST /api/offers (%v -> %v)", before["generated_at"], after["generated_at"])
	}
}

func startRecommendationsServer(t *testing.T) *harness.Server {
	t.Helper()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	// Same permissive config TestShortlistAfterTick uses: the default
	// min_profit_per_slot (50,000) is too strict for this thin ~3-day
	// fixture window for more than a handful of items to clear every gate.
	w.WriteRawConfig(t, "min_profit_per_slot: 0\nmin_net_margin: 0\n")
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))
	return w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))
}

// TestRecommendationsMissingGoldIsError pins Change 1's "do not guess" rule:
// gold is required, and an absent value must fail the request rather than
// silently falling back to some server-resolved figure.
func TestRecommendationsMissingGoldIsError(t *testing.T) {
	srv := startRecommendationsServer(t)
	waitForRecommendationItems(t, srv, 100_000_000, 1)

	status, body, err := srv.GetJSON("/api/recommendations")
	if err != nil {
		t.Fatalf("GET /api/recommendations: %v", err)
	}
	if status < 400 || status >= 500 {
		t.Errorf("status = %d, want a 4xx error for missing gold, body=%s", status, body)
	}

	status, body, err = srv.GetJSON("/api/recommendations?gold=not-a-number")
	if err != nil {
		t.Fatalf("GET /api/recommendations?gold=not-a-number: %v", err)
	}
	if status < 400 || status >= 500 {
		t.Errorf("status = %d, want a 4xx error for unparseable gold, body=%s", status, body)
	}
}

// TestRecommendationsQtyGrowsWithGold covers Change 1's own acceptance
// check: ask with a small gold figure, then a large one, and every item
// common to both responses must not shrink -- with at least one item
// growing strictly. Item order may legitimately change between the two
// calls (a differently-sized portfolio can re-rank), so this matches items
// by id rather than by position.
func TestRecommendationsQtyGrowsWithGold(t *testing.T) {
	srv := startRecommendationsServer(t)

	small := waitForRecommendationItems(t, srv, 20_000, 1)
	large := waitForRecommendationItems(t, srv, 100_000_000, 1)

	smallQty := map[int64]float64{}
	for _, it := range small {
		id := int64(it["item_id"].(float64))
		smallQty[id] = it["qty"].(float64)
	}

	grew := false
	for _, it := range large {
		id := int64(it["item_id"].(float64))
		largeQty := it["qty"].(float64)
		if sq, ok := smallQty[id]; ok {
			if largeQty < sq {
				t.Errorf("item %d qty shrank with more gold: small-gold qty=%v, large-gold qty=%v", id, sq, largeQty)
			}
			if largeQty > sq {
				grew = true
			}
		}
	}
	if !grew {
		t.Errorf("no common item's quantity grew between small gold (20,000) and large gold (100,000,000); "+
			"small=%v large=%v", small, large)
	}
}

// TestRecommendationsSkipMovesSecondItemUp covers Change 2's own
// acceptance check: note the second item and its quantity, then ask again
// with the first item's id in skip. The second item must move to the
// front, with a quantity that's the same or larger -- freeing the first
// item's share of the budget can only help the next item in line.
func TestRecommendationsSkipMovesSecondItemUp(t *testing.T) {
	srv := startRecommendationsServer(t)

	// A large gold figure first, purely to learn the natural ranking and
	// each item's full (uncapped) cost -- this fixture's item set/prices
	// aren't hardcoded here, so the budget for the real test is derived
	// from what the server itself reports.
	ranked := waitForRecommendationItems(t, srv, 100_000_000, 2)
	first, second := ranked[0], ranked[1]
	firstID := int64(first["item_id"].(float64))
	firstCost := int64(first["buy"].(float64)) * int64(first["qty"].(float64))
	secondCost := int64(second["buy"].(float64)) * int64(second["qty"].(float64))

	// Enough gold to buy the first item in full, plus a third of the
	// second item's full cost -- forces the second item to be capped
	// down while the first item is still in the running.
	budget := firstCost + secondCost/3
	if budget <= firstCost {
		budget = firstCost + 1
	}

	before := waitForRecommendationItems(t, srv, budget, 1)
	var beforeSecondID int64
	var beforeSecondQty float64
	found := false
	for _, it := range before {
		id := int64(it["item_id"].(float64))
		if id != firstID {
			beforeSecondID = id
			beforeSecondQty = it["qty"].(float64)
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected an item other than %d in the unfiltered response at budget=%d: %v", firstID, budget, before)
	}

	status, body, err := srv.GetJSON(fmt.Sprintf("/api/recommendations?gold=%d&skip=%d", budget, firstID))
	if err != nil || status != 200 {
		t.Fatalf("GET /api/recommendations with skip: status=%d err=%v body=%s", status, err, body)
	}
	resp := decodeJSON[map[string]any](t, body)
	items, _ := resp["items"].([]any)
	if len(items) == 0 {
		t.Fatalf("expected a non-empty response after skipping item %d", firstID)
	}
	after := items[0].(map[string]any)
	afterID := int64(after["item_id"].(float64))
	afterQty := after["qty"].(float64)

	if afterID != beforeSecondID {
		t.Errorf("expected item %d to move to the front after skipping %d, got item %d", beforeSecondID, firstID, afterID)
	}
	if afterQty < beforeSecondQty {
		t.Errorf("item %d's qty shrank after skipping %d: before=%v, after=%v", beforeSecondID, firstID, beforeSecondQty, afterQty)
	}
	for _, raw := range items {
		it := raw.(map[string]any)
		if int64(it["item_id"].(float64)) == firstID {
			t.Errorf("skipped item %d must not appear in the response: %v", firstID, items)
		}
	}
}

// TestRecommendationsSkipEveryItemFallsBackToFullSet covers Change 2's
// empty-panel guard: put every returned item in skip, and the response
// must not come back empty.
func TestRecommendationsSkipEveryItemFallsBackToFullSet(t *testing.T) {
	srv := startRecommendationsServer(t)

	items := waitForRecommendationItems(t, srv, 100_000_000, 1)
	skip := ""
	for i, it := range items {
		if i > 0 {
			skip += ","
		}
		skip += fmt.Sprintf("%d", int64(it["item_id"].(float64)))
	}

	status, body, err := srv.GetJSON(fmt.Sprintf("/api/recommendations?gold=100000000&skip=%s", skip))
	if err != nil || status != 200 {
		t.Fatalf("GET /api/recommendations with every item skipped: status=%d err=%v body=%s", status, err, body)
	}
	resp := decodeJSON[map[string]any](t, body)
	got, _ := resp["items"].([]any)
	if len(got) == 0 {
		t.Errorf("response was empty after skipping every returned item; the empty-panel guard must fall back to the full set")
	}
}
