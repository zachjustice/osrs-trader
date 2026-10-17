package web

// history_snapshot_api_test.go pins GET /api/history's date and item
// selection through the raw Handler(): ranges resolved in the Account's saved
// zone at the read instant, filters applied only after full-Portfolio
// matching and sell grouping, bounded all-time charts, and cursors bound to
// the selection and the first page's read instant. Policy, headers and the
// compiled process are pinned in e2e/cli_web_history_test.go.

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

type snapshotRead struct {
	StartMs        *int64 `json:"start_ms"`
	EndMs          int64  `json:"end_ms"`
	Timezone       string `json:"timezone"`
	BucketInterval string `json:"bucket_interval"`
	GeneratedAtMs  int64  `json:"generated_at_ms"`
	SnapshotID     string `json:"snapshot_id"`
	Filters        struct {
		Range     string  `json:"range"`
		StartDate *string `json:"start_date"`
		EndDate   *string `json:"end_date"`
		ItemID    *int    `json:"item_id"`
		Query     *string `json:"query"`
	} `json:"filters"`
	Summary struct {
		Profit    int64 `json:"profit"`
		FlipCount int   `json:"flip_count"`
		BuyCost   int64 `json:"buy_cost"`
	} `json:"summary"`
	Completeness struct {
		UnmatchedBuyCount int `json:"unmatched_buy_count"`
		UnknownTimeCount  int `json:"unknown_time_count"`
	} `json:"completeness"`
	Items []struct {
		ItemID   int    `json:"item_id"`
		ItemName string `json:"item_name"`
	} `json:"items"`
	Buckets []struct {
		StartMs          int64 `json:"start_ms"`
		EndMs            int64 `json:"end_ms"`
		Profit           int64 `json:"profit"`
		CumulativeProfit int64 `json:"cumulative_profit"`
	} `json:"buckets"`
	Flips []struct {
		SellUUID      string `json:"sell_uuid"`
		ItemID        int    `json:"item_id"`
		CompletedAtMs int64  `json:"completed_at_ms"`
		BuyCost       int64  `json:"buy_cost"`
		Profit        int64  `json:"profit"`
	} `json:"flips"`
	NextCursor *string `json:"next_cursor"`
}

// seedDisplayZone gives owner the saved display timezone History reads.
func seedDisplayZone(t *testing.T, s *Server, owner auth.UserID, zone string) {
	t.Helper()
	seedCharacter(t, s.journalPath, owner)
	display, _ := json.Marshal(map[string]string{"theme": "dark", "timezone": zone})
	if _, err := openJournalFile(t, s.journalPath).Exec(`INSERT INTO user_preferences
		(user_id, version, default_horizon_minutes, members, blacklist_ids_json,
		 min_profit_per_slot, min_net_margin, display_json, notifications_json, updated_at_ms)
		VALUES (?, 1, 240, 0, '[]', 0, 0, ?, '{"fills":false,"sound":false}', 1)
		ON CONFLICT(user_id) DO UPDATE SET display_json = excluded.display_json`, string(owner), string(display)); err != nil {
		t.Fatalf("seed display zone: %v", err)
	}
}

func freezeNow(t *testing.T, ms int64) {
	t.Setenv("FLIP_NOW", strconv.FormatFloat(float64(ms)/1000, 'f', -1, 64))
}

func readSnapshot(t *testing.T, s *Server, owner auth.UserID, query string) snapshotRead {
	t.Helper()
	rr := historyGet(t, s, charPath(owner, "/history")+query, owner)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/history%s = %d: %s", query, rr.Code, rr.Body.String())
	}
	return decode[snapshotRead](t, rr.Body.Bytes())
}

func wall(loc *time.Location, y int, mo time.Month, d, h, mi int) int64 {
	return time.Date(y, mo, d, h, mi, 0, 0, loc).UnixMilli()
}

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// flipPair is one bought-then-sold unit of item at a signed per-unit margin.
func flipPair(uuid string, item int64, name string, boughtAt, soldAt, buy, sell int64) []journal.OfferRecord {
	return []journal.OfferRecord{
		offerRecord(uuid+"-buy", true, buy, 1, "BOUGHT", i64(boughtAt), item, name),
		offerRecord(uuid, false, sell, 1, "SOLD", i64(soldAt), item, name),
	}
}

// checkChartAgrees asserts the invariants every chart must keep: contiguous
// buckets covering the selection, per-bucket profit summing to cumulative
// values, and a final value equal to the full summary.
func checkChartAgrees(t *testing.T, label string, got snapshotRead) {
	t.Helper()
	var running int64
	for i, b := range got.Buckets {
		if b.StartMs >= b.EndMs {
			t.Errorf("%s bucket %d is empty: %d..%d", label, i, b.StartMs, b.EndMs)
		}
		if i > 0 && got.Buckets[i-1].EndMs != b.StartMs {
			t.Errorf("%s bucket %d starts at %d, previous ended at %d", label, i, b.StartMs, got.Buckets[i-1].EndMs)
		}
		running += b.Profit
		if b.CumulativeProfit != running {
			t.Errorf("%s bucket %d cumulative = %d, want %d", label, i, b.CumulativeProfit, running)
		}
	}
	if len(got.Buckets) == 0 {
		if got.Summary.FlipCount != 0 {
			t.Errorf("%s has %d Flips and no buckets", label, got.Summary.FlipCount)
		}
		return
	}
	if got.Buckets[len(got.Buckets)-1].EndMs != got.EndMs || running != got.Summary.Profit {
		t.Errorf("%s chart ends at %d with %d, want %d with summary %d", label, got.Buckets[len(got.Buckets)-1].EndMs, running, got.EndMs, got.Summary.Profit)
	}
	if got.StartMs != nil && got.Buckets[0].StartMs != *got.StartMs {
		t.Errorf("%s chart starts at %d, want %d", label, got.Buckets[0].StartMs, *got.StartMs)
	}
}

func TestHistorySnapshotRangesResolveInTheAccountZoneAtReadTime(t *testing.T) {
	s := newTestServer(t, nil, nil)
	auckland := zone(t, "Pacific/Auckland")
	seedDisplayZone(t, s, testOwnerID, "Pacific/Auckland")
	now := wall(auckland, 2026, 10, 14, 10, 0)
	var offers []journal.OfferRecord
	for name, at := range map[string]int64{
		"at-24h-start":   now - 24*3600*1000,
		"before-24h":     now - 24*3600*1000 - 1,
		"at-7d-start":    wall(auckland, 2026, 10, 8, 0, 0),
		"before-7d":      wall(auckland, 2026, 10, 8, 0, 0) - 1,
		"at-30d-start":   wall(auckland, 2026, 9, 15, 0, 0),
		"custom-first":   wall(auckland, 2026, 9, 1, 0, 0),
		"custom-dst-day": wall(auckland, 2026, 9, 27, 23, 30),
		"custom-after":   wall(auckland, 2026, 10, 1, 0, 0),
		"years-ago":      wall(auckland, 2014, 2, 1, 12, 0),
	} {
		offers = append(offers, flipPair(name, 1, "Fire rune", wall(auckland, 2013, 1, 1, 0, 0), at, 10, 20)...)
	}
	seedOffers(t, s, offers...)
	freezeNow(t, now)

	sells := func(got snapshotRead) map[string]bool {
		out := map[string]bool{}
		for _, f := range got.Flips {
			out[f.SellUUID] = true
		}
		return out
	}
	for _, tc := range []struct {
		query      string
		start, end int64
		interval   string
		in, out    []string
	}{
		{"?range=24h", now - 24*3600*1000, now, "hour", []string{"at-24h-start"}, []string{"before-24h"}},
		{"", wall(auckland, 2026, 10, 8, 0, 0), wall(auckland, 2026, 10, 15, 0, 0), "calendar_day", []string{"at-7d-start", "at-24h-start"}, []string{"before-7d"}},
		{"?range=7d", wall(auckland, 2026, 10, 8, 0, 0), wall(auckland, 2026, 10, 15, 0, 0), "calendar_day", []string{"at-7d-start"}, []string{"before-7d"}},
		{"?range=30d", wall(auckland, 2026, 9, 15, 0, 0), wall(auckland, 2026, 10, 15, 0, 0), "calendar_day", []string{"at-30d-start", "custom-dst-day"}, []string{"custom-first"}},
		// Inclusive dates across the 23-hour 2026-09-27 spring-forward day.
		{"?range=custom&start_date=2026-09-01&end_date=2026-09-30", wall(auckland, 2026, 9, 1, 0, 0), wall(auckland, 2026, 10, 1, 0, 0), "calendar_day", []string{"custom-first", "custom-dst-day", "at-30d-start"}, []string{"custom-after"}},
	} {
		got := readSnapshot(t, s, testOwnerID, tc.query)
		if got.StartMs == nil || *got.StartMs != tc.start || got.EndMs != tc.end || got.Timezone != "Pacific/Auckland" || got.BucketInterval != tc.interval || got.GeneratedAtMs != now {
			t.Errorf("%q applied %v..%d %s %s at %d, want %d..%d %s", tc.query, got.StartMs, got.EndMs, got.Timezone, got.BucketInterval, got.GeneratedAtMs, tc.start, tc.end, tc.interval)
		}
		has := sells(got)
		for _, uuid := range tc.in {
			if !has[uuid] {
				t.Errorf("%q omits %s", tc.query, uuid)
			}
		}
		for _, uuid := range tc.out {
			if has[uuid] {
				t.Errorf("%q includes %s", tc.query, uuid)
			}
		}
		checkChartAgrees(t, tc.query, got)
	}
	if got := readSnapshot(t, s, testOwnerID, "?range=24h"); len(got.Buckets) != 24 {
		t.Errorf("trailing 24 hours on the hour has %d hourly buckets, want 24", len(got.Buckets))
	}
	if got := readSnapshot(t, s, testOwnerID, "?range=custom&start_date=2026-09-27&end_date=2026-09-27"); len(got.Buckets) != 1 || got.EndMs-*got.StartMs != 23*3600*1000 {
		t.Errorf("spring-forward day = %d buckets over %d ms, want one 23-hour bucket", len(got.Buckets), got.EndMs-*got.StartMs)
	}

	all := readSnapshot(t, s, testOwnerID, "?range=all")
	if all.StartMs != nil || all.EndMs != now || all.Summary.FlipCount != 9 {
		t.Errorf("all = %v..%d with %d Flips, want no lower bound, end at read time, 9 Flips", all.StartMs, all.EndMs, all.Summary.FlipCount)
	}
	checkChartAgrees(t, "all", all)

	// The relative presets move with the Account's calendar, not a cache.
	freezeNow(t, wall(auckland, 2026, 10, 15, 0, 0)-1)
	if got := readSnapshot(t, s, testOwnerID, "?range=7d"); *got.StartMs != wall(auckland, 2026, 10, 8, 0, 0) {
		t.Errorf("one millisecond before local midnight starts at %d", *got.StartMs)
	}
	freezeNow(t, wall(auckland, 2026, 10, 15, 0, 0))
	if got := readSnapshot(t, s, testOwnerID, "?range=7d"); *got.StartMs != wall(auckland, 2026, 10, 9, 0, 0) || got.EndMs != wall(auckland, 2026, 10, 16, 0, 0) {
		t.Errorf("after local midnight the seven days are %d..%d", *got.StartMs, got.EndMs)
	}
}

func TestHistorySnapshotCustomDatesFollowSkippedMidnight(t *testing.T) {
	s := newTestServer(t, nil, nil)
	saoPaulo := zone(t, "America/Sao_Paulo")
	seedDisplayZone(t, s, testOwnerID, "America/Sao_Paulo")
	freezeNow(t, wall(saoPaulo, 2018, 11, 10, 12, 0))
	// 2018-11-04 began at 01:00 in Sao Paulo; there was no local midnight.
	got := readSnapshot(t, s, testOwnerID, "?range=custom&start_date=2018-11-04&end_date=2018-11-04")
	if want := time.Date(2018, 11, 4, 3, 0, 0, 0, time.UTC).UnixMilli(); *got.StartMs != want || got.EndMs != time.Date(2018, 11, 5, 2, 0, 0, 0, time.UTC).UnixMilli() {
		t.Errorf("skipped-midnight day = %d..%d, want %d..", *got.StartMs, got.EndMs, want)
	}
}

func TestHistorySnapshotFiltersOwnedItemsAfterMatching(t *testing.T) {
	s := newTestServer(t, nil, nil)
	loc := zone(t, "America/New_York")
	seedDisplayZone(t, s, testOwnerID, "America/New_York")
	seedDisplayZone(t, s, secondOwnerID, "America/New_York")
	now := wall(loc, 2026, 10, 14, 12, 0)
	seedOffers(t, s,
		// Bought weeks before the selected range; its cost still prices the sell.
		offerRecord("fire-buy", true, 100, 10, "BOUGHT", i64(now-40*86400000), 554, "Fire rune"),
		offerRecord("fire-sell", false, 90, 10, "SOLD", i64(now-2*86400000), 554, "Fire rune"),
		offerRecord("nature-buy", true, 200, 1, "BOUGHT", i64(now-3*86400000), 561, "Nature rune"),
		offerRecord("nature-sell", false, 300, 1, "SOLD", i64(now-86400000), 561, "Nature rune"),
		offerRecord("nature-spare", true, 200, 1, "BOUGHT", i64(now-3600000), 561, "Nature rune"),
		offerRecord("lobster-buy", true, 100, 1, "BOUGHT", i64(now-90*86400000), 9999, "Lobster"),
		offerRecord("lobster-sell", false, 120, 1, "SOLD", i64(now-80*86400000), 9999, "Lobster"),
	)
	seedOffersFor(t, s, secondOwnerID,
		offerRecord("shark-buy", true, 100, 1, "BOUGHT", i64(now-3*86400000), 385, "Shark"),
		offerRecord("shark-sell", false, 900, 1, "SOLD", i64(now-86400000), 385, "Shark"),
	)
	freezeNow(t, now)

	full := readSnapshot(t, s, testOwnerID, "")
	if len(full.Items) != 3 || full.Items[0].ItemName != "Fire rune" || full.Items[1].ItemName != "Lobster" || full.Items[2].ItemName != "Nature rune" {
		t.Fatalf("owned historical items = %+v, want all three by name", full.Items)
	}
	for _, tc := range []struct {
		query  string
		sells  []string
		profit int64
	}{
		{"?query=fIRE", []string{"fire-sell"}, 900 - 10 - 1000},
		{"?query=%20rune%20", []string{"nature-sell", "fire-sell"}, (300 - 6 - 200) + (900 - 10 - 1000)},
		{"?item_id=561", []string{"nature-sell"}, 94},
		{"?item_id=561&query=fire", nil, 0},
		{"?item_id=385", nil, 0},
		{"?query=lobster", nil, 0},
		{"?range=all&query=lobster", []string{"lobster-sell"}, 18},
	} {
		got := readSnapshot(t, s, testOwnerID, tc.query)
		var sells []string
		for _, f := range got.Flips {
			sells = append(sells, f.SellUUID)
		}
		if strings.Join(sells, ",") != strings.Join(tc.sells, ",") || got.Summary.Profit != tc.profit || got.Summary.FlipCount != len(tc.sells) {
			t.Errorf("%q = %v profit %d, want %v profit %d", tc.query, sells, got.Summary.Profit, tc.sells, tc.profit)
		}
		if len(got.Items) != 3 {
			t.Errorf("%q narrowed the owned item list to %+v", tc.query, got.Items)
		}
		checkChartAgrees(t, tc.query, got)
	}
	fire := readSnapshot(t, s, testOwnerID, "?item_id=554")
	if fire.Flips[0].BuyCost != 1000 || fire.Filters.ItemID == nil || *fire.Filters.ItemID != 554 {
		t.Errorf("Fire rune Flip = %+v filters %+v, want the earlier buy's exact 1000 cost", fire.Flips, fire.Filters)
	}
	nature := readSnapshot(t, s, testOwnerID, "?query=nature")
	if nature.Completeness.UnmatchedBuyCount != 1 || nature.Filters.Query == nil || *nature.Filters.Query != "nature" {
		t.Errorf("Nature evidence = %+v filters %+v, want the spare buy only", nature.Completeness, nature.Filters)
	}
	if got := readSnapshot(t, s, testOwnerID, "?query=fire"); got.Completeness.UnmatchedBuyCount != 0 {
		t.Errorf("Fire evidence counts another item's unmatched buy: %+v", got.Completeness)
	}

	other := readSnapshot(t, s, secondOwnerID, "?query=rune")
	if len(other.Items) != 1 || other.Items[0].ItemName != "Shark" || other.Summary.FlipCount != 0 {
		t.Errorf("second Account sees %+v and %d Flips, want only its own Shark", other.Items, other.Summary.FlipCount)
	}
	if got := readSnapshot(t, s, secondOwnerID, "?item_id=554"); got.Summary.FlipCount != 0 {
		t.Errorf("second Account selected another Portfolio's item: %+v", got.Flips)
	}
}

func TestHistorySnapshotAllTimeChartStaysBounded(t *testing.T) {
	s := newTestServer(t, nil, nil)
	loc := zone(t, "Europe/London")
	seedDisplayZone(t, s, testOwnerID, "Europe/London")
	now := wall(loc, 2026, 10, 14, 12, 0)
	var offers []journal.OfferRecord
	var want int64
	for i := 0; i < 160; i++ {
		at := wall(loc, 2013, 3, 1, 12, 0) + int64(i)*25*86400000
		margin := int64(30)
		if i%4 == 0 {
			margin = -50
		}
		offers = append(offers, flipPair("long-"+strconv.Itoa(i), 2, "Cannonball", at-1000, at, 100, 100+margin)...)
	}
	seedOffers(t, s, offers...)
	freezeNow(t, now)
	all := readSnapshot(t, s, testOwnerID, "?range=all")
	for _, f := range all.Flips {
		want += f.Profit
	}
	if all.BucketInterval != "calendar_year" || len(all.Buckets) > 14 || all.Summary.FlipCount != 160 {
		t.Errorf("thirteen years = %s with %d buckets and %d Flips", all.BucketInterval, len(all.Buckets), all.Summary.FlipCount)
	}
	if first := time.UnixMilli(all.Buckets[0].StartMs).In(loc); first.Format(time.DateTime) != "2013-01-01 00:00:00" {
		t.Errorf("first all-time bucket starts %s, want the local start of its year", first)
	}
	checkChartAgrees(t, "all", all)

	for _, tc := range []struct{ query, interval string }{
		{"?range=custom&start_date=2025-10-14&end_date=2026-10-13", "calendar_week"},
		{"?range=custom&start_date=2026-07-14&end_date=2026-10-13", "calendar_day"},
		{"?range=custom&start_date=2026-07-13&end_date=2026-10-13", "calendar_week"},
	} {
		got := readSnapshot(t, s, testOwnerID, tc.query)
		if got.BucketInterval != tc.interval {
			t.Errorf("%q interval = %s, want %s", tc.query, got.BucketInterval, tc.interval)
		}
		checkChartAgrees(t, tc.query, got)
	}
}

func TestHistorySnapshotGrammar(t *testing.T) {
	s := newTestServer(t, nil, nil)
	seedDisplayZone(t, s, testOwnerID, "UTC")
	freezeNow(t, time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC).UnixMilli())
	for _, query := range []string{
		"", "range=24h", "range=7d", "range=30d", "range=all",
		"range=custom&start_date=2026-10-14&end_date=2026-10-14",
		"range=custom&start_date=2025-10-13&end_date=2026-10-13",
		"range=custom&start_date=2026-12-01&end_date=2026-12-31",
		"item_id=1", "item_id=2147483647", "query=fire", "query=%20Fire%20", "item_id=2&query=a",
		"query=" + strings.Repeat("é", 100),
	} {
		if rr := historyGet(t, s, charPath(testOwnerID, "/history?")+query, testOwnerID); rr.Code != http.StatusOK {
			t.Errorf("GET ?%s = %d: %s", query, rr.Code, rr.Body.String())
		}
	}
	for _, query := range []string{
		"range=", "range=1d", "range=ALL", "range=7d&range=7d",
		"range=custom", "range=custom&start_date=2026-10-01", "range=custom&end_date=2026-10-01",
		"start_date=2026-10-01&end_date=2026-10-02", "range=7d&start_date=2026-10-01&end_date=2026-10-02",
		"range=custom&start_date=2026-10-02&end_date=2026-10-01",
		"range=custom&start_date=2025-10-12&end_date=2026-10-13",
		"range=custom&start_date=2026-2-01&end_date=2026-10-01",
		"range=custom&start_date=2026-02-30&end_date=2026-03-01",
		"range=custom&start_date=1969-12-31&end_date=1970-01-01",
		"range=custom&start_date=2026-10-01T00:00&end_date=2026-10-02",
		"start_ms=0&end_ms=1",
		"item_id=0", "item_id=-1", "item_id=01", "item_id=1.0", "item_id=2147483648", "item_id=", "item_id=1&item_id=2",
		"query=", "query=%20%20", "query=" + strings.Repeat("a", 101), "query=%FF",
		"sort=profit", "direction=asc", "owner=other", "user_id=" + string(secondOwnerID), "%zz",
	} {
		rr := historyGet(t, s, charPath(testOwnerID, "/history?")+query, testOwnerID)
		if rr.Code != http.StatusUnprocessableEntity || decode[errorBody](t, rr.Body.Bytes()).Code != "invalid_fields" {
			t.Errorf("GET ?%s = %d: %s, want 422 invalid_fields", query, rr.Code, rr.Body.String())
		}
	}
}

func TestHistorySnapshotCursorsBindSelectionAndReadTime(t *testing.T) {
	s := newTestServer(t, nil, nil)
	seedDisplayZone(t, s, testOwnerID, "UTC")
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC).UnixMilli()
	var offers []journal.OfferRecord
	for i := 0; i < 25; i++ {
		offers = append(offers, flipPair("hour-"+strconv.Itoa(i), 7, "Coal", now-30*3600*1000, now-1800*1000-int64(i)*55*60*1000, 100, 110)...)
	}
	seedOffers(t, s, offers...)
	freezeNow(t, now)
	first := readSnapshot(t, s, testOwnerID, "?range=24h&query=coal")
	if first.NextCursor == nil || len(first.Flips) != historyPageSize || first.Summary.FlipCount != 25 {
		t.Fatalf("first page = %d of %d, cursor %v", len(first.Flips), first.Summary.FlipCount, first.NextCursor)
	}
	cursor := "&cursor=" + url.QueryEscape(*first.NextCursor)

	// Hours later the same cursor still reads the first page's 24 hours.
	freezeNow(t, now+3*3600*1000)
	second := readSnapshot(t, s, testOwnerID, "?range=24h&query=coal"+cursor)
	if second.SnapshotID != first.SnapshotID || *second.StartMs != *first.StartMs || second.EndMs != now || second.GeneratedAtMs != now || len(second.Flips) != 5 || second.NextCursor != nil {
		t.Errorf("second page = %v..%d at %d with %d rows, want the first page's snapshot", second.StartMs, second.EndMs, second.GeneratedAtMs, len(second.Flips))
	}
	if second.Summary != first.Summary || len(second.Buckets) != len(first.Buckets) {
		t.Errorf("second page summary/chart changed: %+v vs %+v", second.Summary, first.Summary)
	}
	if fresh := readSnapshot(t, s, testOwnerID, "?range=24h&query=coal"); fresh.SnapshotID == first.SnapshotID || fresh.EndMs != now+3*3600*1000 || fresh.Summary.FlipCount != 23 {
		t.Errorf("refresh kept the old 24 hours: %d Flips ending %d", fresh.Summary.FlipCount, fresh.EndMs)
	}

	for _, changed := range []string{"?range=24h&query=coa", "?range=24h", "?range=7d&query=coal", "?range=24h&query=coal&item_id=7"} {
		rr := historyGet(t, s, charPath(testOwnerID, "/history")+changed+cursor, testOwnerID)
		if rr.Code != http.StatusConflict || decode[errorBody](t, rr.Body.Bytes()).Code != "snapshot_invalidated" {
			t.Errorf("cursor under changed selection %q = %d: %s", changed, rr.Code, rr.Body.String())
		}
	}
	seedDisplayZone(t, s, testOwnerID, "Asia/Tokyo")
	if rr := historyGet(t, s, charPath(testOwnerID, "/history?range=24h&query=coal")+cursor, testOwnerID); rr.Code != http.StatusConflict {
		t.Errorf("cursor after a timezone change = %d, want 409", rr.Code)
	}
	seedDisplayZone(t, s, testOwnerID, "UTC")
	seedOffers(t, s, flipPair("late", 7, "Coal", now-7200*1000, now-60*1000, 100, 90)...)
	if rr := historyGet(t, s, charPath(testOwnerID, "/history?range=24h&query=coal")+cursor, testOwnerID); rr.Code != http.StatusConflict {
		t.Errorf("cursor after an upload = %d, want 409", rr.Code)
	}

	future := s.makeHistoryCursor(characterOf(testOwnerID), first.SnapshotID, "completed_at", "desc", historyPageSize, now+4*3600*1000)
	if rr := historyGet(t, s, charPath(testOwnerID, "/history?range=24h&query=coal&cursor=")+url.QueryEscape(*future), testOwnerID); rr.Code != http.StatusConflict {
		t.Errorf("cursor read after the clock = %d, want 409", rr.Code)
	}
}
