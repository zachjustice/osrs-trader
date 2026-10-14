package e2e

// Issue #279: GET /api/history's date and item selection through the
// compiled `flip web` binary over real HTTPS. The server process runs in
// America/New_York while Accounts save other zones, so every bound below
// proves the Account's calendar wins. A mutable FLIP_NOW crosses local
// midnight to show the relative presets resolve again on refresh while an
// open cursor keeps its first page's read instant.

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

func startHistoryFilterWeb(t *testing.T, w *harness.Workdir, now int64) (*harness.WebProcess, *harness.MutableClock) {
	t.Helper()
	clock := harness.NewMutableClock(t, w, float64(now)/1000)
	return w.StartWeb(t, map[string]string{"TZ": "America/New_York", "FLIP_NOW": clock.EnvValue()}), clock
}

func setDisplayZone(t *testing.T, w *harness.Workdir, owner, zone string) {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`UPDATE user_preferences SET display_json = json_set(display_json, '$.timezone', ?) WHERE user_id = ?`, zone, owner); err != nil {
		t.Fatal(err)
	}
}

func historySells(body map[string]any) []string {
	var out []string
	for _, row := range body["flips"].([]any) {
		out = append(out, row.(map[string]any)["sell_uuid"].(string))
	}
	return out
}

func historyItemNames(body map[string]any) []string {
	var out []string
	for _, row := range body["items"].([]any) {
		out = append(out, row.(map[string]any)["item_name"].(string))
	}
	return out
}

func summaryOf(body map[string]any) map[string]any { return body["summary"].(map[string]any) }

// assertChartAgrees checks contiguous buckets that cover the selection and
// end at the full summary profit.
func assertChartAgrees(t *testing.T, label string, body map[string]any) {
	t.Helper()
	buckets := body["buckets"].([]any)
	var running float64
	for i, raw := range buckets {
		b := raw.(map[string]any)
		if i > 0 && buckets[i-1].(map[string]any)["end_ms"] != b["start_ms"] {
			t.Errorf("%s bucket %d is not contiguous", label, i)
		}
		running += b["profit"].(float64)
		if b["cumulative_profit"] != running {
			t.Errorf("%s bucket %d cumulative = %v, want %v", label, i, b["cumulative_profit"], running)
		}
	}
	if len(buckets) == 0 {
		return
	}
	last := buckets[len(buckets)-1].(map[string]any)
	if last["end_ms"] != body["end_ms"] || running != summaryOf(body)["profit"] {
		t.Errorf("%s chart ends %v at %v, want %v at %v", label, last["end_ms"], running, body["end_ms"], summaryOf(body)["profit"])
	}
	if body["start_ms"] != nil && buckets[0].(map[string]any)["start_ms"] != body["start_ms"] {
		t.Errorf("%s chart starts at %v, want %v", label, buckets[0].(map[string]any)["start_ms"], body["start_ms"])
	}
}

func TestWebHistoryDateRangesFollowTheAccountCalendar(t *testing.T) {
	t.Parallel()
	w := seedHistoryWorkdir(t)
	proc, _ := startHistoryFilterWeb(t, w, historyNow)
	a := historyLogin(t, proc, historyEmailA)

	// Trailing 24 hours: law-sell sits exactly at the inclusive start.
	day := historyOK(t, a, proc.BaseURL, "/api/history?range=24h")
	if day["start_ms"] != num(historyNow-24*3600*1000) || day["end_ms"] != num(historyNow) || day["bucket_interval"] != "hour" || len(day["buckets"].([]any)) != 24 {
		t.Errorf("24h = %v..%v %v with %d buckets", day["start_ms"], day["end_ms"], day["bucket_interval"], len(day["buckets"].([]any)))
	}
	if sells := historySells(day); len(sells) != 1 || sells[0] != "law-sell" {
		t.Errorf("24h Flips = %v, want law-sell at the start bound", sells)
	}
	assertChartAgrees(t, "24h", day)

	// The 23-hour spring-forward date, inclusive: sell-1 at 23:30 keeps
	// buy-1's exact cost from two days before the selection.
	spring := historyOK(t, a, proc.BaseURL, "/api/history?range=custom&start_date=2026-03-08&end_date=2026-03-08")
	if spring["start_ms"] != num(ny(2026, 3, 8, 0, 0, 0, 0)) || spring["end_ms"] != num(ny(2026, 3, 9, 0, 0, 0, 0)) || ny(2026, 3, 9, 0, 0, 0, 0)-ny(2026, 3, 8, 0, 0, 0, 0) != 23*3600*1000 {
		t.Errorf("spring-forward day = %v..%v", spring["start_ms"], spring["end_ms"])
	}
	if s := summaryOf(spring); s["profit"] != num(1990) || s["buy_cost"] != num(950) || s["flip_count"] != num(1) {
		t.Errorf("spring-forward summary = %v, want sell-1 with buy-1's 950 cost", s)
	}
	assertChartAgrees(t, "spring", spring)
	// sell-2 at exactly local midnight belongs to 2026-03-10, not the 9th.
	if sells := historySells(historyOK(t, a, proc.BaseURL, "/api/history?range=custom&start_date=2026-03-09&end_date=2026-03-09")); len(sells) != 0 {
		t.Errorf("2026-03-09 Flips = %v, want none", sells)
	}

	all := historyOK(t, a, proc.BaseURL, "/api/history?range=all")
	if all["start_ms"] != nil || all["end_ms"] != num(historyNow) || summaryOf(all)["profit"] != num(2322) || summaryOf(all)["flip_count"] != num(3) {
		t.Errorf("all = %v..%v %v", all["start_ms"], all["end_ms"], summaryOf(all))
	}
	assertChartAgrees(t, "all", all)

	for _, bad := range []string{
		"range=custom&start_date=2026-03-10&end_date=2026-03-09",
		"range=custom&start_date=2025-03-10&end_date=2026-03-11",
		"range=custom&start_date=2026-03-10",
		"range=7d&start_date=2026-03-10&end_date=2026-03-10",
		"range=custom&start_date=2026-02-29&end_date=2026-03-01",
		"range=week",
		"start_ms=0&end_ms=1",
		"sort=profit&direction=asc",
	} {
		historyRefused(t, a, proc.BaseURL, "/api/history?"+bad, http.StatusUnprocessableEntity, "invalid_fields")
	}

	// UTC+14 against a New York server: noon in New York is already 06:00
	// on the 13th, so seven local dates start on the 7th at local midnight.
	setDisplayZone(t, w, historyUserA, "Pacific/Kiritimati")
	kiritimati := historyOK(t, a, proc.BaseURL, "/api/history?range=7d")
	if kiritimati["timezone"] != "Pacific/Kiritimati" || kiritimati["start_ms"] != num(time.Date(2026, 3, 6, 10, 0, 0, 0, time.UTC).UnixMilli()) || kiritimati["end_ms"] != num(time.Date(2026, 3, 13, 10, 0, 0, 0, time.UTC).UnixMilli()) {
		t.Errorf("Account zone ignored: %v %v..%v", kiritimati["timezone"], kiritimati["start_ms"], kiritimati["end_ms"])
	}
}

func TestWebHistoryPresetsRollOverWhileCursorsKeepTheirRead(t *testing.T) {
	t.Parallel()
	w := seedHistoryWorkdir(t)
	beforeMidnight := ny(2026, 3, 12, 23, 59, 59, 999)
	var rows []harness.GEOffer
	for i := range 23 {
		buy, sold := ny(2026, 3, 5, 9, 0, 0, 0), ny(2026, 3, 6, 10, i, 0, 0)
		rows = append(rows,
			harness.GEOffer{Owner: historyUserC, UUID: "c-buy-" + strconv.Itoa(i), ItemID: 9, ItemName: "Coal", IsBuy: true, Price: 100, QtyFilled: 1, QtyTotal: 1, State: "BOUGHT", CompletedAtMs: &buy, ImportedAtMs: 1_700_000_100_000},
			harness.GEOffer{Owner: historyUserC, UUID: "c-sell-" + strconv.Itoa(i), ItemID: 9, ItemName: "Coal", Price: 120, QtyFilled: 1, QtyTotal: 1, State: "SOLD", CompletedAtMs: &sold, ImportedAtMs: 1_700_000_100_000},
		)
	}
	w.SeedOffers(t, rows)
	proc, clock := startHistoryFilterWeb(t, w, beforeMidnight)
	c := historyLogin(t, proc, historyEmailC)

	first := historyOK(t, c, proc.BaseURL, "/api/history?range=7d&query=coal")
	if first["start_ms"] != num(ny(2026, 3, 6, 0, 0, 0, 0)) || summaryOf(first)["flip_count"] != num(23) {
		t.Fatalf("before midnight = %v with %v", first["start_ms"], summaryOf(first))
	}
	cursor, _ := first["next_cursor"].(string)
	clock.Set(t, float64(ny(2026, 3, 13, 0, 0, 0, 0))/1000)

	// The open sequence finishes on the first page's seven days.
	second := historyOK(t, c, proc.BaseURL, "/api/history?range=7d&query=coal&cursor="+url.QueryEscape(cursor))
	if second["snapshot_id"] != first["snapshot_id"] || second["start_ms"] != first["start_ms"] || len(second["flips"].([]any)) != 3 {
		t.Errorf("cursor page after midnight = %v..%v with %d rows", second["start_ms"], second["end_ms"], len(second["flips"].([]any)))
	}
	historyRefused(t, c, proc.BaseURL, "/api/history?range=7d&query=coa&cursor="+url.QueryEscape(cursor), http.StatusConflict, "snapshot_invalidated")

	// Refresh resolves the preset again: the 6th has left the seven days.
	rolled := historyOK(t, c, proc.BaseURL, "/api/history?range=7d&query=coal")
	if rolled["start_ms"] != num(ny(2026, 3, 7, 0, 0, 0, 0)) || summaryOf(rolled)["flip_count"] != num(0) || len(historyItemNames(rolled)) != 1 {
		t.Errorf("after midnight = %v with %v and items %v", rolled["start_ms"], summaryOf(rolled), historyItemNames(rolled))
	}
}

func TestWebHistorySearchesOnlyOwnedItems(t *testing.T) {
	t.Parallel()
	w := seedHistoryWorkdir(t)
	proc, _ := startHistoryFilterWeb(t, w, historyNow)
	a, b := historyLogin(t, proc, historyEmailA), historyLogin(t, proc, historyEmailB)

	// A's Death rune sale never matched, so it is not a historical Flip item.
	aRunes := historyOK(t, a, proc.BaseURL, "/api/history?range=all&query=RUNE")
	if names := historyItemNames(aRunes); len(names) != 3 || names[0] != "Fire rune" || names[1] != "Law rune" || names[2] != "Nature rune" {
		t.Errorf("A items = %v", names)
	}
	if summaryOf(aRunes)["flip_count"] != num(3) {
		t.Errorf("A partial search = %v", summaryOf(aRunes))
	}
	nature := historyOK(t, a, proc.BaseURL, "/api/history?range=all&item_id=2")
	if sells := historySells(nature); len(sells) != 1 || sells[0] != "sell-2" || summaryOf(nature)["profit"] != num(275) {
		t.Errorf("A Nature rune by identity = %v %v", sells, summaryOf(nature))
	}
	assertChartAgrees(t, "nature", nature)

	bItems := historyOK(t, b, proc.BaseURL, "/api/history?range=all&query=law")
	if names := historyItemNames(bItems); len(names) != 2 || names[0] != "Death rune" || names[1] != "Fire rune" || summaryOf(bItems)["flip_count"] != num(0) {
		t.Errorf("B items %v with %v; A's Law rune leaked", names, summaryOf(bItems))
	}
	if got := historyOK(t, b, proc.BaseURL, "/api/history?range=all&item_id=3"); summaryOf(got)["flip_count"] != num(0) {
		t.Errorf("B selected A's item: %v", historySells(got))
	}
	if got := historyOK(t, b, proc.BaseURL, "/api/history?range=all&item_id=1"); summaryOf(got)["profit"] != num(780) {
		t.Errorf("B's own Fire rune = %v, want 780 from B's prices", summaryOf(got))
	}
}

func TestWebHistoryAllTimeChartStaysBoundedAcrossPages(t *testing.T) {
	t.Parallel()
	w := seedHistoryWorkdir(t)
	var rows []harness.GEOffer
	for i := range 90 {
		buy, sold := ny(2018, 1, 1, 9, 0, 0, 0)+int64(i)*30*86400000, ny(2018, 1, 2, 9, 0, 0, 0)+int64(i)*30*86400000
		price := int64(260)
		if i%3 == 0 {
			price = 150
		}
		rows = append(rows,
			harness.GEOffer{Owner: historyUserC, UUID: "long-buy-" + strconv.Itoa(i), ItemID: 2, ItemName: "Cannonball", IsBuy: true, Price: 200, QtyFilled: 1, QtyTotal: 1, State: "BOUGHT", CompletedAtMs: &buy, ImportedAtMs: 1_700_000_100_000},
			harness.GEOffer{Owner: historyUserC, UUID: "long-sell-" + strconv.Itoa(i), ItemID: 2, ItemName: "Cannonball", Price: price, QtyFilled: 1, QtyTotal: 1, State: "SOLD", CompletedAtMs: &sold, ImportedAtMs: 1_700_000_100_000},
		)
	}
	w.SeedOffers(t, rows)
	proc, _ := startHistoryFilterWeb(t, w, historyNow)
	c := historyLogin(t, proc, historyEmailC)

	first := historyOK(t, c, proc.BaseURL, "/api/history?range=all")
	if first["bucket_interval"] != "calendar_month" || len(first["buckets"].([]any)) > 121 {
		t.Errorf("eight years = %v with %d buckets", first["bucket_interval"], len(first["buckets"].([]any)))
	}
	assertChartAgrees(t, "all", first)
	page, total, count := first, 0.0, 0
	for {
		for _, row := range page["flips"].([]any) {
			total += row.(map[string]any)["profit"].(float64)
			count++
		}
		next, ok := page["next_cursor"].(string)
		if !ok {
			break
		}
		page = historyOK(t, c, proc.BaseURL, "/api/history?range=all&cursor="+url.QueryEscape(next))
		if page["snapshot_id"] != first["snapshot_id"] {
			t.Fatalf("page left the snapshot")
		}
	}
	// Sixty 55 gp gains and thirty 53 gp losses after tax.
	if count != 90 || total != summaryOf(first)["profit"] || total != 60*55-30*53 {
		t.Errorf("table holds %d Flips worth %v, summary %v", count, total, summaryOf(first))
	}
}
