package conformance

import (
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

// -- shared polling helper --------------------------------------------------

// waitForLiveShortlistItems polls /api/live-shortlist until its "items"
// array is non-empty (i.e. the background scheduler's first tick has landed
// AND at least one item cleared every evaluate() gate), or fails the test
// after a generous timeout. The scheduler tick involves real HTTP round
// trips to the fake wiki plus a full evaluate() pass over the prefiltered
// item set, so this can take a couple of seconds even against a local
// httptest server.
func waitForLiveShortlistItems(t *testing.T, srv *harness.Server) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var lastBody []byte
	for time.Now().Before(deadline) {
		status, body, err := srv.GetJSON("/api/live-shortlist")
		if err == nil && status == 200 {
			resp := decodeJSON[map[string]any](t, body)
			if items, ok := resp["items"].([]any); ok && len(items) > 0 {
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
	t.Fatalf("live-shortlist never populated within 15s; last body: %s", lastBody)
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

// TestShortlistBeforeFirstTick asserts the documented pre-tick shape:
// run_id/generated_at null, items empty (internal/tradelog/web's
// Server.liveShortlist initial value, shortlist.go).
func TestShortlistBeforeFirstTick(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	delayedBase := newDelayedWiki(t, fw, 3*time.Second)

	srv := w.StartServer(t, delayedBase, 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))
	// StartServer only waits on /api/tax-config, which has no dependency on
	// the scheduler's first pipeline run -- so this request should race
	// ahead of the (deliberately stalled) first tick.
	status, body, err := srv.GetJSON("/api/live-shortlist")
	if err != nil || status != 200 {
		t.Fatalf("GET /api/live-shortlist: status=%d err=%v", status, err)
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

// TestShortlistAfterTick asserts the full populated shape once the
// scheduler's first tick lands: run_id/generated_at set, and every item
// carries all 12 fields _serialize_shortlist emits.
func TestShortlistAfterTick(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	// A permissive config so at least one of the 52 fixture items clears
	// every evaluate() gate -- the default min_profit_per_slot (50,000) is
	// too strict for this thin ~3-day fixture window (verified by hand:
	// e.g. Fire rune's cycle profit tops out around 26k against the
	// fixture data).
	w.WriteRawConfig(t, "min_profit_per_slot: 0\nmin_net_margin: 0\n")
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	items := waitForLiveShortlistItems(t, srv)

	status, body, err := srv.GetJSON("/api/live-shortlist")
	if err != nil || status != 200 {
		t.Fatalf("GET /api/live-shortlist: status=%d err=%v", status, err)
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
				t.Errorf("shortlist item missing field %q: %+v", f, it)
			}
		}
	}
}

// TestShortlistBudgetRefreshKeepsRunID exercises the specific reason
// refreshLiveBudget exists (shortlist.go's own doc comment on it): POST
// /api/gold and POST /api/offers must re-fit remaining_gold/remaining_slots
// against the ALREADY-evaluated item set immediately, without waiting for
// the next 300s scheduler tick, and crucially without changing run_id --
// the RuneLite plugin resets its skip pointer whenever run_id changes, and
// a budget-only refresh must not trigger that (the item scores/prices are
// unchanged; only qty/e_profit/score/remaining_* can move).
func TestShortlistBudgetRefreshKeepsRunID(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteRawConfig(t, "min_profit_per_slot: 0\nmin_net_margin: 0\n")
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	waitForLiveShortlistItems(t, srv)
	_, body, err := srv.GetJSON("/api/live-shortlist")
	if err != nil {
		t.Fatalf("GET /api/live-shortlist: %v", err)
	}
	before := decodeJSON[map[string]any](t, body)
	beforeRunID := before["run_id"]
	beforeGold := before["remaining_gold"]

	status, _, err := srv.PostJSON("/api/gold", map[string]any{"gold": 111})
	if err != nil || status != 200 {
		t.Fatalf("POST /api/gold: status=%d err=%v", status, err)
	}

	_, body, err = srv.GetJSON("/api/live-shortlist")
	if err != nil {
		t.Fatalf("GET /api/live-shortlist: %v", err)
	}
	afterGold := decodeJSON[map[string]any](t, body)
	if afterGold["run_id"] != beforeRunID {
		t.Errorf("run_id changed after POST /api/gold (%v -> %v); a budget-only refresh must not change it "+
			"(the RuneLite plugin resets its skip pointer on run_id change)", beforeRunID, afterGold["run_id"])
	}
	if afterGold["remaining_gold"] == beforeGold {
		t.Errorf("remaining_gold did not change after POST /api/gold (%v), expected it to re-fit to 111", afterGold["remaining_gold"])
	}
	if afterGold["remaining_gold"] != float64(111) {
		t.Errorf("remaining_gold = %v, want 111 (the plugin's reported coin count replaces the config-derived figure)", afterGold["remaining_gold"])
	}

	// POST /api/offers must have the same run_id-preserving re-fit effect.
	status, _, err = srv.PostJSON("/api/offers", []map[string]any{
		{"id": 554, "name": "Fire rune", "offer": harness.PluginOffer(
			"pushed-1", true, 4, 10, "BOUGHT", int64ptr(1787273000000), harness.PluginOfferOpts{},
		)},
	})
	if err != nil || status != 200 {
		t.Fatalf("POST /api/offers: status=%d err=%v", status, err)
	}
	_, body, err = srv.GetJSON("/api/live-shortlist")
	if err != nil {
		t.Fatalf("GET /api/live-shortlist: %v", err)
	}
	afterOffers := decodeJSON[map[string]any](t, body)
	if afterOffers["run_id"] != beforeRunID {
		t.Errorf("run_id changed after POST /api/offers (%v -> %v); must not change on a budget-only refresh",
			beforeRunID, afterOffers["run_id"])
	}
}
