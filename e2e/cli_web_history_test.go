package e2e

// Issue #32 (T5): the derived history -- GET /api/flips, GET /api/timeseries
// and GET /api/top-items -- driven end to end against the compiled `flip web`
// binary over real HTTPS, by two separately authenticated Accounts on ONE
// shared journal.db.
//
// The fixture is built to be falsifiable rather than merely green. Both
// Accounts hold the SAME offer uuids for the SAME item ids at different
// prices and times, and each seeds its own, conflicting override on one
// shared uuid. Two cross-Account pairing traps sit in it: Account A holds
// only the BUY of a Law rune trade whose SELL only B holds (same uuid,
// "trap"), and B holds a free Death rune buy that A's later Death rune sell
// would consume if the ledgers were ever pooled. A query that lost its owner
// predicate, an override read across Accounts, or matching that ran before
// scoping would each produce plausible numbers -- and every assertion below
// would move.
//
// The server runs in America/New_York and every journey but the last asks for
// that zone's days (tz), so calendar days cross
// both 2026 daylight-saving transitions (the 23-hour 2026-03-08 and the
// 25-hour 2026-11-01), and FLIP_NOW freezes "today" at 2026-03-12 12:00
// local for the open-ended presentation rule.

import (
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	historyUserA   = "f3200000-0000-4000-8000-0000000000a1"
	historyUserB   = "f3200000-0000-4000-8000-0000000000b2"
	historyUserC   = "f3200000-0000-4000-8000-0000000000c3"
	historyPending = "f3200000-0000-4000-8000-0000000000d4"
	historyEmailA  = "history-a@example.com"
	historyEmailB  = "history-b@example.com"
	historyEmailC  = "history-c@example.com"
	historyEmailP  = "history-pending@example.com"
	maxSafeInteger = int64(9007199254740991)
)

func TestWebHistorySnapshotSevenDays(t *testing.T) {
	w := seedHistoryWorkdir(t)
	proc := startHistoryWeb(t, w)
	a := historyLogin(t, proc, historyEmailA)
	b := historyLogin(t, proc, historyEmailB)
	historyRefused(t, independentWebClient(t), proc.BaseURL, "/api/history?owner=other", http.StatusUnauthorized, "authentication_required")
	historyRefused(t, historyLogin(t, proc, historyEmailP), proc.BaseURL, "/api/history?owner=other", http.StatusForbidden, "email_verification_required")
	historyRefused(t, a, proc.BaseURL, "/api/history?owner=other", http.StatusUnprocessableEntity, "invalid_fields")
	got := historyOK(t, a, proc.BaseURL, "/api/history")
	if got["timezone"] != historyTZ || got["start_ms"] != float64(ny(2026, 3, 6, 0, 0, 0, 0)) || got["end_ms"] != float64(ny(2026, 3, 13, 0, 0, 0, 0)) {
		t.Fatalf("applied seven-day window: %v", got)
	}
	summary := got["summary"].(map[string]any)
	if summary["profit"] != float64(2322) || summary["flip_count"] != float64(3) {
		t.Fatalf("A summary = %v", summary)
	}
	buckets := got["buckets"].([]any)
	if len(buckets) != 7 || got["bucket_interval"] != "calendar_day" || buckets[len(buckets)-1].(map[string]any)["cumulative_profit"] != summary["profit"] {
		t.Fatalf("A buckets = %v", buckets)
	}
	rows := got["flips"].([]any)
	if len(rows) != 3 || rows[0].(map[string]any)["sell_uuid"] != "law-sell" || rows[2].(map[string]any)["sell_uuid"] != "sell-1" {
		t.Fatalf("A newest first = %v", rows)
	}
	bGot := historyOK(t, b, proc.BaseURL, "/api/history")
	if bGot["summary"].(map[string]any)["profit"] != float64(976) {
		t.Fatalf("B summary = %v", bGot["summary"])
	}
	if got["completeness"].(map[string]any)["status"] != "partial" || bGot["completeness"].(map[string]any)["status"] != "unknown" {
		t.Fatalf("completeness A/B = %v / %v", got["completeness"], bGot["completeness"])
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE user_preferences SET display_json = '{"theme":"dark","timezone":"UTC"}' WHERE user_id = ?`, historyUserB); err != nil {
		t.Fatal(err)
	}
	db.Close()
	utc := historyOK(t, b, proc.BaseURL, "/api/history")
	if utc["timezone"] != "UTC" || utc["start_ms"] != float64(time.Date(2026, 3, 6, 0, 0, 0, 0, time.UTC).UnixMilli()) || utc["snapshot_id"] == bGot["snapshot_id"] {
		t.Fatalf("Account-saved zone was not applied: %v", utc)
	}
}

func TestWebHistorySnapshotPagesInvalidateAfterPortfolioChange(t *testing.T) {
	w := seedHistoryWorkdir(t)
	completed := ny(2026, 3, 11, 1, 0, 0, 0)
	rows := []harness.GEOffer{{Owner: historyUserA, UUID: "page-buy", ItemID: 1, ItemName: "Fire rune", IsBuy: true, Price: 100, QtyFilled: 20, QtyTotal: 20, State: "BOUGHT", CompletedAtMs: &completed, ImportedAtMs: 1_700_000_100_000}}
	for i := 0; i < 20; i++ {
		at := ny(2026, 3, 12, 9, i, 0, 0)
		price := int64(100 + 2*(i%3))
		rows = append(rows, harness.GEOffer{Owner: historyUserA, UUID: "page-sell-" + strconv.Itoa(i), ItemID: 1, ItemName: "Fire rune", Price: price, QtyFilled: 1, QtyTotal: 1, State: "SOLD", CompletedAtMs: &at, ImportedAtMs: 1_700_000_100_000})
	}
	w.SeedOffers(t, rows)
	proc := startHistoryWeb(t, w)
	client := historyLogin(t, proc, historyEmailA)
	first := historyOK(t, client, proc.BaseURL, "/api/history")
	if len(first["flips"].([]any)) != 20 || first["summary"].(map[string]any)["flip_count"] != float64(23) {
		t.Fatalf("first page = %v", first)
	}
	profits := map[float64]bool{}
	for _, row := range first["flips"].([]any) {
		profits[row.(map[string]any)["profit"].(float64)] = true
	}
	if !profits[-2] || !profits[0] || !profits[2] || first["summary"].(map[string]any)["profit"] != float64(2320) {
		t.Fatalf("signed full-set profit = %v, page profits = %v", first["summary"], profits)
	}
	cursor, ok := first["next_cursor"].(string)
	if !ok || cursor == "" {
		t.Fatal("missing next cursor")
	}
	second := historyOK(t, client, proc.BaseURL, "/api/history?cursor="+url.QueryEscape(cursor))
	if len(second["flips"].([]any)) != 3 || second["next_cursor"] != nil || second["snapshot_id"] != first["snapshot_id"] || second["summary"].(map[string]any)["profit"] != first["summary"].(map[string]any)["profit"] {
		t.Fatalf("second page = %v", second)
	}
	newBuy, newSell := ny(2026, 3, 12, 10, 0, 0, 0), ny(2026, 3, 12, 11, 0, 0, 0)
	w.SeedOffers(t, []harness.GEOffer{
		{Owner: historyUserA, UUID: "uploaded-buy", ItemID: 2, ItemName: "Nature rune", IsBuy: true, Price: 10, QtyFilled: 1, QtyTotal: 1, State: "BOUGHT", CompletedAtMs: &newBuy, ImportedAtMs: 1_700_000_100_001},
		{Owner: historyUserA, UUID: "uploaded-sell", ItemID: 2, ItemName: "Nature rune", Price: 20, QtyFilled: 1, QtyTotal: 1, State: "SOLD", CompletedAtMs: &newSell, ImportedAtMs: 1_700_000_100_001},
	})
	historyRefused(t, client, proc.BaseURL, "/api/history?cursor="+url.QueryEscape(cursor), http.StatusConflict, "snapshot_invalidated")
	updated := historyOK(t, client, proc.BaseURL, "/api/history")
	if updated["snapshot_id"] == first["snapshot_id"] || updated["summary"].(map[string]any)["flip_count"] != float64(24) {
		t.Fatalf("refreshed snapshot = %v", updated)
	}
}

func TestWebHistoryGroupsPartialSellWithEarlierExactCosts(t *testing.T) {
	w := seedHistoryWorkdir(t)
	buyOne, buyTwo, sold := ny(2026, 3, 4, 9, 0, 0, 0), ny(2026, 3, 5, 9, 0, 0, 0), ny(2026, 3, 12, 9, 0, 0, 0)
	spentBuy, spentSell := int64(199), int64(1200)
	w.SeedOffers(t, []harness.GEOffer{
		{Owner: historyUserA, UUID: "split-buy-1", ItemID: 5, ItemName: "Vial", IsBuy: true, Price: 100, QtyFilled: 2, QtyTotal: 2, State: "BOUGHT", CompletedAtMs: &buyOne, Spent: &spentBuy, ImportedAtMs: 1_700_000_100_000},
		{Owner: historyUserA, UUID: "split-buy-2", ItemID: 5, ItemName: "Vial", IsBuy: true, Price: 200, QtyFilled: 1, QtyTotal: 1, State: "BOUGHT", CompletedAtMs: &buyTwo, ImportedAtMs: 1_700_000_100_000},
		{Owner: historyUserA, UUID: "split-sell", ItemID: 5, ItemName: "Vial", Price: 300, QtyFilled: 4, QtyTotal: 4, State: "SOLD", CompletedAtMs: &sold, Spent: &spentSell, ImportedAtMs: 1_700_000_100_000},
	})
	proc := startHistoryWeb(t, w)
	client := historyLogin(t, proc, historyEmailA)
	got := historyOK(t, client, proc.BaseURL, "/api/history")
	if got["summary"].(map[string]any)["flip_count"] != float64(4) || got["summary"].(map[string]any)["profit"] != float64(2805) {
		t.Fatalf("full set summary = %v", got["summary"])
	}
	flip := got["flips"].([]any)[0].(map[string]any)
	if flip["sell_uuid"] != "split-sell" || flip["matched_qty"] != float64(3) || flip["sold_qty"] != float64(4) || flip["unmatched_qty"] != float64(1) || flip["buy_cost"] != float64(399) || flip["profit"] != float64(483) || len(flip["lots"].([]any)) != 2 {
		t.Fatalf("grouped partial sell = %v", flip)
	}
	if got["completeness"].(map[string]any)["partial_flip_count"] != float64(1) {
		t.Fatalf("partial evidence = %v", got["completeness"])
	}
}

var historyZone = func() *time.Location {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic(err)
	}
	return loc
}()

// ny is Unix milliseconds for a wall-clock instant in the server's zone.
func ny(y int, mo time.Month, d, h, mi, s, ms int) int64 {
	return time.Date(y, mo, d, h, mi, s, ms*int(time.Millisecond), historyZone).UnixMilli()
}

func msPtr(v int64) *int64 { return &v }

var (
	// "today" for the server: 2026-03-12 12:00 New York.
	historyNow = ny(2026, 3, 12, 12, 0, 0, 0)

	aBuy1Posted    = ny(2026, 3, 6, 9, 0, 0, 456)
	aBuy1Completed = ny(2026, 3, 6, 10, 0, 0, 789)
	aSell1         = ny(2026, 3, 8, 23, 30, 0, 123) // late on the 23-hour day
	aBuy2          = ny(2026, 3, 9, 0, 0, 0, 0)     // exactly local midnight
	aSell2         = ny(2026, 3, 10, 0, 0, 0, 0)    // exactly local midnight
	aTrapBuy       = ny(2026, 3, 7, 12, 0, 0, 0)
	aUnknownPosted = ny(2026, 3, 7, 8, 0, 0, 0)
	aLawSell       = ny(2026, 3, 11, 12, 0, 0, 0)
	aFallLoot      = ny(2026, 11, 1, 23, 30, 0, 0) // late on the 25-hour day

	bBuy1     = ny(2026, 3, 6, 10, 0, 0, 0)
	bSell1    = ny(2026, 3, 9, 1, 0, 0, 0)
	bTrapSell = ny(2026, 3, 8, 12, 0, 0, 0)
	bFreeBuy  = ny(2026, 3, 7, 9, 0, 0, 0)
	bFreeSell = ny(2026, 3, 8, 9, 0, 0, 0)
)

// seedHistoryWorkdir creates every Account and both overlapping Portfolios.
//
// Account A's realized lots, in Unix milliseconds:
//
//	Fire rune:   buy-1 (spent 950 for 10, posted aBuy1Posted) -> sell-1 at 300,
//	             profit (3000 - 60) - 950 = 1990
//	Nature rune: buy-2 (200, no posted time) -> sell-2 at 260,
//	             profit (1300 - 25) - 1000 = 275
//	Law rune:    shared-unk (40 x3, unknown completion, A's force_flip
//	             re-admits it at its posted time) -> law-sell at 60,
//	             profit (180 - 3) - 120 = 57
//
// plus A's trap BUY of 4 Law runes (unmatched, 200 spent on 2026-03-07) and
// a Death rune SELL on 2026-11-01 with no buy of A's own (490 income).
//
// Account B's lots: Fire rune buy-1 (1000) -> sell-1 at 1100, profit 780;
// and Death rune free (0) -> free-sell at 100, profit 196, roi null. B's
// trap SELL of 4 Law runes is unmatched income (280 - 4 = 276), B's
// not_flip keeps its own shared-unk out of matching as unrecognized spend
// (45 x3 = 135), and b-unk-sell has no completion time (588 unrecognized
// income).
func seedHistoryWorkdir(t *testing.T) *harness.Workdir {
	t.Helper()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, historyUserA, historyEmailA, "active", true)
	seedLoginFixture(t, w, historyUserB, historyEmailB, "active", true)
	seedLoginFixture(t, w, historyUserC, historyEmailC, "active", true)
	seedLoginFixture(t, w, historyPending, historyEmailP, "pending", false)
	for _, owner := range []string{historyUserA, historyUserB, historyUserC, historyPending} {
		w.SeedCharacter(t, owner)
	}
	preferences := make([]harness.Preferences, 0, 4)
	for _, owner := range []string{historyUserA, historyUserB, historyUserC, historyPending} {
		preferences = append(preferences, harness.Preferences{UserID: owner, Version: 1, DefaultHorizonMinutes: 240, BlacklistIDsJSON: `[]`, DisplayJSON: `{"theme":"dark","timezone":"America/New_York"}`, NotificationsJSON: `{"fills":false,"sound":false}`, UpdatedAtMs: 1_700_000_000_000})
	}
	w.SeedPreferences(t, preferences)

	const imported = 1_700_000_100_000
	offer := func(owner, uuid string, item int, name string, buy bool, price, qty int64, completed, posted, spent *int64) harness.GEOffer {
		state := "SOLD"
		if buy {
			state = "BOUGHT"
		}
		return harness.GEOffer{
			Owner: owner, UUID: uuid, ItemID: item, ItemName: name, IsBuy: buy,
			Price: price, QtyFilled: qty, QtyTotal: qty, State: state,
			CompletedAtMs: completed, PostedAtMs: posted, ImportedAtMs: imported, Spent: spent,
		}
	}
	w.SeedOffers(t, []harness.GEOffer{
		offer(historyUserA, "buy-1", 1, "Fire rune", true, 100, 10, msPtr(aBuy1Completed), msPtr(aBuy1Posted), msPtr(950)),
		offer(historyUserA, "sell-1", 1, "Fire rune", false, 300, 10, msPtr(aSell1), nil, nil),
		offer(historyUserA, "buy-2", 2, "Nature rune", true, 200, 5, msPtr(aBuy2), nil, nil),
		offer(historyUserA, "sell-2", 2, "Nature rune", false, 260, 5, msPtr(aSell2), nil, nil),
		offer(historyUserA, "trap", 3, "Law rune", true, 50, 4, msPtr(aTrapBuy), nil, nil),
		offer(historyUserA, "shared-unk", 3, "Law rune", true, 40, 3, nil, msPtr(aUnknownPosted), nil),
		offer(historyUserA, "law-sell", 3, "Law rune", false, 60, 3, msPtr(aLawSell), nil, nil),
		offer(historyUserA, "fall-loot", 4, "Death rune", false, 500, 1, msPtr(aFallLoot), nil, nil),

		offer(historyUserB, "buy-1", 1, "Fire rune", true, 1_000, 10, msPtr(bBuy1), nil, nil),
		offer(historyUserB, "sell-1", 1, "Fire rune", false, 1_100, 10, msPtr(bSell1), nil, nil),
		offer(historyUserB, "trap", 3, "Law rune", false, 70, 4, msPtr(bTrapSell), nil, nil),
		offer(historyUserB, "shared-unk", 3, "Law rune", true, 45, 3, nil, msPtr(aUnknownPosted), nil),
		offer(historyUserB, "free", 4, "Death rune", true, 0, 2, msPtr(bFreeBuy), nil, msPtr(0)),
		offer(historyUserB, "free-sell", 4, "Death rune", false, 100, 2, msPtr(bFreeSell), nil, nil),
		offer(historyUserB, "b-unk-sell", 2, "Nature rune", false, 300, 2, nil, nil, nil),
	})
	// Conflicting judgments on the same uuid, each in its own Portfolio.
	w.SeedOverrides(t, []harness.FlipOverride{
		{Owner: historyUserA, UUID: "shared-unk", Override: "force_flip", UpdatedAt: 1_700_000_050_000},
		{Owner: historyUserB, UUID: "shared-unk", Override: "not_flip", UpdatedAt: 1_700_000_050_000},
	})
	return w
}

func startHistoryWeb(t *testing.T, w *harness.Workdir) *harness.WebProcess {
	t.Helper()
	return w.StartWeb(t, map[string]string{
		"TZ":       "America/New_York",
		"FLIP_NOW": strconv.FormatFloat(float64(historyNow)/1000, 'f', -1, 64),
	})
}

func historyLogin(t *testing.T, proc *harness.WebProcess, email string) *http.Client {
	t.Helper()
	client := independentWebClient(t)
	resp := e2eLoginClient(t, client, proc.BaseURL, email, loginFixturePassword)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
		t.Fatalf("login %s = %d: %s", email, resp.StatusCode, body)
	}
	return client
}

// historyGet reads one personal response and checks the headers every one
// of them -- success or refusal -- must carry.
func historyGet(t *testing.T, client *http.Client, baseURL, path string) (int, map[string]any, string) {
	t.Helper()
	for _, prefix := range []string{"/api/history", "/api/flips", "/api/timeseries", "/api/top-items"} {
		if strings.HasPrefix(path, prefix) {
			if _, signedIn := callerOwners.Load(client); signedIn {
				path = ownCharacterPath(t, client, strings.TrimPrefix(path, "/api"))
			} else {
				path = harness.CharacterPath(historyUserA, strings.TrimPrefix(path, "/api"))
			}
			break
		}
	}
	resp, raw := e2eGetJSON(t, client, baseURL, path)
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET %s Cache-Control = %q, want no-store", path, got)
	}
	if got := resp.Header.Get("Vary"); got != "Cookie, Authorization" {
		t.Errorf("GET %s Vary = %q, want %q", path, got, "Cookie, Authorization")
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("GET %s: decode %v: %s", path, err, raw)
	}
	return resp.StatusCode, body, raw
}

func historyOK(t *testing.T, client *http.Client, baseURL, path string) map[string]any {
	t.Helper()
	status, body, raw := historyGet(t, client, baseURL, path)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200: %s", path, status, raw)
	}
	if owner, ok := callerOwners.Load(client); ok && body["character_id"] != harness.CharacterOf(owner.(string)) {
		t.Errorf("GET %s character_id = %v, want the caller's Character", path, body["character_id"])
	}
	return body
}

func historyRefused(t *testing.T, client *http.Client, baseURL, path string, wantStatus int, wantCode string) {
	t.Helper()
	status, body, raw := historyGet(t, client, baseURL, path)
	if status != wantStatus || body["code"] != wantCode {
		t.Errorf("GET %s = %d %s, want %d %s", path, status, raw, wantStatus, wantCode)
	}
	if keys := e2eSortedKeys(body); strings.Join(keys, ",") != "code,detail" {
		t.Errorf("GET %s error keys = %v, want exactly [code detail]", path, keys)
	}
}

func q(start, end *int64) string {
	var parts []string
	if start != nil {
		parts = append(parts, "start_ms="+strconv.FormatInt(*start, 10))
	}
	if end != nil {
		parts = append(parts, "end_ms="+strconv.FormatInt(*end, 10))
	}
	if len(parts) == 0 {
		return ""
	}
	return "?" + strings.Join(parts, "&")
}

// historyTZ is the zone the journeys read days in: the server's own, so the
// frozen numbers below hold. TestWebHistoryDaysFollowTheRequestedZone sends
// others.
const historyTZ = "America/New_York"

// tsq is q plus the tz that /api/timeseries requires.
func tsq(start, end *int64) string { return tsqIn(start, end, historyTZ) }

func tsqIn(start, end *int64, zone string) string { return withTZ(q(start, end), zone) }

// withTZ adds tz=zone to query, which is empty or begins with "?".
func withTZ(query, zone string) string {
	if query == "" {
		return "?tz=" + zone
	}
	return query + "&tz=" + zone
}

// historyPath is route?query for a read that must be judged on the query
// alone: /api/timeseries gets the zone it requires, the others none.
func historyPath(route, query string) string {
	if query != "" {
		query = "?" + query
	}
	if route == "/api/timeseries" {
		query = withTZ(query, historyTZ)
	}
	return route + query
}

func assertExactKeys(t *testing.T, label string, m map[string]any, want ...string) {
	t.Helper()
	got := e2eSortedKeys(m)
	sortedWant := append([]string(nil), want...)
	for i := range sortedWant {
		for j := i + 1; j < len(sortedWant); j++ {
			if sortedWant[j] < sortedWant[i] {
				sortedWant[i], sortedWant[j] = sortedWant[j], sortedWant[i]
			}
		}
	}
	if strings.Join(got, ",") != strings.Join(sortedWant, ",") {
		t.Errorf("%s keys = %v, want exactly %v", label, got, sortedWant)
	}
}

func asList(t *testing.T, label string, v any) []map[string]any {
	t.Helper()
	raw, ok := v.([]any)
	if !ok {
		t.Fatalf("%s = %#v, want a JSON array ([] when empty)", label, v)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		out = append(out, item.(map[string]any))
	}
	return out
}

func num(v int64) float64 { return float64(v) }

var (
	totalsKeys      = []string{"qty", "profit", "buy_cost", "tax", "lot_count"}
	itemSummaryKeys = append(append([]string{}, totalsKeys...), "item_id", "item_name", "lots")
	lotKeys         = []string{"item_id", "item_name", "qty", "buy_price", "sell_price", "buy_posted_at_ms",
		"buy_completed_at_ms", "sell_completed_at_ms", "buy_uuid", "sell_uuid", "buy_cost", "tax",
		"sell_revenue_net", "profit", "standing_ms"}
	dayKeys     = []string{"date", "flip_profit", "non_flip_income", "non_flip_spend"}
	topItemKeys = append(append([]string{}, totalsKeys...), "item_id", "item_name", "roi", "profit_per_unit")
)

// flipsSummary reduces a /api/flips body to "item: lot buy->sell" lines,
// checking the exact shape of every object on the way.
func flipsSummary(t *testing.T, label string, body map[string]any) []string {
	t.Helper()
	assertExactKeys(t, label, body, "character_id", "items", "totals")
	assertExactKeys(t, label+" totals", body["totals"].(map[string]any), totalsKeys...)
	var out []string
	for _, item := range asList(t, label+" items", body["items"]) {
		assertExactKeys(t, label+" item", item, itemSummaryKeys...)
		for _, lot := range asList(t, label+" lots", item["lots"]) {
			assertExactKeys(t, label+" lot", lot, lotKeys...)
			out = append(out, item["item_name"].(string)+": "+lot["buy_uuid"].(string)+"->"+lot["sell_uuid"].(string))
		}
	}
	return out
}

func TestWebHistoryServesOnlyTheAuthenticatedAccount(t *testing.T) {
	t.Parallel()
	w := seedHistoryWorkdir(t)
	proc := startHistoryWeb(t, w)
	clientA := historyLogin(t, proc, historyEmailA)
	clientB := historyLogin(t, proc, historyEmailB)

	// -- /api/flips, unfiltered ------------------------------------------
	flipsA := historyOK(t, clientA, proc.BaseURL, "/api/flips")
	if got, want := flipsSummary(t, "A flips", flipsA), []string{
		"Fire rune: buy-1->sell-1", "Nature rune: buy-2->sell-2", "Law rune: shared-unk->law-sell",
	}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("A lots = %v, want exactly %v (ordered by profit; no cross-Account trap pairing)", got, want)
	}
	wantTotalsA := map[string]float64{"qty": 18, "profit": 2_322, "buy_cost": 2_070, "tax": 88, "lot_count": 3}
	for key, want := range wantTotalsA {
		if got := flipsA["totals"].(map[string]any)[key]; got != want {
			t.Errorf("A totals %s = %v, want %v", key, got, want)
		}
	}
	// The Fire rune lot, field by field: realized fill price (950 spent for
	// 10), millisecond timestamps, and standing time from the buy's posting.
	fireA := asList(t, "A items", flipsA["items"])[0]
	lot := asList(t, "A Fire lots", fireA["lots"])[0]
	for key, want := range map[string]any{
		"item_id": num(1), "item_name": "Fire rune", "qty": num(10), "buy_price": num(95), "sell_price": num(300),
		"buy_posted_at_ms": num(aBuy1Posted), "buy_completed_at_ms": num(aBuy1Completed),
		"sell_completed_at_ms": num(aSell1), "buy_uuid": "buy-1", "sell_uuid": "sell-1",
		"buy_cost": num(950), "tax": num(60), "sell_revenue_net": num(2_940), "profit": num(1_990),
		"standing_ms": num(aSell1 - aBuy1Posted),
	} {
		if lot[key] != want {
			t.Errorf("A Fire lot %s = %#v, want %#v", key, lot[key], want)
		}
	}
	// Unknown posted time stays null, never invented; the force_flip buy
	// reports the posted time FIFO ordered it by.
	natureLot := asList(t, "A Nature lots", asList(t, "A items", flipsA["items"])[1]["lots"])[0]
	if natureLot["buy_posted_at_ms"] != nil || natureLot["standing_ms"] != nil {
		t.Errorf("A Nature lot = %#v, want null buy_posted_at_ms and standing_ms", natureLot)
	}
	lawLot := asList(t, "A Law lots", asList(t, "A items", flipsA["items"])[2]["lots"])[0]
	if lawLot["buy_completed_at_ms"] != num(aUnknownPosted) || lawLot["profit"] != num(57) {
		t.Errorf("A Law lot = %#v, want A's force_flipped buy at its posted time, profit 57", lawLot)
	}

	flipsB := historyOK(t, clientB, proc.BaseURL, "/api/flips")
	if got, want := flipsSummary(t, "B flips", flipsB), []string{
		"Fire rune: buy-1->sell-1", "Death rune: free->free-sell",
	}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("B lots = %v, want exactly %v", got, want)
	}
	for key, want := range map[string]float64{"qty": 12, "profit": 976, "buy_cost": 10_000, "tax": 224, "lot_count": 2} {
		if got := flipsB["totals"].(map[string]any)[key]; got != want {
			t.Errorf("B totals %s = %v, want %v", key, got, want)
		}
	}
	bFire := asList(t, "B Fire lots", asList(t, "B items", flipsB["items"])[0]["lots"])[0]
	if bFire["buy_price"] != num(1_000) || bFire["sell_completed_at_ms"] != num(bSell1) {
		t.Errorf("B Fire lot = %#v, want B's own 1000 buy and sell time", bFire)
	}

	// -- /api/top-items -----------------------------------------------------
	topA := historyOK(t, clientA, proc.BaseURL, "/api/top-items")
	assertExactKeys(t, "A top-items", topA, "character_id", "items")
	wantTopA := []struct {
		name             string
		profit, roi, ppu float64
		qty, cost, lots  float64
	}{
		{"Fire rune", 1_990, 1_990.0 / 950, 199, 10, 950, 1},
		{"Nature rune", 275, 0.275, 55, 5, 1_000, 1},
		{"Law rune", 57, 0.475, 19, 3, 120, 1},
	}
	itemsA := asList(t, "A top items", topA["items"])
	if len(itemsA) != len(wantTopA) {
		t.Fatalf("A top items = %v, want %d", itemsA, len(wantTopA))
	}
	for i, want := range wantTopA {
		got := itemsA[i]
		assertExactKeys(t, "A TopItem", got, topItemKeys...)
		if got["item_name"] != want.name || got["profit"] != want.profit || got["qty"] != want.qty ||
			got["buy_cost"] != want.cost || got["lot_count"] != want.lots {
			t.Errorf("A top item %d = %#v, want %s profit %v", i, got, want.name, want.profit)
		}
		if roi, _ := got["roi"].(float64); math.Abs(roi-want.roi) > 1e-9 {
			t.Errorf("A %s roi = %#v, want %v", want.name, got["roi"], want.roi)
		}
		if got["profit_per_unit"] != want.ppu {
			t.Errorf("A %s profit_per_unit = %#v, want %v", want.name, got["profit_per_unit"], want.ppu)
		}
	}
	topB := asList(t, "B top items", historyOK(t, clientB, proc.BaseURL, "/api/top-items")["items"])
	if len(topB) != 2 || topB[0]["item_name"] != "Fire rune" || topB[1]["item_name"] != "Death rune" {
		t.Fatalf("B top items = %v, want Fire rune then Death rune", topB)
	}
	if topB[1]["roi"] != nil || topB[1]["profit_per_unit"] != num(98) {
		t.Errorf("B Death rune = %#v, want null roi (zero buy cost) and 98 per unit", topB[1])
	}
	if roi, _ := topB[0]["roi"].(float64); math.Abs(roi-0.078) > 1e-9 {
		t.Errorf("B Fire roi = %#v, want 0.078", topB[0]["roi"])
	}

	// -- /api/timeseries ----------------------------------------------------
	type day struct {
		date                  string
		profit, income, spend float64
	}
	readDays := func(label string, body map[string]any) []day {
		t.Helper()
		assertExactKeys(t, label, body, "character_id", "days", "unrecognized_income", "unrecognized_spend")
		var out []day
		for _, d := range asList(t, label+" days", body["days"]) {
			assertExactKeys(t, label+" day", d, dayKeys...)
			out = append(out, day{d["date"].(string), d["flip_profit"].(float64), d["non_flip_income"].(float64), d["non_flip_spend"].(float64)})
		}
		return out
	}
	assertDays := func(label string, got, want []day) {
		t.Helper()
		if len(got) != len(want) {
			t.Errorf("%s days = %+v, want %+v", label, got, want)
			return
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s days = %+v, want %+v", label, got, want)
				return
			}
		}
	}

	march7, march10 := ny(2026, 3, 7, 0, 0, 0, 0), ny(2026, 3, 10, 0, 0, 0, 0)
	tsA := historyOK(t, clientA, proc.BaseURL, "/api/timeseries"+tsq(&march7, &march10))
	// The end at local midnight adds no 2026-03-10, and A2's sell exactly at
	// that end is excluded; 2026-03-09 is a zero-filled gap.
	assertDays("A [03-07, 03-10)", readDays("A timeseries", tsA), []day{
		{"2026-03-07", 0, 0, 200},
		{"2026-03-08", 1_990, 0, 0},
		{"2026-03-09", 0, 0, 0},
	})
	if tsA["unrecognized_income"] != num(0) || tsA["unrecognized_spend"] != num(0) {
		t.Errorf("A unrecognized = %v/%v, want 0/0: A's force_flip matched its unknown-time buy", tsA["unrecognized_income"], tsA["unrecognized_spend"])
	}
	tsB := historyOK(t, clientB, proc.BaseURL, "/api/timeseries"+tsq(&march7, &march10))
	assertDays("B [03-07, 03-10)", readDays("B timeseries", tsB), []day{
		{"2026-03-07", 0, 0, 0},
		{"2026-03-08", 196, 276, 0},
		{"2026-03-09", 780, 0, 0},
	})
	if tsB["unrecognized_income"] != num(588) || tsB["unrecognized_spend"] != num(135) {
		t.Errorf("B unrecognized = %v/%v, want 588/135", tsB["unrecognized_income"], tsB["unrecognized_spend"])
	}
	// Unknown-time totals are all-history: equal bounds empty the dated
	// series but leave them unchanged.
	tsBEmpty := historyOK(t, clientB, proc.BaseURL, "/api/timeseries"+tsq(&march7, &march7))
	assertDays("B equal bounds", readDays("B equal", tsBEmpty), nil)
	if tsBEmpty["unrecognized_income"] != num(588) || tsBEmpty["unrecognized_spend"] != num(135) {
		t.Errorf("B unrecognized under equal bounds = %v/%v, want 588/135", tsBEmpty["unrecognized_income"], tsBEmpty["unrecognized_spend"])
	}
}

func TestWebHistoryFilterContract(t *testing.T) {
	t.Parallel()
	w := seedHistoryWorkdir(t)
	proc := startHistoryWeb(t, w)
	clientA := historyLogin(t, proc, historyEmailA)

	lotsFor := func(path string) []string {
		t.Helper()
		return flipsSummary(t, path, historyOK(t, clientA, proc.BaseURL, path))
	}
	march8, march10 := ny(2026, 3, 8, 0, 0, 0, 0), ny(2026, 3, 10, 0, 0, 0, 0)
	for _, tc := range []struct {
		name, path string
		want       []string
	}{
		// [start, end): the sell exactly at end_ms (sell-2, local midnight)
		// is out; the earlier buy outside the range still prices sell-1.
		{"half-open window", "/api/flips" + q(&march8, &march10), []string{"Fire rune: buy-1->sell-1"}},
		// The same instant as start is in.
		{"start inclusive", "/api/flips" + q(&march10, nil), []string{"Nature rune: buy-2->sell-2", "Law rune: shared-unk->law-sell"}},
		{"exact sell instant", "/api/flips" + q(msPtr(aSell1), msPtr(aSell1+1)), []string{"Fire rune: buy-1->sell-1"}},
		{"end exactly at the sell", "/api/flips" + q(nil, msPtr(aSell1)), nil},
		{"equal bounds", "/api/flips" + q(msPtr(aSell1), msPtr(aSell1)), nil},
		{"omitted bounds", "/api/flips", []string{"Fire rune: buy-1->sell-1", "Nature rune: buy-2->sell-2", "Law rune: shared-unk->law-sell"}},
		{"widest safe range", "/api/flips" + q(msPtr(0), msPtr(maxSafeInteger)), []string{"Fire rune: buy-1->sell-1", "Nature rune: buy-2->sell-2", "Law rune: shared-unk->law-sell"}},
		// Exact item names only.
		{"exact item", "/api/flips?item=Nature+rune", []string{"Nature rune: buy-2->sell-2"}},
		{"item with range keeps the earlier buy", "/api/flips?item=Fire%20rune" + strings.Replace(q(&march8, nil), "?", "&", 1), []string{"Fire rune: buy-1->sell-1"}},
		{"case-folded item", "/api/flips?item=nature+rune", nil},
		{"substring item", "/api/flips?item=Nature", nil},
		{"numeric item id", "/api/flips?item=2", nil},
		{"padded item", "/api/flips?item=%20Nature+rune", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := lotsFor(tc.path); strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("GET %s lots = %v, want %v", tc.path, got, tc.want)
			}
		})
	}

	// Earlier-buy/later-sell cost basis through the window: the lot keeps
	// buy-1's realized price and timestamps from before start_ms.
	windowed := historyOK(t, clientA, proc.BaseURL, "/api/flips"+q(&march8, &march10))
	fire := asList(t, "lots", asList(t, "items", windowed["items"])[0]["lots"])[0]
	if fire["buy_price"] != num(95) || fire["buy_completed_at_ms"] != num(aBuy1Completed) {
		t.Errorf("windowed lot = %#v, want buy-1's price 95 completed at %d", fire, aBuy1Completed)
	}
	empty := historyOK(t, clientA, proc.BaseURL, "/api/flips"+q(&march10, &march10))
	if items := asList(t, "empty items", empty["items"]); len(items) != 0 {
		t.Errorf("equal-bound items = %v, want []", items)
	}
	for _, key := range totalsKeys {
		if empty["totals"].(map[string]any)[key] != num(0) {
			t.Errorf("equal-bound totals %s = %v, want 0", key, empty["totals"].(map[string]any)[key])
		}
	}
	if items := asList(t, "top empty", historyOK(t, clientA, proc.BaseURL, "/api/top-items"+q(&march10, &march10))["items"]); len(items) != 0 {
		t.Errorf("equal-bound top items = %v, want []", items)
	}
	topWindow := asList(t, "top window", historyOK(t, clientA, proc.BaseURL, "/api/top-items"+q(&march8, &march10))["items"])
	if len(topWindow) != 1 || topWindow[0]["item_name"] != "Fire rune" || topWindow[0]["profit"] != num(1_990) {
		t.Errorf("windowed top items = %v, want only Fire rune at 1990", topWindow)
	}

	// -- timeseries presentation ------------------------------------------
	dates := func(path string) []string {
		t.Helper()
		var out []string
		for _, d := range asList(t, path, historyOK(t, clientA, proc.BaseURL, path)["days"]) {
			out = append(out, d["date"].(string))
		}
		return out
	}
	dayBefore := func(d string) string {
		parsed, _ := time.ParseInLocation("2006-01-02", d, historyZone)
		return parsed.AddDate(0, 0, -1).Format("2006-01-02")
	}
	march9 := ny(2026, 3, 9, 0, 0, 0, 0)
	// Only start: zero-filled through "today" (FLIP_NOW, 2026-03-12), and the
	// open end still admits the 2026-11-01 sale on its own day.
	if got, want := dates("/api/timeseries"+tsq(&march9, nil)), []string{"2026-03-09", "2026-03-10", "2026-03-11", "2026-03-12", "2026-11-01"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("start-only dates = %v, want %v", got, want)
	}
	// Only end: from the first active day through the day before a
	// local-midnight end.
	if got, want := dates("/api/timeseries"+tsq(nil, &march9)), []string{"2026-03-07", "2026-03-08"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("end-only dates = %v, want %v", got, want)
	}
	// Neither: the first through the last active day, densely.
	all := dates("/api/timeseries" + tsq(nil, nil))
	if len(all) == 0 || all[0] != "2026-03-07" || all[len(all)-1] != "2026-11-01" {
		t.Fatalf("unbounded dates = %v..., want 2026-03-07 through 2026-11-01", all)
	}
	for i := 1; i < len(all); i++ {
		if dayBefore(all[i]) != all[i-1] {
			t.Fatalf("unbounded series skips from %s to %s; it must be dense", all[i-1], all[i])
		}
	}
	// Both daylight-saving days are single buckets: the 23-hour day's 23:30
	// sale stays on 2026-03-08 and the 25-hour day's 23:30 sale on
	// 2026-11-01, and a window spanning exactly that 25-hour day is one day.
	fallStart, fallEnd := ny(2026, 11, 1, 0, 0, 0, 0), ny(2026, 11, 2, 0, 0, 0, 0)
	if fallEnd-fallStart != 25*3600*1000 {
		t.Fatalf("fixture premise: 2026-11-01 is %d ms long in New York", fallEnd-fallStart)
	}
	fall := asList(t, "fall", historyOK(t, clientA, proc.BaseURL, "/api/timeseries"+tsq(&fallStart, &fallEnd))["days"])
	if len(fall) != 1 || fall[0]["date"] != "2026-11-01" || fall[0]["non_flip_income"] != num(490) {
		t.Errorf("fall-back day = %v, want one 2026-11-01 bucket with 490 income", fall)
	}
	springStart, springEnd := ny(2026, 3, 8, 0, 0, 0, 0), ny(2026, 3, 9, 0, 0, 0, 0)
	if springEnd-springStart != 23*3600*1000 {
		t.Fatalf("fixture premise: 2026-03-08 is %d ms long in New York", springEnd-springStart)
	}
	spring := asList(t, "spring", historyOK(t, clientA, proc.BaseURL, "/api/timeseries"+tsq(&springStart, &springEnd))["days"])
	if len(spring) != 1 || spring[0]["date"] != "2026-03-08" || spring[0]["flip_profit"] != num(1_990) {
		t.Errorf("spring-forward day = %v, want one 2026-03-08 bucket with the 1990 flip", spring)
	}

	// The dense budget: the widest valid range over this tiny fixture is a
	// safe 503 -- not a truncated or enormous 200 -- and so is an open start
	// at 0, while equal bounds at the very top stay an empty 200.
	for _, path := range []string{
		"/api/timeseries" + tsq(msPtr(0), msPtr(maxSafeInteger)),
		"/api/timeseries" + tsq(msPtr(0), nil),
		"/api/timeseries" + tsq(msPtr(maxSafeInteger-1), msPtr(maxSafeInteger)),
	} {
		start := time.Now()
		historyRefused(t, clientA, proc.BaseURL, path, http.StatusServiceUnavailable, "timeseries_too_large")
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("GET %s took %v; the budget must be checked before span-sized work", path, elapsed)
		}
	}
	top := historyOK(t, clientA, proc.BaseURL, "/api/timeseries"+tsq(msPtr(maxSafeInteger), msPtr(maxSafeInteger)))
	if days := asList(t, "top days", top["days"]); len(days) != 0 {
		t.Errorf("equal bounds at the safe maximum = %v, want []", days)
	}
}

func TestWebHistoryRejectsUnauthenticatedAndInvalidInput(t *testing.T) {
	t.Parallel()
	w := seedHistoryWorkdir(t)
	proc := startHistoryWeb(t, w)
	routes := []string{"/api/flips", "/api/timeseries", "/api/top-items"}
	malformed := []string{"", "?start=1", "?start_ms=-1", "?start_ms=9&end_ms=1", "?user_id=" + historyUserB}

	// No session: 401 before any query is parsed, so a malformed request
	// learns nothing more than a clean one.
	anonymous := independentWebClient(t)
	for _, route := range routes {
		for _, query := range malformed {
			historyRefused(t, anonymous, proc.BaseURL, route+query, http.StatusUnauthorized, "authentication_required")
		}
	}

	// A pending Account holds a live session but is refused 403 -- again
	// before its query is looked at.
	pending := historyLogin(t, proc, historyEmailP)
	for _, route := range routes {
		for _, query := range malformed {
			historyRefused(t, pending, proc.BaseURL, route+query, http.StatusForbidden, "email_verification_required")
		}
	}

	// Authorization uses CURRENT Account state: C signs in verified, then
	// loses verification, then is disabled -- each takes effect on the very
	// next request of the same session.
	clientC := historyLogin(t, proc, historyEmailC)
	historyOK(t, clientC, proc.BaseURL, "/api/flips")
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE users SET email_verified_at_ms = NULL WHERE user_id = ?`, historyUserC); err != nil {
		t.Fatal(err)
	}
	for _, route := range routes {
		historyRefused(t, clientC, proc.BaseURL, route, http.StatusForbidden, "email_verification_required")
	}
	if _, err := db.Exec(`UPDATE users SET status = 'disabled' WHERE user_id = ?`, historyUserC); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	for _, route := range routes {
		historyRefused(t, clientC, proc.BaseURL, route, http.StatusUnauthorized, "authentication_required")
	}

	// A verified caller: every invalid value, retired alias and unlisted
	// field is 422 invalid_fields.
	clientA := historyLogin(t, proc, historyEmailA)
	invalid := []string{
		"start=1", "end=2", "start=1&end=2", "user_id=" + historyUserB, "owner=" + historyUserB, "account=1",
		"start_ms=", "start_ms=-1", "end_ms=-1", "start_ms=1.5", "start_ms=1e3", "start_ms=01", "start_ms=%2B1",
		"start_ms=9007199254740992", "end_ms=18446744073709551616", "start_ms=abc",
		"start_ms=1&start_ms=1", "start_ms=5&end_ms=4",
	}
	for _, route := range routes {
		for _, query := range invalid {
			historyRefused(t, clientA, proc.BaseURL, historyPath(route, query), http.StatusUnprocessableEntity, "invalid_fields")
		}
		// A body on a read is refused too.
		req, err := http.NewRequest(http.MethodGet, proc.BaseURL+scopedPortfolioPath(t, clientA, http.MethodGet, historyPath(route, "")), strings.NewReader(`{"user_id":"`+historyUserB+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := clientA.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnprocessableEntity || !contains(body, `"code":"invalid_fields"`) {
			t.Errorf("GET %s with a body = %d %s, want 422 invalid_fields", route, resp.StatusCode, body)
		}
	}
	// item is /api/flips' alone, and must be a nonempty name given once.
	for _, path := range []string{
		"/api/timeseries?item=Fire+rune&tz=" + historyTZ, "/api/top-items?item=Fire+rune",
		"/api/flips?item=", "/api/flips?item=Fire+rune&item=Fire+rune",
	} {
		historyRefused(t, clientA, proc.BaseURL, path, http.StatusUnprocessableEntity, "invalid_fields")
	}
	// tz is /api/timeseries' alone, and required there: missing, repeated,
	// empty, "Local" (the server's own zone) and an offset are all refused
	// rather than defaulted, and the other two reads, which never bucket by
	// day, take none.
	for _, path := range []string{
		"/api/timeseries", "/api/timeseries?start_ms=0&end_ms=1000", "/api/timeseries?tz=",
		"/api/timeseries?tz=Local", "/api/timeseries?tz=-04:00", "/api/timeseries?tz=Mars/Olympus",
		"/api/timeseries?tz=UTC&tz=UTC", "/api/flips?tz=" + historyTZ, "/api/top-items?tz=" + historyTZ,
	} {
		historyRefused(t, clientA, proc.BaseURL, path, http.StatusUnprocessableEntity, "invalid_fields")
	}

	// The refused user_id never selected B: A still sees exactly A's lots.
	if got := flipsSummary(t, "A after refusals", historyOK(t, clientA, proc.BaseURL, "/api/flips")); len(got) != 3 || got[0] != "Fire rune: buy-1->sell-1" {
		t.Errorf("A lots after refused owner selectors = %v", got)
	}
	aFire := asList(t, "A Fire lots", asList(t, "A items", historyOK(t, clientA, proc.BaseURL, "/api/flips")["items"])[0]["lots"])[0]
	if aFire["buy_price"] != num(95) {
		t.Errorf("A Fire lot buy_price = %v, want A's own 95", aFire["buy_price"])
	}
}

// Days are the request's zone, not the server's. The server here runs in
// America/New_York and Account A's offers sit on New York wall-clock times,
// yet a request for America/Los_Angeles days -- a range that crosses Los
// Angeles' own 23-hour 2026-03-08 -- buckets, zero-fills and ends on Los
// Angeles midnights. The same instants asked in New York's zone give the
// New York series, so the response follows tz and nothing else.
func TestWebHistoryDaysFollowTheRequestedZone(t *testing.T) {
	t.Parallel()
	w := seedHistoryWorkdir(t)
	proc := startHistoryWeb(t, w)
	clientA := historyLogin(t, proc, historyEmailA)

	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	at := func(y int, mo time.Month, d, h int) int64 {
		return time.Date(y, mo, d, h, 0, 0, 0, la).UnixMilli()
	}
	start, end := at(2026, 3, 7, 0), at(2026, 3, 10, 0)
	if at(2026, 3, 9, 0)-at(2026, 3, 8, 0) != 23*3600*1000 {
		t.Fatalf("fixture premise: 2026-03-08 is not a 23-hour day in Los Angeles")
	}

	type day struct {
		date                 string
		profit, nonFlipSpend float64
	}
	read := func(zone string) []day {
		t.Helper()
		var out []day
		body := historyOK(t, clientA, proc.BaseURL, "/api/timeseries"+tsqIn(&start, &end, zone))
		for _, d := range asList(t, zone+" days", body["days"]) {
			out = append(out, day{d["date"].(string), d["flip_profit"].(float64), d["non_flip_spend"].(float64)})
		}
		return out
	}
	// Los Angeles: the late-night 03-08 Fire rune sale (New York 23:30) is
	// still the 8th, but the Nature rune sale at New York midnight on the
	// 10th is 21:00 on the 9th, and the range ends at Los Angeles midnight
	// so the 10th never appears.
	if got, want := read("America/Los_Angeles"), []day{{"2026-03-07", 0, 200}, {"2026-03-08", 1_990, 0}, {"2026-03-09", 275, 0}}; !slices.Equal(got, want) {
		t.Errorf("Los Angeles days = %+v, want %+v", got, want)
	}
	// New York, same instants: the range begins at 03:00 on the 7th and ends
	// at 03:00 on the 10th, so the Nature sale is on the 10th.
	if got, want := read("America/New_York"), []day{{"2026-03-07", 0, 200}, {"2026-03-08", 1_990, 0}, {"2026-03-09", 0, 0}, {"2026-03-10", 275, 0}}; !slices.Equal(got, want) {
		t.Errorf("New York days = %+v, want %+v", got, want)
	}

	// "Today" is the request's zone's day too: FLIP_NOW is 2026-03-12 12:00
	// in New York, which Tokyo is already 2026-03-13 01:00 into.
	startOnly := ny(2026, 3, 11, 0, 0, 0, 0)
	lastDay := func(zone string) string {
		days := asList(t, zone, historyOK(t, clientA, proc.BaseURL, "/api/timeseries"+tsqIn(&startOnly, nil, zone))["days"])
		var dates []string
		for _, d := range days {
			dates = append(dates, d["date"].(string))
		}
		// The 2026-11-01 sale is past "today" and listed on its own day.
		return dates[len(dates)-2]
	}
	if got := lastDay("America/New_York"); got != "2026-03-12" {
		t.Errorf("New York today = %s, want 2026-03-12", got)
	}
	if got := lastDay("Asia/Tokyo"); got != "2026-03-13" {
		t.Errorf("Tokyo today = %s, want 2026-03-13", got)
	}
}
