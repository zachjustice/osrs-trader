package e2e

// Free allowance exhaustion against the compiled `flip web` over HTTPS. The
// server clock is frozen, so the expired window an earlier buy was charged to
// is seeded in the journal; the buy that acts on its idea, the sale that ends
// its guidance and every advice request go through the production routes.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func TestWebExhaustedAllowanceKeepsOnlyAllocatedSellGuidance(t *testing.T) {
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	token := issuePluginBearer(t, proc, recEmailA, "")
	character := harness.CharacterOf(recUserA)
	const day = int64(24 * 60 * 60 * 1000)

	// An idea served late in the previous window is acted on now: the use is
	// charged to that expired window and its buy is allocated.
	previous := recScoreMs - 7*day - 1_000
	db := harness.OpenJournalDB(t, w.JournalPath())
	for _, stmt := range []string{
		`INSERT INTO usage_windows (user_id, opened_at_ms, ends_at_ms) VALUES (?1, ?2, ?2 + 604800000)`,
		`INSERT INTO usage_ideas (user_id, window_opened_at_ms, character_id, item_id, first_served_at_ms, last_served_at_ms)
			VALUES (?1, ?2, ?3, ?4, ?2 + 604798000, ?2 + 604798000)`,
	} {
		if _, err := db.Exec(stmt, recUserA, previous, character, recWater); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	mustUploadParents(t, proc, token, e2eParent("previous-buy", "BUYING", 0, map[string]any{"item_id": recWater, "item_name": "Water rune", "slot": 0}))
	mustUploadParents(t, proc, token, e2eParent("previous-buy", "BOUGHT", 100, map[string]any{"item_id": recWater, "item_name": "Water rune", "slot": 0}))

	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	free := waitForSnapshot(t, a, proc.BaseURL, body)
	freeKey := newIdempotencyKey(t)
	status, raw, _ := recommendationsCall{baseURL: proc.BaseURL, body: body, bearer: token, key: freeKey}.send(t)
	if pluginFree := decodeRecommendation(t, status, raw); pluginFree.AccessDecision["state"] != "free" || len(pluginFree.Items) == 0 {
		t.Fatalf("free Plugin Recommendation = %s", raw)
	}
	if free.AccessDecision["state"] != "free" || len(free.Items) == 0 {
		t.Fatalf("free Recommendation = %+v", free)
	}

	// 100 uses in the window the Recommendation opened exhaust the Account.
	db = harness.OpenJournalDB(t, w.JournalPath())
	for i := range 100 {
		for _, stmt := range []string{
			`INSERT INTO usage_ideas (user_id, window_opened_at_ms, character_id, item_id, first_served_at_ms, last_served_at_ms) VALUES (?1, ?2, ?3, ?4, ?2, ?2)`,
			`INSERT INTO usage_uses (user_id, window_opened_at_ms, character_id, item_id, recorded_at_ms) VALUES (?1, ?2, ?3, ?4, ?2)`,
		} {
			if _, err := db.Exec(stmt, recUserA, recScoreMs, character, 900_000+i); err != nil {
				t.Fatal(err)
			}
		}
	}
	db.Close()
	_, suggestionsBefore := countRecommendationRows(t, w)

	exhausted := func(what string, status int, raw string) e2eRecommendation {
		t.Helper()
		rec := decodeRecommendation(t, status, raw)
		if rec.AccessDecision["state"] != "free_exhausted" || len(rec.Items) != 0 {
			t.Fatalf("%s = %s, want free_exhausted without Suggestions", what, raw)
		}
		return rec
	}
	status, raw, _ = recommendationsCall{baseURL: proc.BaseURL, body: body, bearer: token, key: newIdempotencyKey(t)}.send(t)
	plugin := exhausted("Plugin Recommendation", status, raw)
	if len(plugin.SellGuidance) != 1 || plugin.SellGuidance[0].ItemID != recWater || plugin.SellGuidance[0].Units != 100 {
		t.Errorf("sell guidance = %+v, want the previous window's 100 allocated units", plugin.SellGuidance)
	}
	status, raw, _ = recommendationsCall{client: a, baseURL: proc.BaseURL, body: body, key: newIdempotencyKey(t)}.send(t)
	exhausted("website Recommendation", status, raw)
	if _, suggestions := countRecommendationRows(t, w); suggestions != suggestionsBefore {
		t.Errorf("exhausted Recommendations saved %d Suggestions", suggestions-suggestionsBefore)
	}
	status, raw, _ = recommendationsCall{baseURL: proc.BaseURL, body: body, bearer: token, key: freeKey}.send(t)
	if status != http.StatusConflict || !strings.Contains(raw, "access_changed") {
		t.Errorf("replay of the free answer = %d %s, want 409 access_changed", status, raw)
	}

	const quoteQuery = "horizon=480&gold=1000000&slots=4&active_offers=[]"
	quote := func(client *http.Client, bearer string, item int64) e2eQuote {
		t.Helper()
		status, raw, _ := getQuotePath(t, client, proc.BaseURL, fmt.Sprintf("/api/quote/%d?%s", item, quoteQuery), bearer)
		if status != http.StatusOK {
			t.Fatalf("Quote %d = %d: %s", item, status, raw)
		}
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.DisallowUnknownFields()
		var q e2eQuote
		if err := dec.Decode(&q); err != nil {
			t.Fatalf("decode Quote: %v: %s", err, raw)
		}
		if q.AccessDecision["state"] != "free_exhausted" || q.Buy != nil || q.Qty != nil || q.NetUnit != nil || q.FullQty != nil {
			t.Fatalf("exhausted Quote %d carries buy advice: %s", item, raw)
		}
		return q
	}
	if q := quote(nil, token, recWater); q.SellGuidance == nil || q.SellGuidance.Units != 100 || q.Sell == nil || q.InstaBuy != nil {
		t.Errorf("allocated Quote = %+v, want sell guidance for 100 units", q)
	}
	for name, q := range map[string]e2eQuote{"Plugin": quote(nil, token, quoteDragonArrow), "website": quote(a, "", free.Items[0].ItemID)} {
		if q.Sell != nil || q.SellGuidance != nil || q.InstaBuy != nil {
			t.Errorf("%s unrelated Quote = %+v, want no advice", name, q)
		}
	}

	// A sale ends guidance unit by unit, in a window after the use's.
	mustUploadParents(t, proc, token, e2eParent("sold", "SOLD", 60, map[string]any{
		"item_id": recWater, "item_name": "Water rune", "slot": 1, "is_buy": false, "qty_total": 60}))
	status, raw, _ = recommendationsCall{baseURL: proc.BaseURL, body: body, bearer: token, key: newIdempotencyKey(t)}.send(t)
	if rec := exhausted("after selling 60", status, raw); len(rec.SellGuidance) != 1 || rec.SellGuidance[0].Units != 40 {
		t.Errorf("guidance after selling 60 = %+v, want 40 units", rec.SellGuidance)
	}
	mustUploadParents(t, proc, token, e2eParent("sold-rest", "SOLD", 40, map[string]any{
		"item_id": recWater, "item_name": "Water rune", "slot": 2, "is_buy": false, "qty_total": 40}))
	status, raw, _ = recommendationsCall{baseURL: proc.BaseURL, body: body, bearer: token, key: newIdempotencyKey(t)}.send(t)
	if rec := exhausted("after selling the rest", status, raw); len(rec.SellGuidance) != 0 {
		t.Errorf("guidance after every allocated unit sold = %+v", rec.SellGuidance)
	}
}
