package web

// history_api_test.go pins issue #32 (T5)'s derived-history handlers
// (flips.go) through the raw, policy-free Handler(): authentication before
// any query parsing, the strict millisecond query grammar, the exact
// response shapes, the dense-series budget, and -- with two Accounts on one
// journal.db -- that ownership is settled before FIFO matching runs.
// SecureHandler's 401/403 policy and the no-store/Vary headers are pinned at
// the compiled-process boundary in e2e/cli_web_history_test.go.

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/tradelog/matching"
)

// The three derived-history reads under the test Account's Character.
var (
	flipsRoute      = charPath(testOwnerID, "/flips")
	timeseriesRoute = charPath(testOwnerID, "/timeseries")
	topItemsRoute   = charPath(testOwnerID, "/top-items")
	historyRoutes   = []string{flipsRoute, timeseriesRoute, topItemsRoute}
)

// historyGet drives one derived-history read as owner and returns the
// recorder, whatever its status.
func historyGet(t *testing.T, s *Server, path string, owner auth.UserID) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, path, nil, owner))
	return rr
}

// seedOverrideFor writes one override through owner's own scoped
// repository, the way PUT /api/overrides/{uuid} would.
func seedOverrideFor(t *testing.T, s *Server, owner auth.UserID, uuid, override string) {
	t.Helper()
	raw, err := s.rawJournal()
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	scoped, err := raw.ForUser(owner)
	if err != nil {
		t.Fatalf("ForUser(%s): %v", owner, err)
	}
	if err := mustTestPortfolio(t, scoped).Overrides().SetOverride(uuid, &override, 1_000_000); err != nil {
		t.Fatalf("seed override %s=%s for %s: %v", uuid, override, owner, err)
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func assertKeys(t *testing.T, label string, m map[string]any, want ...string) {
	t.Helper()
	sort.Strings(want)
	if got := sortedKeys(m); !slices.Equal(got, want) {
		t.Errorf("%s keys = %v, want exactly %v", label, got, want)
	}
}

// An unauthenticated request is refused before its query or body is even
// looked at: a malformed query, a retired alias and a body all get the same
// 401 a clean request does.
func TestHistoryReadsAuthenticateBeforeParsing(t *testing.T) {
	s := newTestServer(t, nil, nil)
	for _, route := range historyRoutes {
		for _, suffix := range []string{"", "?start=1", "?start_ms=-1", "?start_ms=9&end_ms=1", "?%zz", "?user_id=" + string(testOwnerID)} {
			req := httptest.NewRequest(http.MethodGet, route+suffix, strings.NewReader(`{"x":1}`))
			rr := httptest.NewRecorder()
			s.Handler().ServeHTTP(rr, req)
			if rr.Code != http.StatusUnauthorized {
				t.Errorf("GET %s%s without a Principal = %d, want 401: %s", route, suffix, rr.Code, rr.Body.String())
				continue
			}
			if code := decode[errorBody](t, rr.Body.Bytes()).Code; code != "authentication_required" {
				t.Errorf("GET %s%s code = %q, want authentication_required", route, suffix, code)
			}
		}
	}
}

// withZone adds the one tz that /api/timeseries requires and the other two
// routes refuse, so a query under test is judged on its own merits.
func withZone(route, query string) string {
	if route != timeseriesRoute {
		return route + "?" + query
	}
	if query == "" {
		return route + "?tz=America/New_York"
	}
	return route + "?" + query + "&tz=America/New_York"
}

func TestHistoryQueryGrammar(t *testing.T) {
	s := newTestServer(t, nil, nil)
	seedOffers(t, s,
		offerRecord("b", true, 100, 10, "BOUGHT", i64(1_000), 1, "Fire rune"),
		offerRecord("s", false, 300, 10, "SOLD", i64(2_000), 1, "Fire rune"),
	)

	valid := []string{
		"", "start_ms=0", "end_ms=0", "start_ms=1000&end_ms=1000",
		"start_ms=9007199254740991", "end_ms=9007199254740991",
		"start_ms=1000&end_ms=9007199254740991",
	}
	invalid := []string{
		// Retired seconds-granularity aliases and unlisted fields.
		"start=1", "end=2", "start=1&end=2", "user_id=" + string(secondOwnerID), "owner=x", "limit=5",
		// Not a canonical nonnegative safe integer.
		"start_ms=", "start_ms=-1", "end_ms=-0", "start_ms=1.5", "start_ms=1e3", "start_ms=01",
		"start_ms=+1", "start_ms=%201", "start_ms=abc", "end_ms=9007199254740992",
		"end_ms=99999999999999999999",
		// Repeated, inverted, or unparseable.
		"start_ms=1&start_ms=1", "end_ms=1&end_ms=2", "start_ms=5&end_ms=4", "%zz",
	}
	for _, route := range historyRoutes {
		for _, query := range valid {
			rr := historyGet(t, s, withZone(route, query), testOwnerID)
			// A valid but extreme range is still a valid query: the dense
			// series may refuse it on size (TestHistoryTimeseriesBudget),
			// never as malformed input.
			oversized := route == timeseriesRoute && rr.Code == http.StatusServiceUnavailable
			if rr.Code != http.StatusOK && !oversized {
				t.Errorf("GET %s?%s = %d, want 200: %s", route, query, rr.Code, rr.Body.String())
			}
		}
		for _, query := range invalid {
			rr := historyGet(t, s, withZone(route, query), testOwnerID)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Errorf("GET %s?%s = %d, want 422: %s", route, query, rr.Code, rr.Body.String())
				continue
			}
			if code := decode[errorBody](t, rr.Body.Bytes()).Code; code != "invalid_fields" {
				t.Errorf("GET %s?%s code = %q, want invalid_fields", route, query, code)
			}
		}

		// A body is refused even with a clean query.
		rr := httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, withZone(route, ""), []byte(`{}`), testOwnerID))
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET %s with a body = %d, want 422: %s", route, rr.Code, rr.Body.String())
		}
	}

	// item belongs to /api/flips alone, and must name something.
	for _, route := range []string{timeseriesRoute, topItemsRoute} {
		if rr := historyGet(t, s, withZone(route, "item=Fire+rune"), testOwnerID); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET %s?item= = %d, want 422", route, rr.Code)
		}
	}
	// tz belongs to /api/timeseries alone: the other two never bucket by day.
	for _, route := range []string{flipsRoute, topItemsRoute} {
		if rr := historyGet(t, s, route+"?tz=America/New_York", testOwnerID); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET %s?tz= = %d, want 422", route, rr.Code)
		}
	}
	for _, query := range []string{"item=", "item=Fire+rune&item=Fire+rune"} {
		if rr := historyGet(t, s, charPath(testOwnerID, "/flips?")+query, testOwnerID); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET /api/flips?%s = %d, want 422", query, rr.Code)
		}
	}
	if rr := historyGet(t, s, charPath(testOwnerID, "/flips?item=Fire+rune&start_ms=0&end_ms=3000"), testOwnerID); rr.Code != http.StatusOK {
		t.Errorf("GET /api/flips with every field = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

// The exact wire shapes, with every nullable field present as null and
// every empty collection [].
func TestHistoryResponseShapes(t *testing.T) {
	s := newTestServer(t, nil, nil)

	// An empty Portfolio.
	for route, wantKeys := range map[string][]string{
		flipsRoute:      {"character_id", "items", "totals"},
		timeseriesRoute: {"character_id", "days", "unrecognized_income", "unrecognized_spend"},
		topItemsRoute:   {"character_id", "items"},
	} {
		rr := historyGet(t, s, withZone(route, ""), testOwnerID)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", route, rr.Code, rr.Body.String())
		}
		got := decode[map[string]any](t, rr.Body.Bytes())
		assertKeys(t, route, got, wantKeys...)
		for _, list := range []string{"items", "days"} {
			if v, present := got[list]; present {
				if arr, ok := v.([]any); !ok || len(arr) != 0 {
					t.Errorf("GET %s %s = %#v, want []", route, list, v)
				}
			}
		}
	}

	// A buy with no posted time (null buy_posted_at_ms and standing_ms) at a
	// zero price (null roi), sold later.
	free := offerRecord("free-buy", true, 0, 5, "BOUGHT", i64(1_000_000), 7, "Bones")
	seedOffers(t, s, free,
		offerRecord("free-sell", false, 100, 5, "SOLD", i64(2_500_000), 7, "Bones"))

	flips := decode[map[string]any](t, historyGet(t, s, charPath(testOwnerID, "/flips"), testOwnerID).Body.Bytes())
	totals := flips["totals"].(map[string]any)
	assertKeys(t, "totals", totals, "qty", "profit", "buy_cost", "tax", "lot_count")
	items := flips["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %v, want one", items)
	}
	item := items[0].(map[string]any)
	assertKeys(t, "ItemSummary", item, "qty", "profit", "buy_cost", "tax", "lot_count", "item_id", "item_name", "lots")
	lot := item["lots"].([]any)[0].(map[string]any)
	assertKeys(t, "Lot", lot, "item_id", "item_name", "qty", "buy_price", "sell_price", "buy_posted_at_ms",
		"buy_completed_at_ms", "sell_completed_at_ms", "buy_uuid", "sell_uuid", "buy_cost", "tax",
		"sell_revenue_net", "profit", "standing_ms")
	for key, want := range map[string]any{
		"buy_posted_at_ms": nil, "standing_ms": nil,
		"buy_completed_at_ms": float64(1_000_000), "sell_completed_at_ms": float64(2_500_000),
		"buy_uuid": "free-buy", "sell_uuid": "free-sell", "buy_cost": float64(0),
		"tax": float64(10), "sell_revenue_net": float64(490), "profit": float64(490),
	} {
		if lot[key] != want {
			t.Errorf("lot %s = %#v, want %#v", key, lot[key], want)
		}
	}

	top := decode[map[string]any](t, historyGet(t, s, charPath(testOwnerID, "/top-items"), testOwnerID).Body.Bytes())
	topItem := top["items"].([]any)[0].(map[string]any)
	assertKeys(t, "TopItem", topItem, "qty", "profit", "buy_cost", "tax", "lot_count", "item_id", "item_name", "roi", "profit_per_unit")
	if topItem["roi"] != nil {
		t.Errorf("roi = %#v, want null for a zero buy cost", topItem["roi"])
	}
	if topItem["profit_per_unit"] != float64(98) {
		t.Errorf("profit_per_unit = %#v, want 98", topItem["profit_per_unit"])
	}

	ts := decode[map[string]any](t, historyGet(t, s, charPath(testOwnerID, "/timeseries?start_ms=0&end_ms=3000000&tz=America/New_York"), testOwnerID).Body.Bytes())
	days := ts["days"].([]any)
	if len(days) == 0 {
		t.Fatalf("days = %v, want the dense series", days)
	}
	for _, raw := range days {
		day := raw.(map[string]any)
		assertKeys(t, "Day", day, "date", "flip_profit", "non_flip_income", "non_flip_spend")
		if date, _ := day["date"].(string); len(date) != len("2006-01-02") || date[4] != '-' || date[7] != '-' {
			t.Errorf("day date = %q, want YYYY-MM-DD", date)
		}
	}
}

// tz is required on /api/timeseries and is exactly an IANA database name, the
// same rule as display.timezone: absent, repeated, empty, "Local", an offset
// and a path-like name are each a 422 invalid_fields, never a silent default
// to the server's zone.
func TestHistoryTimeseriesRequiresAnIANAZone(t *testing.T) {
	s := newTestServer(t, nil, nil)
	for _, query := range []string{
		"", "start_ms=0&end_ms=1000",
		"tz=", "tz=Local", "tz=Mars/Olympus", "tz=-04:00", "tz=%2B02:00", "tz=EDT5", "tz=..%2F..%2Fetc%2Fpasswd",
		"tz=America/New_York&tz=America/New_York", "tz=America/New_York&tz=UTC", "tz=UTC&tz=Local",
		"TZ=America/New_York", "timezone=America/New_York",
	} {
		rr := historyGet(t, s, charPath(testOwnerID, "/timeseries?")+query, testOwnerID)
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET /api/timeseries?%s = %d, want 422: %s", query, rr.Code, rr.Body.String())
			continue
		}
		if code := decode[errorBody](t, rr.Body.Bytes()).Code; code != "invalid_fields" {
			t.Errorf("GET /api/timeseries?%s code = %q, want invalid_fields", query, code)
		}
	}
	for _, zone := range []string{"America/New_York", "Australia/Sydney", "UTC", "Asia/Kolkata"} {
		if rr := historyGet(t, s, charPath(testOwnerID, "/timeseries?tz=")+zone, testOwnerID); rr.Code != http.StatusOK {
			t.Errorf("GET /api/timeseries?tz=%s = %d, want 200: %s", zone, rr.Code, rr.Body.String())
		}
	}
}

// The response is built from the request alone: the same Account's same
// offers fall on different calendar days under different tz values, and a
// range's zero-fill days are that zone's. 2026-04-04T13:00:00Z is Sydney's
// midnight (+11) but still the morning of the 4th in New York and in UTC.
func TestHistoryTimeseriesDaysFollowTheRequestedZone(t *testing.T) {
	s := newTestServer(t, nil, nil)
	const sydneyMidnight = int64(1_775_307_600_000) // 2026-04-05T00:00:00+11:00
	seedOffers(t, s,
		offerRecord("b", true, 100, 1, "BOUGHT", i64(sydneyMidnight-3_600_000), 1, "Fire rune"),
		offerRecord("s", false, 150, 1, "SOLD", i64(sydneyMidnight), 1, "Fire rune"),
	)
	type body struct {
		Days []struct {
			Date       string `json:"date"`
			FlipProfit int64  `json:"flip_profit"`
		} `json:"days"`
	}
	profitDay := func(query string) string {
		t.Helper()
		got := getOwnedJSON[body](t, s, charPath(testOwnerID, "/timeseries?")+query, testOwnerID)
		for _, d := range got.Days {
			if d.FlipProfit != 0 {
				return d.Date
			}
		}
		t.Fatalf("GET /api/timeseries?%s has no day with profit: %+v", query, got)
		return ""
	}
	for zone, want := range map[string]string{
		"Australia/Sydney": "2026-04-05", "America/New_York": "2026-04-04", "UTC": "2026-04-04", "Pacific/Kiritimati": "2026-04-05",
	} {
		if got := profitDay("tz=" + zone); got != want {
			t.Errorf("tz=%s: flip landed on %s, want %s", zone, got, want)
		}
	}

	// A range of Sydney's days, sent with Sydney's tz, is those whole days;
	// the same instants in New York begin the evening before.
	start, end := sydneyMidnight-24*3_600_000*2, sydneyMidnight+25*3_600_000
	sydney := getOwnedJSON[body](t, s, fmt.Sprintf(charPath(testOwnerID, "/timeseries?start_ms=%d&end_ms=%d&tz=Australia/Sydney"), start, end), testOwnerID)
	if dates := historyDays(sydney.Days); !slices.Equal(dates, []string{"2026-04-03", "2026-04-04", "2026-04-05"}) {
		t.Errorf("Sydney days = %v, want 2026-04-03..2026-04-05", dates)
	}
	newYork := getOwnedJSON[body](t, s, fmt.Sprintf(charPath(testOwnerID, "/timeseries?start_ms=%d&end_ms=%d&tz=America/New_York"), start, end), testOwnerID)
	if dates := historyDays(newYork.Days); !slices.Equal(dates, []string{"2026-04-02", "2026-04-03", "2026-04-04", "2026-04-05"}) {
		t.Errorf("New York days = %v, want 2026-04-02..2026-04-05", dates)
	}
}

func historyDays[D any](days []D) []string {
	out := make([]string, 0, len(days))
	for _, d := range days {
		out = append(out, reflect.ValueOf(d).FieldByName("Date").String())
	}
	return out
}

// The approved dense-response budget: an extreme span over a tiny fixture is
// a safe 503 rather than a truncated or enormous 200, while equal bounds --
// however far out -- remain an empty series.
func TestHistoryTimeseriesBudget(t *testing.T) {
	s := newTestServer(t, nil, nil)
	seedOffers(t, s,
		offerRecord("b", true, 100, 10, "BOUGHT", i64(1_000), 1, "Fire rune"),
		offerRecord("s", false, 300, 10, "SOLD", i64(2_000), 1, "Fire rune"),
	)
	for _, query := range []string{"start_ms=0&end_ms=9007199254740991", "start_ms=0", "start_ms=9007199254740990&end_ms=9007199254740991"} {
		rr := historyGet(t, s, withZone(charPath(testOwnerID, "/timeseries"), query), testOwnerID)
		if rr.Code != http.StatusServiceUnavailable {
			t.Errorf("GET /api/timeseries?%s = %d, want 503: %s", query, rr.Code, rr.Body.String())
			continue
		}
		if code := decode[errorBody](t, rr.Body.Bytes()).Code; code != "timeseries_too_large" {
			t.Errorf("GET /api/timeseries?%s code = %q, want timeseries_too_large", query, code)
		}
	}
	rr := historyGet(t, s, charPath(testOwnerID, "/timeseries?start_ms=9007199254740991&end_ms=9007199254740991&tz=America/New_York"), testOwnerID)
	if rr.Code != http.StatusOK {
		t.Fatalf("equal far bounds = %d: %s", rr.Code, rr.Body.String())
	}
	if days := decode[map[string]any](t, rr.Body.Bytes())["days"].([]any); len(days) != 0 {
		t.Errorf("equal far bounds days = %v, want []", days)
	}
	// The other reads have no dense presentation and so no budget.
	for _, route := range []string{flipsRoute, topItemsRoute} {
		if rr := historyGet(t, s, route+"?start_ms=0&end_ms=9007199254740991", testOwnerID); rr.Code != http.StatusOK {
			t.Errorf("GET %s over the widest range = %d, want 200", route, rr.Code)
		}
	}
}

// Ownership before matching. alice holds only the BUY of a trade and bob
// only the SELL, under the same uuids and item id: pooled, FIFO would pair
// them into a lot neither Account ever made. Both Accounts also hold an
// unknown-completion buy under one shared uuid, which alice force_flips and
// bob marks not_flip -- conflicting judgments that must each apply only to
// their own Portfolio.
func TestHistoryOwnershipPrecedesMatching(t *testing.T) {
	alice, _ := twoServers(t)
	seedOffersFor(t, alice, testOwnerID,
		offerRecord("trap-buy", true, 100, 10, "BOUGHT", i64(1_000_000), 1, "Fire rune"),
	)
	seedOffersFor(t, alice, secondOwnerID,
		offerRecord("trap-sell", false, 300, 10, "SOLD", i64(2_000_000), 1, "Fire rune"),
	)
	unknownBuy := func(price int64) journal.OfferRecord {
		r := offerRecord("shared-unknown", true, price, 2, "BOUGHT", nil, 2, "Nature rune")
		r.PostedAtMs = i64(3_000_000)
		return r
	}
	seedOffersFor(t, alice, testOwnerID, unknownBuy(50),
		offerRecord("nat-sell", false, 80, 2, "SOLD", i64(4_000_000), 2, "Nature rune"))
	seedOffersFor(t, alice, secondOwnerID, unknownBuy(500))
	seedOverrideFor(t, alice, testOwnerID, "shared-unknown", "force_flip")
	seedOverrideFor(t, alice, secondOwnerID, "shared-unknown", "not_flip")

	type flipsBody struct {
		Items []struct {
			ItemID int `json:"item_id"`
			Lots   []struct {
				BuyUUID  string `json:"buy_uuid"`
				SellUUID string `json:"sell_uuid"`
			} `json:"lots"`
		} `json:"items"`
		Totals struct {
			LotCount int   `json:"lot_count"`
			Profit   int64 `json:"profit"`
		} `json:"totals"`
	}
	type timeseriesBody struct {
		Days []struct {
			FlipProfit    int64 `json:"flip_profit"`
			NonFlipIncome int64 `json:"non_flip_income"`
			NonFlipSpend  int64 `json:"non_flip_spend"`
		} `json:"days"`
		UnrecognizedIncome int64 `json:"unrecognized_income"`
		UnrecognizedSpend  int64 `json:"unrecognized_spend"`
	}

	// alice: her force_flip re-admits her unknown-completion buy at its
	// posted time, so it pairs with her own later sell (one Nature rune lot:
	// (80*2 - 1*2) - 50*2 = 58); her trap-buy never finds a sell.
	aliceFlips := getOwnedJSON[flipsBody](t, alice, charPath(testOwnerID, "/flips"), testOwnerID)
	if aliceFlips.Totals.LotCount != 1 || aliceFlips.Totals.Profit != 58 ||
		aliceFlips.Items[0].Lots[0].BuyUUID != "shared-unknown" || aliceFlips.Items[0].Lots[0].SellUUID != "nat-sell" {
		t.Errorf("alice flips = %+v, want only her own force_flipped Nature rune lot", aliceFlips)
	}
	aliceTS := getOwnedJSON[timeseriesBody](t, alice, charPath(testOwnerID, "/timeseries?tz=America/New_York"), testOwnerID)
	var aliceSpend, aliceIncome, aliceProfit int64
	for _, d := range aliceTS.Days {
		aliceSpend += d.NonFlipSpend
		aliceIncome += d.NonFlipIncome
		aliceProfit += d.FlipProfit
	}
	if aliceSpend != 1_000 || aliceIncome != 0 || aliceProfit != 58 ||
		aliceTS.UnrecognizedSpend != 0 || aliceTS.UnrecognizedIncome != 0 {
		t.Errorf("alice timeseries = %+v, want her unsold trap-buy as 1000 dated spend and nothing unrecognized", aliceTS)
	}

	// bob: no lot at all -- his sell has no buy of his own to consume, and
	// his not_flip keeps his unknown-time buy out of matching; its 500*2 is
	// unrecognized (never dated) spend, his sell dated non-flip income.
	bobFlips := getOwnedJSON[flipsBody](t, alice, charPath(secondOwnerID, "/flips"), secondOwnerID)
	if bobFlips.Totals.LotCount != 0 || len(bobFlips.Items) != 0 {
		t.Errorf("bob flips = %+v, want no lots: the cross-Account pairing must not exist", bobFlips)
	}
	bobTS := getOwnedJSON[timeseriesBody](t, alice, charPath(secondOwnerID, "/timeseries?tz=America/New_York"), secondOwnerID)
	var bobSpend, bobIncome int64
	for _, d := range bobTS.Days {
		bobSpend += d.NonFlipSpend
		bobIncome += d.NonFlipIncome
	}
	if bobSpend != 0 || bobIncome != 3_000-60 || bobTS.UnrecognizedSpend != 1_000 || bobTS.UnrecognizedIncome != 0 {
		t.Errorf("bob timeseries = %+v, want 2940 dated income and 1000 unrecognized spend", bobTS)
	}

	aliceTop := getOwnedJSON[topItemsResponse](t, alice, charPath(testOwnerID, "/top-items"), testOwnerID)
	if len(aliceTop.Items) != 1 || aliceTop.Items[0].ItemID != 2 || aliceTop.Items[0].Profit != 58 {
		t.Errorf("alice top items = %+v, want only Nature rune at 58", aliceTop.Items)
	}
	if bobTop := getOwnedJSON[topItemsResponse](t, alice, charPath(secondOwnerID, "/top-items"), secondOwnerID); len(bobTop.Items) != 0 {
		t.Errorf("bob top items = %+v, want []", bobTop.Items)
	}
}

// Filtering happens after matching over the Account's full history: a range
// holding only the sell still prices it from the earlier buy outside it, and
// the item filter does not drop that buy either.
func TestHistoryFiltersAfterFullHistoryMatching(t *testing.T) {
	s := newTestServer(t, nil, nil)
	seedOffers(t, s,
		offerRecord("old-buy", true, 100, 10, "BOUGHT", i64(1_000), 1, "Fire rune"),
		offerRecord("other", true, 5, 1, "BOUGHT", i64(1_500), 2, "Air rune"),
		offerRecord("in-range-sell", false, 300, 10, "SOLD", i64(10_000), 1, "Fire rune"),
	)
	got := getOwnedJSON[flipSummary](t, s, charPath(testOwnerID, "/flips?item=Fire+rune&start_ms=10000&end_ms=10001"), testOwnerID)
	if got.Totals.LotCount != 1 || got.Totals.BuyCost != 1_000 || got.Items[0].Lots[0].BuyUUID != "old-buy" {
		t.Errorf("flips = %+v, want the in-range sell priced from the buy at 1000ms", got)
	}
	// [start, end): the sell exactly at end_ms is outside, and equal bounds
	// are empty.
	for _, query := range []string{"start_ms=0&end_ms=10000", "start_ms=10000&end_ms=10000"} {
		if got := getOwnedJSON[flipSummary](t, s, charPath(testOwnerID, "/flips?")+query, testOwnerID); got.Totals.LotCount != 0 {
			t.Errorf("flips?%s = %+v, want no lots", query, got.Totals)
		}
	}
}

// Derived reads write nothing: the journal's bytes are identical before and
// after every read, successful or refused.
func TestHistoryReadsWriteNothing(t *testing.T) {
	s := newTestServer(t, nil, nil)
	seedOffers(t, s,
		offerRecord("b", true, 100, 10, "BOUGHT", i64(1_000), 1, "Fire rune"),
		offerRecord("s", false, 300, 10, "SOLD", i64(2_000), 1, "Fire rune"),
	)
	seedOverrideFor(t, s, testOwnerID, "b", "force_flip")
	fingerprint := func() [32]byte {
		h := sha256.New()
		for _, suffix := range []string{"", "-wal"} {
			b, err := os.ReadFile(s.journalPath + suffix)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			h.Write(b)
		}
		var out [32]byte
		copy(out[:], h.Sum(nil))
		return out
	}
	before := fingerprint()
	for _, route := range historyRoutes {
		for _, query := range []string{"", "start_ms=0&end_ms=5000", "start=1", "start_ms=0&end_ms=9007199254740991"} {
			historyGet(t, s, withZone(route, query), testOwnerID)
		}
	}
	if after := fingerprint(); after != before {
		t.Error("journal.db changed across derived-history reads")
	}
}

// The generated spec documents exactly the served grammar: the millisecond
// bounds (and item, on /api/flips alone) with no retired start/end, every
// status a caller can receive, the Browser cookie, and the exact response
// definitions.
func TestHistoryOperationsDocumentTheServedContract(t *testing.T) {
	spec := loadSwaggerSpec(t)
	for _, want := range []struct {
		path     string
		params   []string
		statuses []string
		success  string
	}{
		{"/api/characters/{character_id}/flips", []string{"path:character_id", "query:end_ms", "query:item", "query:start_ms"},
			[]string{"200", "400", "401", "403", "404", "422", "500"}, "#/definitions/web.SummaryResultDoc"},
		{"/api/characters/{character_id}/timeseries", []string{"path:character_id", "query:end_ms", "query:start_ms", "query:tz"},
			[]string{"200", "400", "401", "403", "404", "422", "500", "503"}, "#/definitions/web.TimeseriesDoc"},
		{"/api/characters/{character_id}/top-items", []string{"path:character_id", "query:end_ms", "query:start_ms"},
			[]string{"200", "400", "401", "403", "404", "422", "500"}, "#/definitions/web.TopItemsDoc"},
	} {
		op := specOperation(t, spec, "get", want.path)
		params := specParameters(op)
		var names []string
		for name, param := range params {
			names = append(names, name)
			if required := name == "query:tz" || name == "path:character_id"; (param["required"] == true) != required {
				t.Errorf("GET %s parameter %s required = %v, want %v: only the Character and tz are required", want.path, name, param["required"], required)
			}
		}
		sort.Strings(names)
		if !slices.Equal(names, want.params) {
			t.Errorf("GET %s parameters = %v, want exactly %v", want.path, names, want.params)
		}
		responses := op["responses"].(map[string]any)
		statuses := sortedKeys(responses)
		if !slices.Equal(statuses, want.statuses) {
			t.Errorf("GET %s statuses = %v, want exactly %v", want.path, statuses, want.statuses)
		}
		if ref := responses["200"].(map[string]any)["schema"].(map[string]any)["$ref"]; ref != want.success {
			t.Errorf("GET %s 200 schema = %v, want %s", want.path, ref, want.success)
		}
		description, _ := op["description"].(string)
		for _, phrase := range []string{"Verified Browser", "[start_ms, end_ms)", "9007199254740991", "retired start and end", "no-store"} {
			if !strings.Contains(description, phrase) {
				t.Errorf("GET %s description does not say %q", want.path, phrase)
			}
		}
	}
	timeseries, _ := specOperation(t, spec, "get", "/api/characters/{character_id}/timeseries")["description"].(string)
	for _, phrase := range []string{"10000 days", "timeseries_too_large", "year 9999"} {
		if !strings.Contains(timeseries, phrase) {
			t.Errorf("GET /api/timeseries description does not document the dense budget: missing %q", phrase)
		}
	}
}

// docs_types.go's history definitions mirror, field for field and in order,
// the JSON the handlers actually serialize -- including MatchedLot's custom
// MarshalJSON, which its own struct tags do not describe.
func TestHistoryDocsMirrorTheServedShapes(t *testing.T) {
	// An embedded struct's members are promoted into the wire object, in place.
	var fieldTags func(typ reflect.Type) []string
	fieldTags = func(typ reflect.Type) []string {
		tags := make([]string, 0, typ.NumField())
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			if field.Anonymous {
				tags = append(tags, fieldTags(field.Type)...)
				continue
			}
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			tags = append(tags, name)
		}
		return tags
	}
	jsonTags := func(v any) []string { return fieldTags(reflect.TypeOf(v)) }
	for _, pair := range []struct {
		name             string
		served, document any
	}{
		{"Totals", matching.Totals{}, TotalsDoc{}},
		{"ItemSummary", matching.ItemSummary{}, ItemSummaryDoc{}},
		{"Flips", flipsResponse{}, SummaryResultDoc{}},
		{"Day", matching.Day{}, DayDoc{}},
		{"Timeseries", timeseriesResponse{}, TimeseriesDoc{}},
		{"TopItem", matching.TopItem{}, TopItemDoc{}},
		{"TopItems", topItemsResponse{}, TopItemsDoc{}},
		{"History", historyResponse{}, HistoryResponseDoc{}},
		{"HistoryFilters", historySelection{}, HistoryFiltersDoc{}},
		{"HistoryItem", historyItem{}, HistoryItemDoc{}},
		{"HistoryBucket", historyBucket{}, HistoryBucketDoc{}},
		{"HistoryFlip", historyFlip{}, HistoryFlipDoc{}},
	} {
		if served, documented := jsonTags(pair.served), jsonTags(pair.document); !slices.Equal(served, documented) {
			t.Errorf("%s doc fields = %v, served %v", pair.name, documented, served)
		}
	}

	raw, err := json.Marshal(matching.MatchedLot{})
	if err != nil {
		t.Fatal(err)
	}
	var lot map[string]any
	if err := json.Unmarshal(raw, &lot); err != nil {
		t.Fatal(err)
	}
	documented := jsonTags(MatchedLotDoc{})
	sort.Strings(documented)
	if served := sortedKeys(lot); !slices.Equal(served, documented) {
		t.Errorf("MatchedLotDoc fields = %v, served Lot %v", documented, served)
	}
}
