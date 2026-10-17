package e2e

// Issue #185: the server behavior the trading workspace at / relies on to
// request Recommendations, against the compiled `flip web` over real HTTPS
// with the frozen testdata/wiki market -- and the producer of
// web/tests/fixtures/workspace-responses.json, which
// web/tests/workspace.pw.js imports instead of hand-written literals
// (page_fixtures_test.go). Regenerate the file with
//
//	cd e2e && go test . -run TestWebWorkspaceRecommendations -update
//
// What the page needs from the server, pinned here:
//   - GET /api/preferences names the saved default Horizon, the preferences
//     version, and the tiers the server advertises -- which need not include
//     that default;
//   - POST /api/recommendations answers a 503 until a usable Market Snapshot
//     exists, then a run whose Suggestions carry every field, with the
//     Account's own last prices null where it has no history; an empty items
//     list is a 200;
//   - the same Idempotency-Key with the identical body replays the stored run
//     byte for byte, while the same key with another body is a 409
//     idempotency_key_reused -- so a retry after a lost reply must resend
//     exactly what it sent, and any input change needs a new key;
//   - POST /api/decisions records an Accept or Skip of exactly the on-screen
//     values (recorded:true), answers an identical retry recorded:false, and
//     refuses a changed payload under a used decision_id (409), an unknown
//     Recommendation (404), an incompatible value (422) and a spent allowance
//     (429 with Retry-After);
//   - a malformed body is a 422, a spent allowance a 429 with Retry-After, a
//     failed save a generic 500, and a pending Account a 403
//     email_verification_required, none of them saving anything.
//
// The Accounts carry fixed ids and FLIP_NOW freezes every time, so only the
// CSRF token varies between runs. One item's name is markup on purpose: the
// Playwright suite renders this live value and asserts it stays text.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	workspaceUser         = "18518518-5185-4185-8185-000000000185"
	workspaceEmail        = "workspace@example.com"
	workspaceStaleUser    = "18518518-5185-4185-8185-0000000001a5"
	workspaceStaleEmail   = "workspace-stale@example.com"
	workspacePendingUser  = "18518518-5185-4185-8185-0000000001b5"
	workspacePendingEmail = "workspace-pending@example.com"
	// workspaceMarkupName replaces Earth rune's name in the served mapping.
	workspaceMarkupName = `Earth <img src=x onerror=alert(185)> rune`
	// workspaceQuoteQuery is a Quote at the Account's saved default Horizon.
	workspaceQuoteQuery = "active_offers=[]&horizon=240&gold=10000000&slots=8"
)

// workspaceMapping is the fixture mapping with Earth rune renamed to markup.
func workspaceMapping(t *testing.T) json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile("testdata/wiki/mapping.json")
	if err != nil {
		t.Fatal(err)
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	renamed := false
	for _, item := range items {
		if item["id"] == float64(recEarth) {
			item["name"] = workspaceMarkupName
			renamed = true
		}
	}
	if !renamed {
		t.Fatal("the fixture mapping no longer lists Earth rune")
	}
	out, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWebWorkspaceRecommendationsServeWhatThePageReliesOn(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	def := 480
	w.WriteConfig(t, harness.Config{TradeHorizonMinutes: []int{240, 480}, DefaultTradeHorizonMinutes: &def})
	seedLoginFixture(t, w, workspaceUser, workspaceEmail, "active", true)
	seedLoginFixture(t, w, workspaceStaleUser, workspaceStaleEmail, "active", true)
	seedLoginFixture(t, w, workspacePendingUser, workspacePendingEmail, "pending", false)
	for _, owner := range []string{workspaceUser, workspaceStaleUser, workspacePendingUser} {
		w.SeedCharacter(t, owner)
	}
	pref := func(id string, version int64, horizon int) harness.Preferences {
		return harness.Preferences{
			UserID: id, Version: version, DefaultHorizonMinutes: horizon, Members: true,
			BlacklistIDsJSON: `[]`, DisplayJSON: `{"theme":"system","timezone":"UTC"}`,
			NotificationsJSON: `{"fills":true,"sound":false}`, UpdatedAtMs: 1_700_000_000_000,
		}
	}
	// The workspace Account defaults to 240 minutes, not the server's 480,
	// so a page that preselected the configuration's default would show.
	// The stale Account's saved default is a tier no longer advertised.
	w.SeedPreferences(t, []harness.Preferences{
		pref(workspaceUser, 4, 240), pref(workspaceStaleUser, 2, 60), pref(workspacePendingUser, 1, 480),
	})
	// Water rune bought and sold in full five hours ago, both since departed
	// their Slot: last prices without holdings, an occupied Slot or a
	// trailing-four-hour buy, so Water's last prices are set and every other
	// Suggestion's are null.
	old := recScoreMs - 5*60*60*1000
	w.SeedOffers(t, []harness.GEOffer{
		{Owner: workspaceUser, UUID: "ws-water-buy", ItemID: recWater, ItemName: "Water rune", IsBuy: true,
			Price: 4, QtyFilled: 1_000, QtyTotal: 1_000, State: "BOUGHT", Slot: intPtr(0),
			PostedAtMs: &old, CompletedAtMs: &old, ImportedAtMs: old},
		{Owner: workspaceUser, UUID: "ws-water-sell", ItemID: recWater, ItemName: "Water rune",
			Price: 6, QtyFilled: 1_000, QtyTotal: 1_000, State: "SOLD", Slot: intPtr(0),
			PostedAtMs: &old, CompletedAtMs: &old, ImportedAtMs: old},
	})
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`UPDATE ge_offers SET departed = 1 WHERE uuid IN ('ws-water-buy', 'ws-water-sell')`); err != nil {
		t.Fatal(err)
	}
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	fw.SetMapping(workspaceMapping(t))
	open := make(chan struct{})
	proc := startRecommendationsWeb(t, w, gatedWiki(t, fw, open).URL)
	live := newPageFixtures("workspace-responses.json", map[string]string{"csrf_token": "fixture-csrf-token"})

	browser := loggedInClient(t, proc, workspaceEmail)
	resp, raw := e2eGetJSON(t, browser, proc.BaseURL, "/api/me")
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"user_id":"`+workspaceUser+`"`) {
		t.Fatalf("GET /api/me = %d %s", resp.StatusCode, raw)
	}
	live.record(t, "me", resp.StatusCode, raw)
	resp, raw = e2eGetJSON(t, browser, proc.BaseURL, "/api/auth/csrf")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/auth/csrf = %d %s", resp.StatusCode, raw)
	}
	live.record(t, "csrf", resp.StatusCode, raw)

	// -- preferences: the saved default and the advertised tiers -------------
	resp, raw = e2eGetJSON(t, browser, proc.BaseURL, "/api/preferences")
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"default_horizon_minutes":240`) ||
		!strings.Contains(raw, `"available_horizons":[240,480]`) || !strings.Contains(raw, `"version":4`) {
		t.Fatalf("GET /api/preferences = %d %s, want default 240 of [240,480] at version 4", resp.StatusCode, raw)
	}
	live.record(t, "preferences", resp.StatusCode, raw)
	stale := loggedInClient(t, proc, workspaceStaleEmail)
	resp, raw = e2eGetJSON(t, stale, proc.BaseURL, "/api/preferences")
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"default_horizon_minutes":60`) ||
		!strings.Contains(raw, `"available_horizons":[240,480]`) {
		t.Fatalf("stale GET /api/preferences = %d %s, want an unadvertised default 60", resp.StatusCode, raw)
	}
	live.record(t, "preferences_unadvertised_default", resp.StatusCode, raw)

	// -- 503 until the first tick has published -----------------------------
	const body = `{"active_offers":[],"gold":10000000,"slots":8,"horizon_minutes":240}`
	status, raw := postRecommendations(t, browser, proc.BaseURL, body)
	if status != http.StatusServiceUnavailable || !strings.Contains(raw, "not_ready") {
		t.Fatalf("before the first tick = %d %s, want 503 not_ready", status, raw)
	}
	live.record(t, "recommendations_unavailable", status, raw)
	if recs, _ := countRecommendationRows(t, w); recs != 0 {
		t.Fatalf("a 503 saved %d Recommendations", recs)
	}
	// A Quote needs the same usable Snapshot (issue #187).
	status, raw, _ = getQuoteAs(t, browser, proc.BaseURL, recWater, workspaceQuoteQuery)
	if status != http.StatusServiceUnavailable || !strings.Contains(raw, "not_ready") {
		t.Fatalf("Quote before the first tick = %d %s, want 503 not_ready", status, raw)
	}
	live.record(t, "quote_unavailable", status, raw)
	close(open)
	waitForSnapshot(t, stale, proc.BaseURL, `{"active_offers":[],"gold":0,"slots":0,"horizon_minutes":480}`)

	// -- success: every field, with and without the Account's last prices ---
	key := newIdempotencyKey(t)
	call := recommendationsCall{client: browser, baseURL: proc.BaseURL, body: body, key: key}
	status, raw, _ = call.send(t)
	got := decodeRecommendation(t, status, raw)
	if got.HorizonMinutes != 240 || got.PreferencesVersion != 4 || got.RemainingGold != 10_000_000 || got.RemainingSlots != 8 {
		t.Errorf("run context = %+v, want the 240-minute default at version 4 with the sent gold and Slots", got.withoutIdentity())
	}
	var withLast, withoutLast, markup bool
	for _, it := range got.Items {
		if it.InstaBuy == nil || it.InstaSell == nil {
			t.Errorf("item %d has no instant prices; the page fixture would not show them", it.ItemID)
		}
		if it.LastBuyPrice != nil && it.LastSellPrice != nil {
			withLast = withLast || (it.ItemID == recWater && *it.LastBuyPrice == 4 && *it.LastSellPrice == 6)
		} else if it.LastBuyPrice == nil && it.LastSellPrice == nil {
			withoutLast = true
		}
		markup = markup || it.Name == workspaceMarkupName
	}
	if !withLast || !withoutLast || !markup {
		t.Fatalf("items %+v: want Water with last prices 4/6, an item with null last prices, and the markup name", got.Items)
	}
	live.record(t, "recommendations", status, raw)

	// A retry after a lost reply resends the identical body under the same
	// key and receives the stored run, byte for byte; the same key with any
	// other input is refused and saves nothing.
	recs, _ := countRecommendationRows(t, w)
	if status, replay, _ := call.send(t); status != http.StatusOK || replay != raw {
		t.Errorf("same key and body = %d %s, want the stored run byte for byte", status, replay)
	}
	changed := call
	changed.body = `{"active_offers":[],"gold":10000001,"slots":8,"horizon_minutes":240}`
	status, raw, _ = changed.send(t)
	if status != http.StatusConflict || !strings.Contains(raw, `"code":"idempotency_key_reused"`) {
		t.Fatalf("same key, changed gold = %d %s, want 409 idempotency_key_reused", status, raw)
	}
	live.record(t, "recommendations_key_reused", status, raw)
	if after, _ := countRecommendationRows(t, w); after != recs {
		t.Errorf("replay and 409 saved %d Recommendations", after-recs)
	}

	// -- empty: zero gold is a successful run with no Suggestions ------------
	status, raw = postRecommendations(t, browser, proc.BaseURL, `{"active_offers":[],"gold":0,"slots":8,"horizon_minutes":240}`)
	if empty := decodeRecommendation(t, status, raw); len(empty.Items) != 0 || !strings.Contains(raw, `"items":[]`) {
		t.Fatalf("zero gold = %s, want an empty items array", raw)
	}
	live.record(t, "recommendations_empty", status, raw)

	// -- 422: the server's own validation, saving nothing --------------------
	status, raw = postRecommendations(t, browser, proc.BaseURL, `{"active_offers":[],"gold":10000000,"slots":8,"horizon_minutes":60}`)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("unadvertised horizon = %d %s, want 422", status, raw)
	}
	live.record(t, "recommendations_invalid", status, raw)

	// -- 500: a failed save is generic and saves nothing ---------------------
	if _, err := db.Exec(`CREATE TRIGGER e2e_fail BEFORE INSERT ON recommendations BEGIN SELECT RAISE(ABORT, 'forced failure'); END`); err != nil {
		t.Fatal(err)
	}
	recs, _ = countRecommendationRows(t, w)
	status, raw = postRecommendations(t, browser, proc.BaseURL, body)
	if status != http.StatusInternalServerError || strings.Contains(raw, "forced") {
		t.Fatalf("forced save failure = %d %s, want a generic 500", status, raw)
	}
	live.record(t, "recommendations_failed", status, raw)
	if _, err := db.Exec(`DROP TRIGGER e2e_fail`); err != nil {
		t.Fatal(err)
	}
	if after, _ := countRecommendationRows(t, w); after != recs {
		t.Errorf("a 500 saved %d Recommendations", after-recs)
	}

	// -- 429: the Account's allowance spent, with Retry-After ---------------
	for attempt := 0; ; attempt++ {
		status, raw, header := recommendationsCall{client: browser, baseURL: proc.BaseURL, body: body, key: newIdempotencyKey(t)}.send(t)
		if status == http.StatusTooManyRequests {
			if header.Get("Retry-After") != "1" {
				t.Fatalf("429 Retry-After = %q, want 1 second at 60 per minute", header.Get("Retry-After"))
			}
			live.recordHeaders(t, "recommendations_rate_limited", status, map[string]string{"Retry-After": header.Get("Retry-After")}, raw)
			break
		}
		if status != http.StatusOK || attempt > 20 {
			t.Fatalf("spending the allowance: attempt %d = %d %s", attempt, status, raw)
		}
	}

	// -- Decisions (issue #186): Accept and Skip on the returned Suggestions --
	// The page sends exactly the on-screen values; a retry resends the same
	// decision_id and body, a changed payload under a used id is a 409.
	accept := got.Items[0]
	anonymous := independentWebClient(t)
	status, raw, _ = recommendationsCall{
		client: anonymous, baseURL: proc.BaseURL, path: "/api/decisions",
		body: decisionPayload("ws-decision-anonymous", got.RecommendationID, accept, "accept"), csrf: "-",
	}.send(t)
	if status != http.StatusUnauthorized {
		t.Fatalf("anonymous Decision = %d %s, want 401", status, raw)
	}
	live.record(t, "decision_unauthenticated", status, raw)
	decide := func(body string) (int, string, http.Header) {
		return postDecisionBody(t, browser, proc.BaseURL, body)
	}
	acceptBody := decisionPayload("ws-decision-accept", got.RecommendationID, accept, "accept")
	status, raw, _ = decide(acceptBody)
	wantRecordedE2E(t, status, raw, true)
	live.record(t, "decision_recorded", status, raw)
	status, raw, _ = decide(acceptBody)
	wantRecordedE2E(t, status, raw, false)
	live.record(t, "decision_replayed", status, raw)
	status, raw, _ = decide(decisionPayload("ws-decision-accept", got.RecommendationID, accept, "skip"))
	if status != http.StatusConflict || !strings.Contains(raw, `"code":"decision_id_reused"`) {
		t.Fatalf("changed payload under a used decision_id = %d %s, want 409 decision_id_reused", status, raw)
	}
	live.record(t, "decision_id_reused", status, raw)
	status, raw, _ = decide(decisionPayload("ws-decision-unknown", got.RecommendationID+1_000_000, accept, "accept"))
	if status != http.StatusNotFound {
		t.Fatalf("unknown Recommendation = %d %s, want 404", status, raw)
	}
	live.record(t, "decision_not_found", status, raw)
	larger := accept
	larger.Qty++
	status, raw, _ = decide(decisionPayload("ws-decision-larger", got.RecommendationID, larger, "accept"))
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("larger qty = %d %s, want 422", status, raw)
	}
	live.record(t, "decision_invalid", status, raw)
	if rows := persistedDecisions(t, w); len(rows) != 1 {
		t.Fatalf("persisted %d decisions, want only the first Accept", len(rows))
	}
	for attempt := 0; ; attempt++ {
		status, raw, header := decide(decisionPayload("ws-decision-limit", got.RecommendationID, larger, "accept"))
		if status == http.StatusTooManyRequests {
			live.recordHeaders(t, "decision_rate_limited", status, map[string]string{"Retry-After": header.Get("Retry-After")}, raw)
			break
		}
		if status != http.StatusUnprocessableEntity || attempt > 100 {
			t.Fatalf("spending the decision allowance: attempt %d = %d %s", attempt, status, raw)
		}
	}

	// -- 403: a pending Account cannot request a run -------------------------
	pending := loggedInClient(t, proc, workspacePendingEmail)
	status, raw = postRecommendations(t, pending, proc.BaseURL, body)
	if status != http.StatusForbidden || !strings.Contains(raw, `"code":"email_verification_required"`) {
		t.Fatalf("pending = %d %s, want 403 email_verification_required", status, raw)
	}
	live.record(t, "recommendations_pending", status, raw)

	// -- Quotes (issue #187): transient research on any item ----------------
	// An admitted item with the Account's own last prices, a rejected item
	// that is still priced, and zero gold, which leaves the plan with no live
	// capacity. None of them creates a Recommendation or a Suggestion.
	recs, suggestions := countRecommendationRows(t, w)
	record := func(name string, item int64, query string) e2eQuote {
		status, raw, header := getQuoteAs(t, browser, proc.BaseURL, item, query)
		q := decodeQuote(t, status, raw, header)
		live.record(t, name, status, raw)
		return q
	}
	admitted := record("quote_admitted", recWater, workspaceQuoteQuery)
	if admitted.Rejected != nil || admitted.LiveCapped || admitted.LastBuyPrice == nil || *admitted.LastBuyPrice != 4 || admitted.Qty == nil || *admitted.Qty == 0 {
		t.Fatalf("admitted Quote = %+v, want a full plan, no rejection and Water's last prices", admitted)
	}
	rejected := record("quote_rejected", quoteFeather, workspaceQuoteQuery)
	if rejected.rejection() != "mean_reversion" || rejected.Buy == nil || rejected.LastBuyPrice != nil {
		t.Fatalf("rejected Quote = %+v, want mean_reversion, still priced", rejected)
	}
	capped := record("quote_live_capped", recWater, "active_offers=[]&horizon=240&gold=0&slots=8")
	if !capped.LiveCapped || capped.Qty == nil || *capped.Qty != 0 || capped.FullQty == nil || *capped.FullQty == 0 {
		t.Fatalf("zero-gold Quote = %+v, want zero qty beside a full_qty, live_capped", capped)
	}
	partial := record("quote_partially_capped", recWater, "active_offers=[]&horizon=240&gold=100&slots=8")
	if !partial.LiveCapped || partial.Qty == nil || *partial.Qty <= 0 || partial.FullQty == nil || *partial.Qty >= *partial.FullQty {
		t.Fatalf("partially capped Quote = %+v, want a positive qty below full_qty, live_capped", partial)
	}
	// An on-demand item has no plan fields at all when the market proposes none.
	none := record("quote_no_plan", quoteDragonArrow, workspaceQuoteQuery)
	if !none.planIsNull() {
		t.Fatalf("no-plan Quote = %+v, want every plan field null", none)
	}
	for name, c := range map[string]struct {
		path string
		want int
	}{
		"quote_not_found": {"/api/quote/999999?" + workspaceQuoteQuery, http.StatusNotFound},
		"quote_invalid":   {"/api/quote/" + fmt.Sprint(recWater) + "?active_offers=[]&horizon=60&gold=10000000&slots=8", http.StatusUnprocessableEntity},
	} {
		status, raw, _ := getQuotePath(t, browser, proc.BaseURL, c.path, "")
		if status != c.want {
			t.Fatalf("%s = %d %s, want %d", name, status, raw, c.want)
		}
		live.record(t, name, status, raw)
	}
	if after, afterSuggestions := countRecommendationRows(t, w); after != recs || afterSuggestions != suggestions {
		t.Errorf("Quotes saved %d Recommendations and %d Suggestions", after-recs, afterSuggestions-suggestions)
	}
	// An on-demand evaluation (Nature rune is outside the Snapshot) spends the
	// Account's allowance, 90 a minute with a burst of 30: spend the stale
	// Account's.
	for attempt := 0; ; attempt++ {
		status, raw, header := getQuoteAs(t, stale, proc.BaseURL, quoteNature, workspaceQuoteQuery)
		if status == http.StatusTooManyRequests {
			live.recordHeaders(t, "quote_rate_limited", status, map[string]string{"Retry-After": header.Get("Retry-After")}, raw)
			break
		}
		if status != http.StatusOK || attempt > 40 {
			t.Fatalf("spending the Quote allowance: attempt %d = %d %s", attempt, status, raw)
		}
	}

	live.require(t)
}

// postDecisionBody is a Browser POST /api/decisions with a fresh CSRF token.
func postDecisionBody(t *testing.T, client *http.Client, baseURL, body string) (int, string, http.Header) {
	t.Helper()
	return recommendationsCall{client: client, baseURL: baseURL, path: "/api/decisions", body: body}.send(t)
}
