package e2e

// Issue #154: the shipped RuneLite Plugin's local-mode routes -- GET
// /api/recommendations, GET /api/quote/{item_id} and POST /api/decisions --
// frozen field for field, driven against the compiled `flip web` in its
// insecure loopback mode (FLIP_WEB_LOCAL_USER_ID). Later #9 slices rewrite the
// shared quote and decisions handlers into strict, authenticated, personal
// contracts; these tests are what keeps the shipped Plugin working while they
// do. Every body below is the output of the pre-split code over the frozen
// testdata/wiki market at marketFixtureNow. Computed floats allow only
// last-bit differences between architectures.

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	localWater = `{"item_id":555,"name":"Water rune","buy":5,"sell":6,"qty":49355,"net_unit":1,"e_profit":33334.0904053988,"score":16948.53307723388,"insta_buy":6,"insta_sell":6,"last_buy_price":null,"last_sell_price":null,"full_qty":49355,"remaining_buy_limit":50000}`
	localEarth = `{"item_id":557,"name":"Earth rune","buy":5,"sell":6,"qty":49355,"net_unit":1,"e_profit":33334.0904053988,"score":14408.38769160311,"insta_buy":6,"insta_sell":5,"last_buy_price":null,"last_sell_price":null,"full_qty":49355,"remaining_buy_limit":50000}`
	localArrow = `{"item_id":892,"name":"Rune arrow","buy":42,"sell":45,"qty":11000,"net_unit":3,"e_profit":21271.746100053795,"score":11210.785106785108,"insta_buy":41,"insta_sell":42,"last_buy_price":null,"last_sell_price":null,"full_qty":11000,"remaining_buy_limit":11000}`
	// Zulrah's scales takes whatever gold the earlier picks leave, so its qty
	// and derived figures move with how many picks precede it.
	localScales1820 = `{"item_id":12934,"name":"Zulrah's scales","buy":160,"sell":165,"qty":1820,"net_unit":2,"e_profit":1513.6921895006415,"score":634.0081806086991,"insta_buy":160,"insta_sell":160,"last_buy_price":null,"last_sell_price":null,"full_qty":30000,"remaining_buy_limit":30000}`
	localScales3362 = `{"item_id":12934,"name":"Zulrah's scales","buy":160,"sell":165,"qty":3362,"net_unit":2,"e_profit":2796.172055550086,"score":1171.1733534101354,"insta_buy":160,"insta_sell":160,"last_buy_price":null,"last_sell_price":null,"full_qty":30000,"remaining_buy_limit":30000}`
	localScales     = `{"item_id":12934,"name":"Zulrah's scales","buy":160,"sell":165,"qty":277,"net_unit":2,"e_profit":230.38062444597674,"score":96.49465166407124,"insta_buy":160,"insta_sell":160,"last_buy_price":null,"last_sell_price":null,"full_qty":30000,"remaining_buy_limit":30000}`
)

func localShortlist(slots int, items ...string) string {
	return `{"run_id":1,"generated_at":1787273002,"items":[` + strings.Join(items, ",") +
		`],"remaining_gold":1000000,"remaining_slots":` + strconv.Itoa(slots) + `,"open_offers":1}`
}

func assertLocalShortlist(t *testing.T, got, want string) {
	t.Helper()
	var gotDoc, wantDoc map[string]any
	if err := json.Unmarshal([]byte(got), &gotDoc); err != nil {
		t.Fatalf("parse actual shortlist: %v\n%s", err, got)
	}
	if err := json.Unmarshal([]byte(want), &wantDoc); err != nil {
		t.Fatalf("parse frozen shortlist: %v\n%s", err, want)
	}
	gotItems, gotOK := gotDoc["items"].([]any)
	wantItems, wantOK := wantDoc["items"].([]any)
	if !gotOK || !wantOK || len(gotItems) != len(wantItems) {
		t.Fatalf("shortlist items differ:\n got  %s\n want %s", got, want)
	}
	for i := range wantItems {
		gotItem, gotOK := gotItems[i].(map[string]any)
		wantItem, wantOK := wantItems[i].(map[string]any)
		if !gotOK || !wantOK {
			t.Fatalf("shortlist item %d has wrong shape:\n got  %s\n want %s", i, got, want)
		}
		for _, field := range []string{"e_profit", "score"} {
			gotFloat, gotOK := gotItem[field].(float64)
			wantFloat, wantOK := wantItem[field].(float64)
			if !gotOK || !wantOK {
				t.Fatalf("shortlist item %d %s is missing or nonnumeric:\n got  %s\n want %s", i, field, got, want)
			}
			harness.ApproxEqual(t, gotFloat, wantFloat, 1e-8, "shortlist item", strconv.Itoa(i), field)
			delete(gotItem, field)
			delete(wantItem, field)
		}
	}
	if !reflect.DeepEqual(gotDoc, wantDoc) {
		t.Errorf("shortlist fields differ:\n got  %s\n want %s", got, want)
	}
}

// startLocalPluginServer seeds the default Account with one open buy Offer (so
// open_offers is 1 and the server-derived Slots are 7) and starts local mode.
func seedLocalFixturePreferences(t *testing.T, w *harness.Workdir) {
	t.Helper()
	w.SeedPreferences(t, []harness.Preferences{{
		UserID: harness.DefaultOwnerID, Version: 1, DefaultHorizonMinutes: 480, Members: true,
		BlacklistIDsJSON: "[]", MinProfitPerSlot: 1000, MinNetMargin: 0,
		DisplayJSON:       `{"theme":"system","timezone":"UTC"}`,
		NotificationsJSON: `{"fills":false,"sound":false}`, UpdatedAtMs: 1,
	}})
}

func startLocalPluginServer(t *testing.T) (*harness.Workdir, *harness.WebProcess) {
	t.Helper()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, marketFixtureConfig())
	w.SeedDefaultOwner(t)
	seedLocalFixturePreferences(t, w)
	w.SeedOffers(t, []harness.GEOffer{{
		Owner: harness.DefaultOwnerID, UUID: "from-journal", ItemID: 561, ItemName: "Nature rune",
		IsBuy: true, Price: 145, QtyFilled: 0, QtyTotal: 100, State: "BUYING", ImportedAtMs: 1_000,
	}})
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := w.StartLocalWeb(t, fw.BaseURL(), marketFixtureNow, harness.DefaultOwnerID)
	return w, proc
}

func localGet(t *testing.T, proc *harness.WebProcess, path string) (int, string) {
	t.Helper()
	resp, err := proc.Client.Get(proc.BaseURL + path)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

func localPostJSON(t *testing.T, proc *harness.WebProcess, path, body string) (int, string) {
	t.Helper()
	resp, err := proc.Client.Post(proc.BaseURL+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// waitForLocalShortlist blocks until the scheduler's first tick has published
// candidates for the 480-minute tier.
func waitForLocalShortlist(t *testing.T, proc *harness.WebProcess) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, body := localGet(t, proc, "/api/recommendations?gold=1000000&horizon=480")
		if status == http.StatusOK && !strings.Contains(body, `"items":[]`) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("local shortlist never published candidates: %d %s", status, body)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestLocalPluginRecommendationsContract(t *testing.T) {
	_, proc := startLocalPluginServer(t)
	waitForLocalShortlist(t, proc)

	const base = "/api/recommendations?gold=1000000&horizon=480"
	all := []string{localWater, localEarth, localArrow, localScales}
	for _, tc := range []struct {
		name, query string
		want        string
	}{
		// No slots: the server-derived count, 8 minus the one open Offer.
		{"server-derived slots", "", localShortlist(7, all...)},
		// The slots override replaces the derived count outright, including
		// the empty and over-full ends.
		{"slots 0", "&slots=0", localShortlist(0)},
		{"slots 3", "&slots=3", localShortlist(3, localWater, localEarth, localArrow)},
		{"slots 8", "&slots=8", localShortlist(8, all...)},
		{"negative slots", "&slots=-1", localShortlist(-1)},
		// skip and holding are comma-separated, tolerate blanks and junk.
		{"skip one", "&skip=555", localShortlist(7, localEarth, localArrow, localScales1820)},
		{"holding with junk", "&holding=557,%20abc,", localShortlist(7, localWater, localArrow, localScales1820)},
		{"skip and holding union", "&skip=555&holding=557", localShortlist(7, localArrow, localScales3362)},
		// Exclusions that would empty the candidate set are soft.
		{"soft exclusion", "&skip=555,557&holding=892,12934", localShortlist(7, all...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := localGet(t, proc, base+tc.query)
			if status != http.StatusOK {
				t.Fatalf("GET %s%s = %d:\n got  %s\n want %s", base, tc.query, status, body, tc.want)
			}
			assertLocalShortlist(t, body, tc.want)
		})
	}

	for _, tc := range []struct {
		name, path, detail string
	}{
		{"slots not an integer", base + "&slots=x", "slots must be an integer"},
		{"unknown horizon", "/api/recommendations?gold=1000000&horizon=1", "horizon must be one of 480 (minutes)"},
		{"missing horizon", "/api/recommendations?gold=1000000", "horizon must be one of 480 (minutes)"},
		{"missing gold", "/api/recommendations?horizon=480", "gold must be a non-negative integer"},
		{"negative gold", "/api/recommendations?gold=-5&horizon=480", "gold must be a non-negative integer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := localGet(t, proc, tc.path)
			want := `{"detail":"` + tc.detail + `","code":"invalid_fields"}` + "\n"
			if status != http.StatusUnprocessableEntity || body != want {
				t.Fatalf("GET %s = %d: %s, want 422 %s", tc.path, status, body, want)
			}
		})
	}
}

// A failed history for one globally admitted item is fatal to a production
// Market Snapshot, but the loopback adapter retains the legacy behavior of
// refreshing its shortlist from the remaining histories. This drives the
// compiled local server against the same fake Wiki failure as the production
// recommendation test.
func TestLocalPluginRefreshesShortlistAfterOneTimeseriesFailure(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, marketFixtureConfig())
	w.SeedDefaultOwner(t)
	seedLocalFixturePreferences(t, w)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	fw.FailTimeseries(recWater, "5m")
	proc := w.StartLocalWeb(t, fw.BaseURL(), marketFixtureNow, harness.DefaultOwnerID)

	type item struct {
		ItemID int64 `json:"item_id"`
	}
	type shortlist struct {
		RecommendationID *int64 `json:"run_id"`
		Items            []item `json:"items"`
	}

	deadline := time.Now().Add(20 * time.Second)
	for {
		status, body := localGet(t, proc, "/api/recommendations?gold=1000000&horizon=480")
		if status != http.StatusOK {
			t.Fatalf("legacy recommendations during partial refresh = %d: %s", status, body)
		}
		var got shortlist
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatalf("decode legacy shortlist: %v\n%s", err, body)
		}
		if got.RecommendationID != nil {
			ids := make([]int64, len(got.Items))
			for i, item := range got.Items {
				ids[i] = item.ItemID
			}
			want := []int64{recEarth, recArrow, recScales}
			if !reflect.DeepEqual(ids, want) {
				t.Fatalf("legacy shortlist after Water rune history failure = %v, want successful items %v", ids, want)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("local scheduler did not refresh a partial legacy shortlist: %s", body)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestLocalPluginQuoteContract(t *testing.T) {
	_, proc := startLocalPluginServer(t)

	// The shape: item facts, the budget-capped plan, and the live remaining
	// gold / Slots / buy limit the server derives itself -- the Plugin sends
	// no budget. Keys are the handler's map, so encoding/json sorts them.
	status, body := localGet(t, proc, "/api/quote/561?horizon=480")
	const want = `{"buy":144,"e_profit":17828.728700424443,"full_qty":18000,"insta_buy":149,"insta_sell":145,"item_id":561,"last_buy_price":145,"last_sell_price":null,"live_capped":false,"name":"Nature rune","net_unit":3,"open_offers":1,"qty":18000,"rejected":null,"remaining_buy_limit":18000,"remaining_gold":49985500,"remaining_slots":7,"score":4950.004347076242,"sell":150}`
	if status != http.StatusOK || body != want+"\n" {
		t.Fatalf("GET quote = %d:\n got  %s\n want %s", status, body, want)
	}

	for _, tc := range []struct {
		name, path string
		status     int
		body       string
	}{
		{"horizon is required", "/api/quote/561", 422, `{"detail":"horizon must be one of 480 (minutes)","code":"invalid_fields"}`},
		{"non-numeric item id", "/api/quote/abc?horizon=480", 422, `{"detail":"item_id must be an integer","code":"invalid_fields"}`},
		{"unknown item id", "/api/quote/999999?horizon=480", 404, `{"detail":"Unknown item id: 999999","code":"not_found"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := localGet(t, proc, tc.path)
			if status != tc.status || body != tc.body+"\n" {
				t.Fatalf("GET %s = %d: %s, want %d %s", tc.path, status, body, tc.status, tc.body)
			}
		})
	}
}

func TestLocalPluginDecisionsContract(t *testing.T) {
	w, proc := startLocalPluginServer(t)
	waitForLocalShortlist(t, proc) // journals Recommendation 1, which decisions reference

	post := func(body string) (int, string) {
		t.Helper()
		return localPostJSON(t, proc, "/api/decisions", body)
	}
	const withID = `{"run_id":1,"item_id":555,"action":"accept","buy":5,"sell":6,"qty":49355,"net_unit":1,"decision_id":"plugin-d1"}`
	for i, want := range []string{`{"recorded":true}`, `{"recorded":false}`} {
		if status, body := post(withID); status != http.StatusOK || body != want+"\n" {
			t.Fatalf("decision_id attempt %d = %d: %s, want %s", i+1, status, body, want)
		}
	}
	// Without a decision_id the server mints one; a skip is always recorded.
	const noID = `{"run_id":1,"item_id":557,"action":"skip","buy":5,"sell":6,"qty":10,"net_unit":1.5}`
	if status, body := post(noID); status != http.StatusOK || body != `{"recorded":true}`+"\n" {
		t.Fatalf("decision without id = %d: %s", status, body)
	}

	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"not an object", `[]`, 422, `{"detail":"body must be a JSON object","code":"invalid_fields"}`},
		{"bad action", `{"run_id":1,"item_id":555,"action":"maybe","buy":1,"sell":2,"qty":3,"net_unit":1.5}`, 422,
			`{"detail":"action must be \"accept\" or \"skip\"","code":"invalid_fields"}`},
		{"fractional qty", `{"run_id":1,"item_id":555,"action":"skip","buy":1,"sell":2,"qty":3.5,"net_unit":1.5}`, 422,
			`{"detail":"qty must be an integer","code":"invalid_fields"}`},
		{"blank decision_id", `{"run_id":1,"item_id":555,"action":"skip","buy":1,"sell":2,"qty":3,"net_unit":1.5,"decision_id":" "}`, 422,
			`{"detail":"decision_id must be a nonblank UTF-8 string of at most 128 bytes","code":"invalid_fields"}`},
		{"unknown run", `{"run_id":99999,"item_id":555,"action":"skip","buy":1,"sell":2,"qty":3,"net_unit":1.5}`, 500,
			`{"detail":"could not record decision","code":"internal_error"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, body := post(tc.body); status != tc.status || body != tc.want+"\n" {
				t.Fatalf("decision = %d: %s, want %d %s", status, body, tc.status, tc.want)
			}
		})
	}

	// Server-stamped time: the body carries none, and the row's decided_at_ms
	// is the request's clock reading (the frozen marketFixtureNow), owned by
	// the configured Account.
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	rows, err := db.Query(`SELECT user_id, decision_id, item_id, action, decided_at_ms FROM decisions ORDER BY row_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var user, id, action string
		var item, at int64
		if err := rows.Scan(&user, &id, &item, &action, &at); err != nil {
			t.Fatal(err)
		}
		if user != harness.DefaultOwnerID || at != 1787273002000 {
			t.Fatalf("decision row owner=%s decided_at_ms=%d", user, at)
		}
		if id == "" {
			t.Fatal("decision row has no decision_id")
		}
		got = append(got, action)
	}
	if strings.Join(got, ",") != "accept,skip" {
		t.Fatalf("recorded decision actions = %v, want accept,skip", got)
	}
}

// TestAuthenticatedServerHasNoLocalPluginRoutes is the other half of the
// freeze: the local-mode handlers exist only behind FLIP_WEB_LOCAL_USER_ID.
// A fully verified, signed-in Browser on the production HTTPS server gets no
// recommendations shortlist -- GET /api/recommendations is answered exactly as
// a path that was never registered -- and the quote and decisions routes
// refuse the local-mode requests, rather than serving the Plugin-shaped
// payloads local mode serves.
func TestAuthenticatedServerHasNoLocalPluginRoutes(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, ledgerUserA, ledgerEmailA, "active", true)
	proc := w.StartWeb(t, nil)
	if resp := e2eLogin(t, proc, ledgerEmailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}

	get := func(path string) (int, string) {
		t.Helper()
		resp, err := proc.Client.Get(proc.BaseURL + path)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readAndClose(t, resp)
	}
	unknownStatus, unknownBody := get("/api/never-registered?gold=1000000&horizon=480")
	if unknownStatus != http.StatusUnauthorized {
		t.Fatalf("unregistered path = %d: %s, want 401", unknownStatus, unknownBody)
	}
	status, body := get("/api/recommendations?gold=1000000&horizon=480")
	if status != unknownStatus || body != unknownBody {
		t.Fatalf("GET /api/recommendations = %d: %s, want it answered like an unregistered path (%d: %s)",
			status, body, unknownStatus, unknownBody)
	}

	// The authenticated quote takes gold and slots too (issue #161), so the
	// local-mode request is refused as incomplete, never answered with the
	// Plugin-shaped payload.
	status, body = get("/api/quote/561?horizon=480")
	if status != http.StatusUnprocessableEntity || strings.Contains(body, `"item_id"`) {
		t.Fatalf("GET /api/quote = %d: %s, want the local-mode request refused with 422", status, body)
	}

	token := e2eCSRFToken(t, proc.Client, proc.BaseURL)
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/decisions",
		strings.NewReader(`{"run_id":1,"item_id":555,"action":"skip","buy":1,"sell":2,"qty":3,"net_unit":1.5}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", token)
	req.Header.Set("Referer", proc.BaseURL+"/")
	resp, err := proc.Client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	// The local-mode body (run_id, no decision_id) is not this route's
	// contract: the authenticated route refuses it before anything is written.
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnprocessableEntity || strings.Contains(body, "recorded") {
		t.Fatalf("POST /api/decisions = %d: %s, want the local-mode body refused with 422", resp.StatusCode, body)
	}
}
