package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// seedUses charges n acted-on ideas to owner's window opened at openedMs,
// opening it when needed, for items no fixture trades.
func seedUses(t *testing.T, journalPath string, owner auth.UserID, character string, openedMs int64, n int) {
	t.Helper()
	db := openJournalFile(t, journalPath)
	if _, err := db.Exec(`INSERT INTO usage_windows (user_id, opened_at_ms, ends_at_ms) SELECT ?1, ?2, ?2 + 604800000
		WHERE NOT EXISTS (SELECT 1 FROM usage_windows WHERE user_id = ?1 AND opened_at_ms = ?2)`,
		string(owner), openedMs); err != nil {
		t.Fatal(err)
	}
	var base int64
	if err := db.QueryRow(`SELECT 900000 + count(*) FROM usage_ideas`).Scan(&base); err != nil {
		t.Fatal(err)
	}
	for i := range int64(n) {
		for _, stmt := range []string{
			`INSERT INTO usage_ideas (user_id, window_opened_at_ms, character_id, item_id, first_served_at_ms, last_served_at_ms) VALUES (?1, ?2, ?3, ?4, ?2, ?2)`,
			`INSERT INTO usage_uses (user_id, window_opened_at_ms, character_id, item_id, recorded_at_ms) VALUES (?1, ?2, ?3, ?4, ?2)`,
		} {
			if _, err := db.Exec(stmt, string(owner), openedMs, character, base+i); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func liveBody(active string) string {
	return `{"active_offers":` + active + `,"gold":1000000,"slots":4}`
}

func liveQuery(active string) string {
	return "active_offers=" + url.QueryEscape(active) + "&horizon=30&gold=1000000&slots=4&membership=member&f2p_world=false"
}

func wantExhaustedRecommendation(t *testing.T, where string, body []byte) recommendationResponse {
	t.Helper()
	var rec recommendationResponse
	if err := json.Unmarshal(body, &rec); err != nil {
		t.Fatalf("%s: %v: %s", where, err, body)
	}
	if rec.AccessDecision.State != access.StateFreeExhausted || len(rec.Items) != 0 {
		t.Fatalf("%s = %s, want free_exhausted with no Suggestions", where, body)
	}
	for _, banned := range []string{`"buy"`, `"qty"`, `"net_unit"`, `"full_qty"`} {
		if strings.Contains(string(body), banned) {
			t.Errorf("%s carries %s: %s", where, banned, body)
		}
	}
	return rec
}

func guidanceUnits(entries []sellGuidance) map[int64]sellGuidance {
	out := map[int64]sellGuidance{}
	for _, g := range entries {
		out[g.ItemID] = g
	}
	return out
}

// At 100 uses both advice paths stop new-buy advice for the Plugin and the
// website alike, from the use count read where advice is saved. Stored or
// cached buy advice is never replayed, truthful evidence is still recorded and
// still allocated, and the only advice left is sell guidance for allocated
// Holdings; an unrelated item gets nothing.
func TestExhaustedAllowanceStopsBuyAdviceOnEveryPath(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	start := time.Now().UnixMilli()
	setNowMs(t, start)
	token := issuePluginBearer(t, f.s, f.a, "")

	key, browserKey := uuid.NewString(), uuid.NewString()
	rec := decodeRecs(t, postRecsAsPluginKeyed(f.s, token, key, adviceBody))
	if rec.AccessDecision.State != access.StateFree || len(rec.Items) < 2 || len(rec.SellGuidance) != 0 {
		t.Fatalf("free Recommendation = %+v", rec)
	}
	if rr := postRecsKeyed(f.a, browserKey, adviceBody); rr.Code != http.StatusOK {
		t.Fatalf("website Recommendation = %d: %s", rr.Code, rr.Body.String())
	}
	acted, late := rec.Items[0], rec.Items[1]
	seedUses(t, f.s.journalPath, recOwnerA, characterOf(recOwnerA), start, 99)
	if before := decodeRecs(t, postRecs(f.a, adviceBody)); before.AccessDecision.State != access.StateFree || len(before.Items) == 0 {
		t.Fatalf("expected buy advice at 99 uses, got %+v", before)
	}

	setNowMs(t, start+1_000)
	mustUploadAs(t, f.s, token, buyParent("acted", acted.ItemID, 0, 0, "BUYING"))
	mustUploadAs(t, f.s, token, buyParent("acted", acted.ItemID, 0, 40, "CANCELLED_BUY"))
	end := start + access.UsageWindowMs
	wantAllowance(t, "billing at the limit", billingOf(t, f.a).Allowance, access.FreeAllowanceLimit, &end)

	setNowMs(t, start+2_000)
	suggestions, ideas := countRows(t, f.s.journalPath, "suggestions"), countRows(t, f.s.journalPath, "usage_ideas")
	plugin := postRecsAsPlugin(f.s, token, adviceBody)
	if plugin.Code != http.StatusOK {
		t.Fatalf("exhausted Plugin Recommendation = %d: %s", plugin.Code, plugin.Body.String())
	}
	exhausted := wantExhaustedRecommendation(t, "Plugin Recommendation", plugin.Body.Bytes())
	wantAllowance(t, "exhausted Recommendation", exhausted.Allowance, access.FreeAllowanceLimit, &end)
	if g := guidanceUnits(exhausted.SellGuidance); len(g) != 1 || g[acted.ItemID].Units != 40 || g[acted.ItemID].Sell == nil {
		t.Errorf("sell guidance = %+v, want the 40 allocated units with a sell price", exhausted.SellGuidance)
	}
	website := postRecs(f.a, adviceBody)
	if website.Code != http.StatusOK {
		t.Fatalf("exhausted website Recommendation = %d: %s", website.Code, website.Body.String())
	}
	wantExhaustedRecommendation(t, "website Recommendation", website.Body.Bytes())
	if got := countRows(t, f.s.journalPath, "suggestions"); got != suggestions {
		t.Errorf("exhausted Recommendations saved %d Suggestions", got-suggestions)
	}

	// Replays of advice served before exhaustion are refused for both callers.
	for name, rr := range map[string]*httptest.ResponseRecorder{
		"Plugin replay":  postRecsAsPluginKeyed(f.s, token, key, adviceBody),
		"website replay": postRecsKeyed(f.a, browserKey, adviceBody),
	} {
		if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "access_changed") {
			t.Errorf("%s = %d %s, want 409 access_changed", name, rr.Code, rr.Body.String())
		}
	}

	// Quotes: sell guidance for the allocated item only, nothing for another.
	for name, quote := range map[string]quoteResponse{
		"Plugin":  decodeQuote(t, getQuoteAsPlugin(f.s, token, recOutside, adviceQuery)),
		"website": decodeQuote(t, getQuote(f.a, recOutside, adviceQuery)),
	} {
		if quote.AccessDecision.State != access.StateFreeExhausted || quote.Buy != nil || quote.Sell != nil || quote.Qty != nil ||
			quote.FullQty != nil || quote.NetUnit != nil || quote.InstaBuy != nil || quote.InstaSell != nil || quote.SellGuidance != nil || quote.RemainingBuyLimit != 0 {
			t.Errorf("%s unrelated Quote = %+v, want no advice", name, quote)
		}
	}
	allocated := decodeQuote(t, getQuoteAsPlugin(f.s, token, acted.ItemID, adviceQuery))
	if allocated.Buy != nil || allocated.Qty != nil || allocated.NetUnit != nil || allocated.InstaBuy != nil || allocated.Sell == nil ||
		allocated.SellGuidance == nil || allocated.SellGuidance.Units != 40 {
		t.Errorf("allocated Quote = %+v, want sell guidance only", allocated)
	}
	if got := countRows(t, f.s.journalPath, "usage_ideas"); got != ideas {
		t.Errorf("exhausted advice recorded %d ideas", got-ideas)
	}

	// An idea served before exhaustion may still be acted on: it is recorded,
	// counted past the limit and allocated, and its buy is guidance while active.
	setNowMs(t, start+3_000)
	mustUploadAs(t, f.s, token, buyParent("late", late.ItemID, 1, 0, "BUYING"))
	wantAllowance(t, "after acting on an earlier idea", billingOf(t, f.a).Allowance, access.FreeAllowanceLimit+1, &end)
	active := fmt.Sprintf(`[{"slot":1,"item_id":%d,"is_buy":true}]`, late.ItemID)
	withLate := decodeRecs(t, postRecsAsPlugin(f.s, token, liveBody(active)))
	if g := guidanceUnits(withLate.SellGuidance); g[late.ItemID].ActiveBuyOffers != 1 || g[acted.ItemID].Units != 40 {
		t.Errorf("guidance with the late buy active = %+v", withLate.SellGuidance)
	}

	// An active sell for the allocated units leaves no duplicate instruction.
	sellOffer := parentJSON("selling", "SELLING", 0, map[string]any{"item_id": acted.ItemID, "slot": 2, "is_buy": false, "qty_total": 40})
	mustUploadAs(t, f.s, token, sellOffer)
	covered := fmt.Sprintf(`[{"slot":2,"item_id":%d,"is_buy":false}]`, acted.ItemID)
	if got := decodeRecs(t, postRecsAsPlugin(f.s, token, liveBody(covered))); len(got.SellGuidance) != 0 {
		t.Errorf("guidance with the units in an active sell = %+v", got.SellGuidance)
	}
	if q := decodeQuote(t, getQuoteAsPlugin(f.s, token, acted.ItemID, liveQuery(covered))); q.SellGuidance != nil || q.Sell != nil {
		t.Errorf("Quote with the units in an active sell = %+v", q)
	}

	// History and recorded trade facts stay open.
	for _, path := range []string{"/history", "/offers", "/flips"} {
		if rr := f.a.do(http.MethodGet, f.a.char(path), nil, nil); rr.Code != http.StatusOK {
			t.Errorf("GET %s while exhausted = %d", path, rr.Code)
		}
	}
}

func TestQuoteRejectsAccessChangeBetweenCommitAndResponse(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	start := time.Now().UnixMilli()
	setNowMs(t, start)
	seedUses(t, f.s.journalPath, recOwnerA, characterOf(recOwnerA), start, access.FreeAllowanceLimit-1)
	token := issuePluginBearer(t, f.s, f.a, "")
	f.s.adviceAfterServe = func() {
		mustUploadAs(t, f.s, token, buyParent("between-quote-and-response", recFree, 0, 0, "BUYING"))
	}
	defer func() { f.s.adviceAfterServe = nil }()
	rr := getQuote(f.a, recFree, adviceQuery)
	if rr.Code != http.StatusConflict || decode[errorBody](t, rr.Body.Bytes()).Code != "access_changed" {
		t.Fatalf("Quote after use 100 = %d %s, want 409 access_changed", rr.Code, rr.Body.String())
	}
}

// Allocated sell guidance outlives the window its use was charged to and
// ends only as FIFO matching sells the allocated units, while a replacement
// on the free slot shares the Account's count but never another Portfolio's
// allocations.
func TestAllocatedGuidanceCrossesWindowsAndStaysWithItsPortfolio(t *testing.T) {
	// Keep the second login within the session store's wall-clock lifetime.
	start := time.Now().Add(-7 * 24 * time.Hour).UnixMilli()
	setNowMs(t, start)
	f := newRecFixture(t)
	f.tick(t)
	token := issuePluginBearer(t, f.s, f.a, "")
	rec := decodeRecs(t, postRecsAsPlugin(f.s, token, adviceBody))
	item := rec.Items[0].ItemID
	setNowMs(t, start+1_000)
	mustUploadAs(t, f.s, token, buyParent("bought", item, 0, 0, "BUYING"))
	mustUploadAs(t, f.s, token, buyParent("bought", item, 0, 30, "CANCELLED_BUY"))

	next := start + access.UsageWindowMs
	setNowMs(t, next)
	f.a = loginAs(t, f.s, recEmailA)
	token = issuePluginBearer(t, f.s, f.a, "")
	seedUses(t, f.s.journalPath, recOwnerA, characterOf(recOwnerA), next, access.FreeAllowanceLimit)
	got := decodeRecs(t, postRecsAsPlugin(f.s, token, adviceBody))
	if got.AccessDecision.State != access.StateFreeExhausted || guidanceUnits(got.SellGuidance)[item].Units != 30 {
		t.Fatalf("next window's exhausted guidance = %+v", got.SellGuidance)
	}
	sold := parentJSON("sold", "SOLD", 12, map[string]any{"item_id": item, "slot": 1, "is_buy": false, "qty_total": 12})
	setNowMs(t, next+1_000)
	mustUploadAs(t, f.s, token, sold)
	if got := decodeRecs(t, postRecsAsPlugin(f.s, token, adviceBody)); guidanceUnits(got.SellGuidance)[item].Units != 18 {
		t.Errorf("after selling 12 = %+v, want 18 units", got.SellGuidance)
	}

	alt := seedAlternateCharacter(t, f.s.journalPath, recOwnerA)
	db := openJournalFile(t, f.s.journalPath)
	for _, stmt := range []string{
		`UPDATE character_assignments SET ended_at_ms = ?3 WHERE user_id = ?1 AND character_id = ?2 AND ended_at_ms IS NULL`,
		`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('replacement', ?1, 'free:' || ?1, ?4, ?3)`,
	} {
		if _, err := db.Exec(stmt, string(recOwnerA), characterOf(recOwnerA), next+2_000, alt); err != nil {
			t.Fatal(err)
		}
	}
	setNowMs(t, next+3_000)
	req := pluginRequest(http.MethodPost, "/api/characters/"+alt+"/recommendations", []byte(adviceTestBody(recOwnerA, adviceBody)), token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(idempotencyKeyHeader, uuid.NewString())
	rr := httptest.NewRecorder()
	f.s.SecureHandler().ServeHTTP(rr, req)
	replacement := decodeRecs(t, rr)
	if replacement.AccessDecision.State != access.StateFreeExhausted || len(replacement.SellGuidance) != 0 {
		t.Errorf("replacement = %s, want exhausted without the replaced Portfolio's guidance", rr.Body.String())
	}
	quote := pluginGetCharacter(f.s, token, alt, fmt.Sprintf("/quote/%d?%s", item, adviceQuery))
	if q := decodeQuote(t, quote); q.SellGuidance != nil || q.Buy != nil {
		t.Errorf("replacement Quote of the replaced Character's item = %s", quote.Body.String())
	}
}
