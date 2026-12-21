package e2e

// The server behavior the history page's Flip Log, cashflow
// graph and Top Earners rely on, against the compiled `flip web` over real
// HTTPS -- and the producer of web/tests/fixtures/history-responses.json,
// which web/tests/history.pw.js imports instead of hand-written literals
// (page_fixtures_test.go). Regenerate the file with
//
//	cd e2e && go test . -run TestWebHistoryViews -update
//
// What the page needs from the server, pinned here:
//   - GET /api/flips, /api/timeseries and /api/top-items answer the
//     Account's own history with nullable standing_ms and roi present as
//     null, and the unknown-time unrecognized_income / unrecognized_spend
//     totals apart from the dated days;
//   - the three reads agree: Flip Log's total profit is the graph's summed
//     flip_profit and Top Earners' summed profit, unfiltered, over a
//     half-open start_ms/end_ms interval, and after an override;
//   - the interval is the client's calendar days in its tz as [start_ms, end_ms):
//     a sell at exactly end_ms is outside it, and the days list ends on the
//     day before end_ms's;
//   - item is an exact name for /api/flips only; the retired start and end
//     are refused, so a client that sent them would fail loudly;
//   - an override set through PUT /api/overrides/{uuid} reaches all three
//     reads on the next GET;
//   - an Account with no Offers reads empty, valid history;
//   - a series too long to return is a 503 for /api/timeseries alone.
//
// The server runs in America/New_York (the Playwright suite runs its
// browser there too, so a calendar-day filter means the same instants on
// both sides), and the range crosses the 23-hour 2026-03-08. One item name
// is markup on purpose: the page renders it as text.

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const (
	viewsUser       = "18918918-9189-4189-8189-000000000189"
	viewsEmail      = "history-views@example.com"
	viewsOtherUser  = "18918918-9189-4189-8189-0000000001b9"
	viewsOtherEmail = "history-views-other@example.com"
	viewsMarkupName = `Law <img src=x onerror=alert(189)> rune`
	viewsFireSell   = "views-fire-sell"
)

var (
	// The client's custom range "2026-03-07 to 2026-03-09": local midnight
	// of the first day to local midnight after the last.
	viewsRangeStart = ny(2026, 3, 7, 0, 0, 0, 0)
	viewsRangeEnd   = ny(2026, 3, 10, 0, 0, 0, 0)
)

func TestWebHistoryViewsServeWhatThePageReliesOn(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, viewsUser, viewsEmail, "active", true)
	seedLoginFixture(t, w, viewsOtherUser, viewsOtherEmail, "active", true)
	w.SeedCharacter(t, viewsUser)
	w.SeedCharacter(t, viewsOtherUser)

	const imported = int64(1_772_000_000_123)
	offer := func(uuid string, item int, name string, buy bool, price, qty int64, completed, posted, spent *int64) harness.GEOffer {
		state := "SOLD"
		if buy {
			state = "BOUGHT"
		}
		return harness.GEOffer{
			Owner: viewsUser, UUID: uuid, ItemID: item, ItemName: name, IsBuy: buy,
			Price: price, QtyFilled: qty, QtyTotal: qty, State: state,
			CompletedAtMs: completed, PostedAtMs: posted, ImportedAtMs: imported, Spent: spent,
		}
	}
	w.SeedOffers(t, []harness.GEOffer{
		// Fire rune: a full flip with a known standing time.
		offer("views-fire-buy", 554, "Fire rune", true, 100, 10,
			msPtr(ny(2026, 3, 6, 10, 0, 0, 789)), msPtr(ny(2026, 3, 6, 9, 0, 0, 456)), msPtr(950)),
		offer(viewsFireSell, 554, "Fire rune", false, 300, 10, msPtr(ny(2026, 3, 8, 14, 0, 0, 0)), nil, nil),
		// Nature rune: no posted time, so standing_ms is null; the sell lands
		// exactly on the range's exclusive end.
		offer("views-nature-buy", 561, "Nature rune", true, 200, 5, msPtr(ny(2026, 3, 9, 9, 0, 0, 0)), nil, nil),
		offer("views-nature-sell", 561, "Nature rune", false, 260, 5, msPtr(viewsRangeEnd), nil, nil),
		// A free buy: buy_cost 0, so roi is null.
		offer("views-free-buy", 563, viewsMarkupName, true, 0, 2, msPtr(ny(2026, 3, 7, 8, 0, 0, 0)), nil, msPtr(0)),
		offer("views-free-sell", 563, viewsMarkupName, false, 100, 2, msPtr(ny(2026, 3, 9, 12, 0, 0, 0)), nil, nil),
		// Non-flip cashflow on known days.
		offer("views-loot", 560, "Death rune", false, 500, 1, msPtr(ny(2026, 3, 11, 12, 0, 0, 0)), nil, nil),
		offer("views-keep", 565, "Blood rune", true, 400, 1, msPtr(ny(2026, 3, 7, 18, 0, 0, 0)), nil, nil),
		// Unknown completion times: never placed in a day.
		offer("views-unknown-buy", 564, "Cosmic rune", true, 45, 3, nil, msPtr(ny(2026, 3, 7, 8, 0, 0, 0)), nil),
		offer("views-unknown-sell", 562, "Chaos rune", false, 300, 2, nil, nil, nil),
	})
	proc := w.StartWeb(t, map[string]string{
		"TZ":       "America/New_York",
		"FLIP_NOW": strconv.FormatFloat(float64(historyNow)/1000, 'f', -1, 64),
	})
	live := newPageFixtures("history-responses.json", map[string]string{"csrf_token": "fixture-csrf-token"})

	const data = "application/json"
	request := func(client *http.Client, method, path, csrf string, body []byte) (int, string) {
		t.Helper()
		for _, prefix := range []string{"/api/flips", "/api/timeseries", "/api/top-items", "/api/offers", "/api/overrides/"} {
			if strings.HasPrefix(path, prefix) {
				path = ownCharacterPath(t, client, strings.TrimPrefix(path, "/api"))
				break
			}
		}
		status, header, raw := sessionShellRequest(t, client, method, proc.BaseURL+path, data, csrf, body)
		if method == http.MethodGet && status == http.StatusOK && header.Get("Cache-Control") != "no-store" {
			t.Errorf("GET %s Cache-Control = %q, want no-store", path, header.Get("Cache-Control"))
		}
		return status, raw
	}
	read := func(client *http.Client, path, name string) map[string]any {
		t.Helper()
		status, raw := request(client, http.MethodGet, path, "", nil)
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, status, raw)
		}
		if name != "" {
			live.record(t, name, status, raw)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatalf("GET %s: %v: %s", path, err, raw)
		}
		return body
	}
	// views reads all three history views for one query and checks they
	// agree on the realized flip profit.
	views := func(client *http.Client, query, suffix string) (flips, series, top map[string]any) {
		t.Helper()
		flips = read(client, "/api/flips"+query, "flips"+suffix)
		// The recorded numbers are New York's, the zone the Playwright suite sends.
		series = read(client, "/api/timeseries"+withTZ(query, "America/New_York"), "timeseries"+suffix)
		top = read(client, "/api/top-items"+query, "top_items"+suffix)
		total := flips["totals"].(map[string]any)["profit"].(float64)
		var graphed, ranked float64
		for _, day := range asList(t, "days", series["days"]) {
			graphed += day["flip_profit"].(float64)
		}
		for _, item := range asList(t, "top items", top["items"]) {
			ranked += item["profit"].(float64)
		}
		if graphed != total || ranked != total {
			t.Errorf("views%s disagree: Flip Log %v, graph %v, Top Earners %v", query, total, graphed, ranked)
		}
		return flips, series, top
	}
	itemNames := func(body map[string]any) []string {
		var names []string
		for _, item := range asList(t, "items", body["items"]) {
			names = append(names, item["item_name"].(string))
		}
		return names
	}

	owner := loggedInClient(t, proc, viewsEmail)
	status, body := request(owner, http.MethodGet, "/api/me", "", nil)
	if status != http.StatusOK || !strings.Contains(body, `"user_id":"`+viewsUser+`"`) {
		t.Fatalf("GET /api/me = %d %s", status, body)
	}
	live.record(t, "me", status, body)
	status, body = request(owner, http.MethodGet, "/api/auth/csrf", "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/csrf = %d %s", status, body)
	}
	live.record(t, "csrf", status, body)
	status, body = request(owner, http.MethodGet, "/api/offers", "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/offers = %d %s", status, body)
	}
	live.record(t, "offers", status, body)

	// -- all time: nulls present, unknown-time totals apart from the days ----
	flips, series, top := views(owner, "", "")
	if got := strings.Join(itemNames(flips), "|"); got != "Fire rune|Nature rune|"+viewsMarkupName {
		t.Errorf("Flip Log items = %s", got)
	}
	var nullStanding bool
	for _, item := range asList(t, "flips items", flips["items"]) {
		for _, lot := range asList(t, "lots", item["lots"]) {
			if value, present := lot["standing_ms"]; present && value == nil {
				nullStanding = true
			}
		}
	}
	if !nullStanding {
		t.Errorf("no lot has a null standing_ms: %v", flips)
	}
	var nullROI bool
	for _, item := range asList(t, "top items", top["items"]) {
		if value, present := item["roi"]; present && value == nil && item["item_name"] == viewsMarkupName {
			nullROI = true
		}
	}
	if !nullROI {
		t.Errorf("the free item's roi is not null: %v", top)
	}
	if series["unrecognized_income"].(float64) <= 0 || series["unrecognized_spend"] != float64(135) {
		t.Errorf("unrecognized totals = %v / %v, want income > 0 and spend 135", series["unrecognized_income"], series["unrecognized_spend"])
	}

	// -- a half-open calendar-day interval -----------------------------------
	interval := "?start_ms=" + strconv.FormatInt(viewsRangeStart, 10) + "&end_ms=" + strconv.FormatInt(viewsRangeEnd, 10)
	flips, series, _ = views(owner, interval, "_range")
	if got := strings.Join(itemNames(flips), "|"); got != "Fire rune|"+viewsMarkupName {
		t.Errorf("ranged Flip Log items = %s, want the Nature rune sold at exactly end_ms left out", got)
	}
	var days []string
	for _, day := range asList(t, "ranged days", series["days"]) {
		days = append(days, day["date"].(string))
	}
	if got := strings.Join(days, ","); got != "2026-03-07,2026-03-08,2026-03-09" {
		t.Errorf("ranged days = %s, want the three requested days", got)
	}
	if series["unrecognized_spend"] != float64(135) {
		t.Errorf("ranged unrecognized_spend = %v, want the all-time 135", series["unrecognized_spend"])
	}

	// -- item: an exact name, for the Flip Log alone ---------------------------
	flips = read(owner, "/api/flips?item="+url.QueryEscape("Fire rune"), "flips_item")
	if got := strings.Join(itemNames(flips), "|"); got != "Fire rune" {
		t.Errorf("item-filtered Flip Log = %s, want Fire rune alone", got)
	}
	if flips = read(owner, "/api/flips?item="+url.QueryEscape("fire rune"), ""); len(asList(t, "items", flips["items"])) != 0 {
		t.Errorf("item filter folded case: %v", flips)
	}
	for _, path := range []string{"/api/flips?start=0", "/api/timeseries?end=1&tz=America/New_York", "/api/top-items?item=Fire+rune"} {
		if status, body := request(owner, http.MethodGet, path, "", nil); status != http.StatusUnprocessableEntity {
			t.Errorf("GET %s = %d %s, want 422", path, status, body)
		}
	}

	// -- a series too long to return fails that view alone --------------------
	status, body = request(owner, http.MethodGet, "/api/timeseries?start_ms=0&end_ms="+strconv.FormatInt(historyNow, 10)+"&tz=America/New_York", "", nil)
	if status != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"timeseries_too_large"`) {
		t.Fatalf("an all-history dense series = %d %s, want 503 timeseries_too_large", status, body)
	}
	live.record(t, "timeseries_too_large", status, body)

	// -- an override set in the ledger reaches every view ---------------------
	csrf := e2eCSRFToken(t, owner, proc.BaseURL)
	status, body = request(owner, http.MethodPut, "/api/overrides/"+viewsFireSell, csrf, []byte(`{"override":"not_flip"}`))
	if status != http.StatusOK {
		t.Fatalf("set override = %d %s", status, body)
	}
	live.record(t, "override_set", status, body)
	status, body = request(owner, http.MethodGet, "/api/offers", "", nil)
	if status != http.StatusOK || !strings.Contains(body, `"uuid":"`+viewsFireSell+`"`) {
		t.Fatalf("GET /api/offers after override = %d %s", status, body)
	}
	live.record(t, "offers_after_override", status, body)
	flips, series, top = views(owner, "", "_after_override")
	if got := strings.Join(itemNames(flips), "|"); strings.Contains(got, "Fire rune") {
		t.Errorf("Flip Log after not_flip = %s, still holds the Fire rune flip", got)
	}
	if got := strings.Join(itemNames(top), "|"); strings.Contains(got, "Fire rune") {
		t.Errorf("Top Earners after not_flip = %s, still holds the Fire rune flip", got)
	}
	var fireDay map[string]any
	for _, day := range asList(t, "days", series["days"]) {
		if day["date"] == "2026-03-08" {
			fireDay = day
		}
	}
	if fireDay == nil || fireDay["flip_profit"] != float64(0) || fireDay["non_flip_income"].(float64) <= 0 {
		t.Errorf("2026-03-08 after not_flip = %v, want the Fire rune sell as non-flip income", fireDay)
	}

	// -- another Account: no Offers, valid empty history ----------------------
	other := loggedInClient(t, proc, viewsOtherEmail)
	status, body = request(other, http.MethodGet, "/api/me", "", nil)
	if status != http.StatusOK || !strings.Contains(body, `"user_id":"`+viewsOtherUser+`"`) {
		t.Fatalf("other GET /api/me = %d %s", status, body)
	}
	live.record(t, "me_other", status, body)
	status, body = request(other, http.MethodGet, "/api/offers", "", nil)
	if status != http.StatusOK || len(e2eDecodeOffers(t, body)) != 0 {
		t.Fatalf("other GET /api/offers = %d %s, want []", status, body)
	}
	live.record(t, "offers_empty", status, body)
	flips, series, top = views(other, "", "_empty")
	if len(asList(t, "items", flips["items"])) != 0 || len(asList(t, "days", series["days"])) != 0 || len(asList(t, "items", top["items"])) != 0 {
		t.Errorf("an empty Portfolio's history = %v %v %v, want empty lists", flips, series, top)
	}

	live.require(t)
}
