package e2e

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// A second device sees reconciled stock without the first device's local files.
// Late snapshots, retries, collection and restart cannot resurrect sold stock.
func TestWebLiveAdviceReconcilesSharedHoldings(t *testing.T) {
	w := seedRecommendationsWorkdir(t)
	wiki := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, wiki.BaseURL())
	browser := loginFollowing(t, proc, recEmailA)
	const body = `{"gold":1000000000,"slots":8,"active_offers":[]}`
	waitForSnapshot(t, browser, proc.BaseURL, body)
	tokens := linkDevices(t, proc, signedInBrowser(t, proc, recEmailA), recEmailA, 2)
	other := issuePluginBearerFrom(t, proc, signedInBrowser(t, proc, recEmailB), pluginBearerRequest{email: recEmailB})
	check := func(token string, held bool) {
		t.Helper()
		status, raw := postRecommendationsAsPlugin(t, proc.BaseURL, token, body)
		rec := decodeRecommendation(t, status, raw)
		if slices.Contains(rec.ids(), int64(recWater)) == held {
			t.Fatalf("held=%v, recommendations=%v", held, rec.ids())
		}
		statusQ, rawQ, headersQ := getQuotePath(t, independentWebClient(t), proc.BaseURL, fmt.Sprintf("/api/quote/%d?%s", recWater, quoteOpen), token)
		q := decodeQuote(t, statusQ, rawQ, headersQ)
		if q.Qty == nil || (*q.Qty == 0) != held || q.FullQty == nil {
			t.Fatalf("held=%v, quote=%+v", held, q)
		}
		if held && !slices.Contains(q.CapacityReasons, "held_item") {
			t.Fatalf("missing capacity reason: %+v", q)
		}
	}
	parent := func(uuid, state string, filled int64, buy bool, at int64) map[string]any {
		return e2eParent(uuid, state, filled, map[string]any{"item_id": recWater, "item_name": "Water rune", "is_buy": buy, "price": 5, "slot": 0, "posted_at_ms": at, "completed_at_ms": at + 1})
	}
	buy := parent("tracked-buy", "CANCELLED_BUY", 8, true, 1000)
	buyBatch := e2eObservationBatch("buy", []map[string]any{buy}, e2eObservation("buy-filled", "tracked-buy", 0, 1001, 8, "CANCELLED_BUY", "terminal"))
	mustPostObservationBatch(t, proc, tokens[0], buyBatch)
	check(tokens[1], true)
	check(other, false)
	// The server's stale open state cannot override a complete empty snapshot.
	mustUploadParents(t, proc, tokens[1], e2eParent("stale-open", "BUYING", 0, map[string]any{"item_id": recArrow, "slot": 1}))
	live := fmt.Sprintf(`[{"slot":2,"item_id":%d,"is_buy":true},{"slot":3,"item_id":%d,"is_buy":false}]`, recArrow, recArrow)
	status, raw := postRecommendationsAsPlugin(t, proc.BaseURL, tokens[1], strings.Replace(body, `"active_offers":[]`, `"active_offers":`+live, 1))
	rec := decodeRecommendation(t, status, raw)
	if rec.OpenOffers != 2 || rec.RemainingSlots != 8 || slices.Contains(rec.ids(), int64(recArrow)) {
		t.Fatalf("live snapshot: %+v", rec)
	}
	statusQ, rawQ, headersQ := getQuotePath(t, independentWebClient(t), proc.BaseURL, fmt.Sprintf("/api/quote/%d?%s", recArrow, strings.Replace(quoteOpen, "active_offers=[]", "active_offers="+url.QueryEscape(live), 1)), tokens[1])
	q := decodeQuote(t, statusQ, rawQ, headersQ)
	if q.OpenOffers != 2 || q.RemainingSlots != 8 || q.Qty == nil || *q.Qty != 0 || !slices.Contains(q.CapacityReasons, "open_offer") {
		t.Fatalf("active quote: %+v", q)
	}
	partial := parent("sell-part", "SOLD", 3, false, 2000)
	adopted := parent("adopted-buy", "CANCELLED_BUY", 8, true, 1000)
	adopted["origin"], adopted["posted_at_ms"] = "adopted", nil
	mustPostObservationBatch(t, proc, tokens[1], e2eObservationBatch("partial", []map[string]any{partial, adopted, buy},
		e2eObservation("partial-fill", "sell-part", 0, 2001, 3, "SOLD", "terminal"),
		e2eObservation("adopted-fill", "adopted-buy", 0, 1500, 8, "CANCELLED_BUY", "snapshot"),
		e2eObservation("stale-progress", "tracked-buy", 0, 900, 3, "BUYING", "snapshot")))
	check(tokens[0], true)
	remainder := parent("sell-rest", "SOLD", 5, false, 3000)
	mustPostObservationBatch(t, proc, tokens[1], e2eObservationBatch("rest", []map[string]any{remainder}, e2eObservation("rest-fill", "sell-rest", 0, 3001, 5, "SOLD", "terminal")))
	check(tokens[0], false)
	// Same cumulative buy, new observation on the original device, observed late.
	mustPostObservationBatch(t, proc, tokens[0], e2eObservationBatch("late", []map[string]any{buy}, e2eObservation("late-buy", "tracked-buy", 1, 4000, 8, "CANCELLED_BUY", "snapshot")))
	mustPostObservationBatch(t, proc, tokens[0], buyBatch)
	check(tokens[1], false)
	proc.Stop()
	proc = startRecommendationsWeb(t, w, wiki.BaseURL())
	browser = loginFollowing(t, proc, recEmailA)
	waitForSnapshot(t, browser, proc.BaseURL, body)
	check(tokens[1], false)
	// Missing live collections are invalid even when the journal knows Offers.
	status, _ = postRecommendationsAsPlugin(t, proc.BaseURL, tokens[1], `{"gold":1,"slots":1}`)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("missing active_offers: %d", status)
	}
}
