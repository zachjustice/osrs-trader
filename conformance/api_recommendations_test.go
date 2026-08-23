package conformance

import (
	"fmt"
	"testing"

	"github.com/zachjustice/osrs-trader/conformance/harness"
)

// waitForRecommendationItems polls /api/recommendations?gold=<gold> until
// its "items" array holds at least min entries, or fails the test after a
// generous timeout -- the recommendations endpoint re-fits the cached
// evaluated set (Change 1/2's own doc comment), which only exists once the
// background scheduler's first tick has landed, so this races the same
// tick waitForLiveShortlistItems waits on.
func waitForRecommendationItems(t *testing.T, srv *harness.Server, gold int64, min int) []map[string]any {
	t.Helper()
	// Reuse the live-shortlist poll to know the first tick has landed at
	// all, then read /api/recommendations directly -- avoids duplicating
	// the whole retry loop for a condition (>=1 item) the shortlist poll
	// already guarantees; recommendations re-fits the SAME cached set, so
	// once one is non-empty the other is immediately queryable.
	waitForLiveShortlistItems(t, srv)
	status, body, err := srv.GetJSON(fmt.Sprintf("/api/recommendations?gold=%d", gold))
	if err != nil || status != 200 {
		t.Fatalf("GET /api/recommendations?gold=%d: status=%d err=%v body=%s", gold, status, err, body)
	}
	resp := decodeJSON[map[string]any](t, body)
	items, ok := resp["items"].([]any)
	if !ok || len(items) < min {
		t.Fatalf("expected at least %d recommendation items, got %d: %s", min, len(items), body)
	}
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i] = it.(map[string]any)
	}
	return out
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
// silently falling back to liveGold or the config figure.
func TestRecommendationsMissingGoldIsError(t *testing.T) {
	srv := startRecommendationsServer(t)
	waitForLiveShortlistItems(t, srv)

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
