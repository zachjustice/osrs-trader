package web

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

var historySortNow = time.Date(2026, 3, 12, 12, 0, 0, 0, time.UTC)

type sortedHistoryLot struct {
	BuyUUID          string `json:"buy_uuid"`
	Qty              int64  `json:"qty"`
	BuyCost          int64  `json:"buy_cost"`
	Tax              int64  `json:"tax"`
	SellRevenueNet   int64  `json:"sell_revenue_net"`
	Profit           int64  `json:"profit"`
	BuyPostedAtMs    *int64 `json:"buy_posted_at_ms"`
	BuyCompletedAtMs *int64 `json:"buy_completed_at_ms"`
	StandingMs       *int64 `json:"standing_ms"`
}
type sortedHistoryFlip struct {
	SellUUID       string             `json:"sell_uuid"`
	ItemName       string             `json:"item_name"`
	CompletedAtMs  int64              `json:"completed_at_ms"`
	MatchedQty     int64              `json:"matched_qty"`
	SoldQty        int64              `json:"sold_qty"`
	UnmatchedQty   int64              `json:"unmatched_qty"`
	Profit         int64              `json:"profit"`
	BuyCost        int64              `json:"buy_cost"`
	Tax            int64              `json:"tax"`
	SellRevenueNet int64              `json:"sell_revenue_net"`
	Lots           []sortedHistoryLot `json:"lots"`
}
type sortedHistory struct {
	Sort         string              `json:"sort"`
	Direction    string              `json:"direction"`
	SnapshotID   string              `json:"snapshot_id"`
	Summary      historySummary      `json:"summary"`
	Completeness historyCompleteness `json:"completeness"`
	Buckets      []historyBucket     `json:"buckets"`
	Flips        []sortedHistoryFlip `json:"flips"`
	NextCursor   *string             `json:"next_cursor"`
}

func historySortServer(t *testing.T, owners ...auth.UserID) *Server {
	t.Helper()
	setNowMs(t, historySortNow.UnixMilli())
	s := newTestServer(t, nil, nil)
	for _, owner := range owners {
		seedCharacter(t, s.journalPath, owner)
		seedPreferences(t, s.journalPath, owner, 0, "[]", `{"theme":"dark","timezone":"UTC"}`)
	}
	return s
}

func historyAt(day, hour, minute int) *int64 {
	return i64(time.Date(2026, 3, day, hour, minute, 0, 0, time.UTC).UnixMilli())
}

// seedSortableHistory writes 25 completed sells whose names, quantities and
// profits repeat, so every sort meets ties and some ties straddle the first
// page boundary. Sells 04 and 05 complete together: newest first, they are
// the 20th and 21st rows. Lowercase "air rune" sorts first only when names
// compare without case.
func seedSortableHistory(t *testing.T, s *Server, owner auth.UserID) {
	t.Helper()
	names := []string{"air rune", "Bronze bar", "Coal"}
	records := []journal.OfferRecord{}
	for item, name := range names {
		records = append(records, offerRecord(fmt.Sprintf("buy-%d", item), true, 100, 200, "BOUGHT", historyAt(1, 9, 0), int64(item+1), name))
	}
	for i := range 25 {
		minute := i
		if i == 5 {
			minute = 4
		}
		item := i % 3
		records = append(records, offerRecord(fmt.Sprintf("sell-%02d", i), false, int64(90+10*(i%5)), int64(1+i%4), "SOLD", historyAt(11, 9, minute), int64(item+1), names[item]))
	}
	seedOffersFor(t, s, owner, records...)
}

func readSortedHistory(t *testing.T, s *Server, owner auth.UserID, query string) (int, sortedHistory, errorBody) {
	t.Helper()
	path := charPath(owner, "/history")
	if query != "" {
		path += "?" + query
	}
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, path, nil, owner))
	if rr.Code != http.StatusOK {
		return rr.Code, sortedHistory{}, decode[errorBody](t, rr.Body.Bytes())
	}
	return rr.Code, decode[sortedHistory](t, rr.Body.Bytes()), errorBody{}
}

func allSortedHistory(t *testing.T, s *Server, owner auth.UserID, view string) (sortedHistory, []sortedHistoryFlip, int) {
	t.Helper()
	status, first, failure := readSortedHistory(t, s, owner, view)
	if status != http.StatusOK {
		t.Fatalf("GET /api/history?%s = %d %+v", view, status, failure)
	}
	rows, pages := append([]sortedHistoryFlip{}, first.Flips...), 1
	for page := first; page.NextCursor != nil; pages++ {
		query := "cursor=" + url.QueryEscape(*page.NextCursor)
		if view != "" {
			query = view + "&" + query
		}
		status, page, failure = readSortedHistory(t, s, owner, query)
		if status != http.StatusOK {
			t.Fatalf("page %d of %q = %d %+v", pages+1, view, status, failure)
		}
		if page.SnapshotID != first.SnapshotID || page.Summary != first.Summary || !reflect.DeepEqual(page.Buckets, first.Buckets) {
			t.Fatalf("page %d of %q changed the selected set: %+v", pages+1, view, page)
		}
		rows = append(rows, page.Flips...)
	}
	return first, rows, pages
}

func TestHistorySortsTheWholeSelectedSetBeforePaging(t *testing.T) {
	s := historySortServer(t, testOwnerID)
	seedSortableHistory(t, s, testOwnerID)
	baseline, newest, pages := allSortedHistory(t, s, testOwnerID, "")
	if pages != 2 || len(newest) != 25 || baseline.Sort != "completed_at" || baseline.Direction != "desc" {
		t.Fatalf("default view = %s/%s with %d rows over %d pages", baseline.Sort, baseline.Direction, len(newest), pages)
	}
	if newest[19].SellUUID != "sell-04" || newest[20].SellUUID != "sell-05" {
		t.Fatalf("completion tie across the page boundary = %s, %s", newest[19].SellUUID, newest[20].SellUUID)
	}
	key := map[string]func(sortedHistoryFlip) int{
		"completed_at": func(f sortedHistoryFlip) int { return int(f.CompletedAtMs) },
		"matched_qty":  func(f sortedHistoryFlip) int { return int(f.MatchedQty) },
		"profit":       func(f sortedHistoryFlip) int { return int(f.Profit) },
	}
	for _, sort := range []string{"completed_at", "item_name", "matched_qty", "profit"} {
		for _, direction := range []string{"asc", "desc"} {
			view := "sort=" + sort + "&direction=" + direction
			got, rows, _ := allSortedHistory(t, s, testOwnerID, view)
			if got.Sort != sort || got.Direction != direction {
				t.Errorf("%s echoed %s/%s", view, got.Sort, got.Direction)
			}
			if got.SnapshotID != baseline.SnapshotID || got.Summary != baseline.Summary || got.Completeness != baseline.Completeness || !reflect.DeepEqual(got.Buckets, baseline.Buckets) {
				t.Errorf("%s changed totals, chart or count: %+v", view, got)
			}
			if len(rows) != len(newest) {
				t.Fatalf("%s returned %d rows, want %d", view, len(rows), len(newest))
			}
			seen := map[string]bool{}
			for i, row := range rows {
				if seen[row.SellUUID] {
					t.Fatalf("%s repeated %s across pages", view, row.SellUUID)
				}
				seen[row.SellUUID] = true
				if i == 0 {
					continue
				}
				prev := rows[i-1]
				var primary int
				if sort == "item_name" {
					primary = cmp.Compare(strings.ToLower(prev.ItemName), strings.ToLower(row.ItemName))
				} else {
					primary = cmp.Compare(key[sort](prev), key[sort](row))
				}
				if direction == "desc" {
					primary = -primary
				}
				tie := cmp.Or(cmp.Compare(row.CompletedAtMs, prev.CompletedAtMs), cmp.Compare(prev.SellUUID, row.SellUUID))
				if primary > 0 || (primary == 0 && tie >= 0) {
					t.Fatalf("%s rows %d/%d out of order: %+v then %+v", view, i-1, i, prev, row)
				}
			}
			if sort == "item_name" && direction == "asc" && rows[0].ItemName != "air rune" {
				t.Errorf("item names did not compare without case: first = %q", rows[0].ItemName)
			}
		}
	}
}

func TestHistoryItemNamesDifferingOnlyByCaseUseCompletionTieBreaker(t *testing.T) {
	s := historySortServer(t, testOwnerID)
	seedOffersFor(t, s, testOwnerID,
		offerRecord("older-buy", true, 100, 1, "BOUGHT", historyAt(1, 9, 0), 1, "Air Rune"),
		offerRecord("newer-buy", true, 100, 1, "BOUGHT", historyAt(1, 9, 0), 2, "air rune"),
		offerRecord("older-sell", false, 110, 1, "SOLD", historyAt(11, 9, 0), 1, "Air Rune"),
		offerRecord("newer-sell", false, 110, 1, "SOLD", historyAt(12, 9, 0), 2, "air rune"),
	)
	for _, direction := range []string{"asc", "desc"} {
		_, rows, _ := allSortedHistory(t, s, testOwnerID, "sort=item_name&direction="+direction)
		if len(rows) != 2 || rows[0].SellUUID != "newer-sell" || rows[1].SellUUID != "older-sell" {
			t.Errorf("case-insensitive %s ties = %+v, want newest completion first", direction, rows)
		}
	}
}

func TestHistorySortGrammarFollowsAuthentication(t *testing.T) {
	s := historySortServer(t, testOwnerID)
	for _, query := range []string{"?sort=bogus", "?direction=up&%zz"} {
		rr := httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, charPath(testOwnerID, "/history")+query, nil))
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("anonymous GET /api/history%s = %d, want 401", query, rr.Code)
		}
	}
	for _, query := range []string{
		"sort=profit", "direction=asc", "sort=Profit&direction=asc", "sort=profit&direction=up",
		"sort=profit&sort=profit&direction=asc", "sort=sell_uuid&direction=asc", "sort=&direction=",
		"sort=profit&direction=asc&owner=x", "start_ms=1&end_ms=2",
	} {
		status, _, failure := readSortedHistory(t, s, testOwnerID, query)
		if status != http.StatusUnprocessableEntity || failure.Code != "invalid_fields" {
			t.Errorf("GET /api/history?%s = %d %+v, want 422 invalid_fields", query, status, failure)
		}
	}
}

func TestHistoryCursorBindsAccountSnapshotAndSort(t *testing.T) {
	s := historySortServer(t, testOwnerID, secondOwnerID)
	seedSortableHistory(t, s, testOwnerID)
	seedSortableHistory(t, s, secondOwnerID)
	_, first, _ := readSortedHistory(t, s, testOwnerID, "sort=profit&direction=desc")
	if first.NextCursor == nil {
		t.Fatal("profit-sorted first page has no cursor")
	}
	cursor := "cursor=" + url.QueryEscape(*first.NextCursor)
	parts := strings.Split(*first.NextCursor, ".")
	if len(parts) != 2 {
		t.Fatalf("cursor has %d components, want payload and signature", len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	var issued historyCursor
	if err := json.Unmarshal(payload, &issued); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*historyCursor){
		"sort":      func(c *historyCursor) { c.Sort = "item_name" },
		"direction": func(c *historyCursor) { c.Direction = "asc" },
		"snapshot":  func(c *historyCursor) { c.Snapshot = strings.Repeat("0", len(c.Snapshot)) },
		"offset":    func(c *historyCursor) { c.Offset += historyPageSize },
	} {
		altered := issued
		change(&altered)
		b, err := json.Marshal(altered)
		if err != nil {
			t.Fatal(err)
		}
		token := base64.RawURLEncoding.EncodeToString(b) + "." + parts[1]
		status, _, failure := readSortedHistory(t, s, testOwnerID, "sort=profit&direction=desc&cursor="+url.QueryEscape(token))
		if status != http.StatusUnprocessableEntity || failure.Code != "invalid_fields" {
			t.Errorf("altered %s cursor = %d %+v, want 422 invalid_fields", name, status, failure)
		}
	}
	for _, view := range []string{"", "sort=profit&direction=asc&", "sort=item_name&direction=desc&"} {
		status, _, failure := readSortedHistory(t, s, testOwnerID, view+cursor)
		if status != http.StatusUnprocessableEntity || failure.Code != "cursor_mismatch" {
			t.Errorf("profit-desc cursor with %q = %d %+v, want 422 cursor_mismatch", view, status, failure)
		}
	}
	// Another Account holding identical rows still has its own snapshot.
	if status, _, failure := readSortedHistory(t, s, secondOwnerID, "sort=profit&direction=desc&"+cursor); status != http.StatusConflict || failure.Code != "snapshot_invalidated" {
		t.Errorf("foreign cursor = %d %+v, want 409 snapshot_invalidated", status, failure)
	}
	if status, page, _ := readSortedHistory(t, s, testOwnerID, "sort=profit&direction=desc&"+cursor); status != http.StatusOK || len(page.Flips) != 5 {
		t.Fatalf("owner's matching cursor = %d with %d rows", status, len(page.Flips))
	}
	seedOffersFor(t, s, testOwnerID, offerRecord("late-sell", false, 500, 1, "SOLD", historyAt(12, 11, 0), 1, "air rune"))
	if status, _, failure := readSortedHistory(t, s, testOwnerID, "sort=profit&direction=desc&"+cursor); status != http.StatusConflict || failure.Code != "snapshot_invalidated" {
		t.Errorf("cursor after upload = %d %+v, want 409 snapshot_invalidated", status, failure)
	}
	_, fresh, _ := readSortedHistory(t, s, testOwnerID, "sort=profit&direction=desc")
	if fresh.Summary.FlipCount != 26 || fresh.Flips[0].SellUUID != "late-sell" || fresh.SnapshotID == first.SnapshotID {
		t.Fatalf("first page after upload = %+v", fresh)
	}
}

// One partial sell matched against an exact-Spent buy whose posting time is
// unknown and a later buy whose time is known.
func TestHistoryExplainsExactPartialFlips(t *testing.T) {
	s := historySortServer(t, testOwnerID)
	buyOne := offerRecord("split-buy-1", true, 100, 2, "BOUGHT", historyAt(4, 9, 0), 5, "Vial")
	buyOne.Spent = i64(199)
	buyTwo := offerRecord("split-buy-2", true, 200, 1, "BOUGHT", historyAt(5, 9, 0), 5, "Vial")
	buyTwo.PostedAtMs = historyAt(5, 8, 0)
	sell := offerRecord("split-sell", false, 300, 4, "SOLD", historyAt(12, 9, 0), 5, "Vial")
	sell.Spent = i64(1200)
	seedOffersFor(t, s, testOwnerID, buyOne, buyTwo, sell)
	_, got, _ := readSortedHistory(t, s, testOwnerID, "sort=profit&direction=asc")
	if len(got.Flips) != 1 {
		t.Fatalf("flips = %+v", got.Flips)
	}
	flip := got.Flips[0]
	if flip.MatchedQty != 3 || flip.SoldQty != 4 || flip.UnmatchedQty != 1 || flip.BuyCost != 399 || flip.Profit != 483 {
		t.Fatalf("partial flip = %+v", flip)
	}
	if saleTotal := flip.SellRevenueNet + flip.Tax; saleTotal != 900 {
		t.Errorf("sale total for the matched items = %d, want 900 of the 1200 received", saleTotal)
	}
	if got.Completeness.Status != "partial" || got.Completeness.PartialFlipCount != 1 {
		t.Errorf("completeness = %+v", got.Completeness)
	}
	if len(flip.Lots) != 2 {
		t.Fatalf("lots = %+v", flip.Lots)
	}
	var lots sortedHistoryLot
	for _, lot := range flip.Lots {
		lots.Qty += lot.Qty
		lots.BuyCost += lot.BuyCost
		lots.Tax += lot.Tax
		lots.SellRevenueNet += lot.SellRevenueNet
		lots.Profit += lot.Profit
	}
	if lots.Qty != flip.MatchedQty || lots.BuyCost != flip.BuyCost || lots.Tax != flip.Tax || lots.SellRevenueNet != flip.SellRevenueNet || lots.Profit != flip.Profit {
		t.Errorf("lots %+v do not sum to the flip %+v", lots, flip)
	}
	unknown, known := flip.Lots[0], flip.Lots[1]
	if unknown.BuyUUID != "split-buy-1" || unknown.BuyPostedAtMs != nil || unknown.StandingMs != nil || unknown.BuyCost != 199 {
		t.Errorf("unknown-time lot = %+v", unknown)
	}
	if known.BuyUUID != "split-buy-2" || known.StandingMs == nil || *known.StandingMs != *historyAt(12, 9, 0)-*historyAt(5, 8, 0) {
		t.Errorf("known-time lot = %+v", known)
	}
}
