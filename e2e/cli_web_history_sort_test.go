package e2e

// Sorted History pages and exact Flip explanations through the
// compiled `flip web`, and the producer of
// web/tests/fixtures/history-snapshot-responses.json for the History DOM
// tests. Regenerate it with
//
//	cd e2e && go test . -run TestWebHistorySortAndDetail -update
//
// Account C holds 21 one-coal sells whose profits repeat (losses, zero and
// gains) and whose 01 and 02 sells complete together, straddling the first
// page boundary newest first. One partial Vial sell matches an exact-Spent
// buy with no posting time and a later buy with one, leaving one sold item
// without a known buy cost.

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func TestWebHistorySortAndDetail(t *testing.T) {
	w := seedHistoryWorkdir(t)
	coalBuy, coalPosted := ny(2026, 3, 1, 9, 0, 0, 0), ny(2026, 3, 1, 8, 0, 0, 0)
	vialBuyOne, vialBuyTwo, vialPosted, vialSold := ny(2026, 3, 4, 9, 0, 0, 0), ny(2026, 3, 5, 9, 0, 0, 0), ny(2026, 3, 5, 8, 0, 0, 0), ny(2026, 3, 12, 9, 0, 0, 0)
	rows := []harness.GEOffer{
		{Owner: historyUserC, UUID: "c-coal-buy", ItemID: 453, ItemName: "Coal", IsBuy: true, Price: 100, QtyFilled: 100, QtyTotal: 100, State: "BOUGHT", CompletedAtMs: &coalBuy, PostedAtMs: &coalPosted, ImportedAtMs: 1_700_000_100_000},
		{Owner: historyUserC, UUID: "c-vial-buy-1", ItemID: 229, ItemName: "Vial", IsBuy: true, Price: 100, QtyFilled: 2, QtyTotal: 2, State: "BOUGHT", CompletedAtMs: &vialBuyOne, Spent: msPtr(199), ImportedAtMs: 1_700_000_100_000},
		{Owner: historyUserC, UUID: "c-vial-buy-2", ItemID: 229, ItemName: "Vial", IsBuy: true, Price: 200, QtyFilled: 1, QtyTotal: 1, State: "BOUGHT", CompletedAtMs: &vialBuyTwo, PostedAtMs: &vialPosted, ImportedAtMs: 1_700_000_100_000},
		{Owner: historyUserC, UUID: "c-vial-sell", ItemID: 229, ItemName: "Vial", Price: 300, QtyFilled: 4, QtyTotal: 4, State: "SOLD", CompletedAtMs: &vialSold, Spent: msPtr(1200), ImportedAtMs: 1_700_000_100_000},
	}
	for i := range 21 {
		minute := i
		if i == 2 {
			minute = 1
		}
		at := ny(2026, 3, 11, 9, minute, 0, 0)
		rows = append(rows, harness.GEOffer{Owner: historyUserC, UUID: "c-coal-sell-" + leftPad(i), ItemID: 453, ItemName: "Coal", Price: int64(90 + 10*(i%5)), QtyFilled: int64(1 + i%3), QtyTotal: int64(1 + i%3), State: "SOLD", CompletedAtMs: &at, ImportedAtMs: 1_700_000_100_000})
	}
	w.SeedOffers(t, rows)
	proc := startHistoryWeb(t, w)
	client := historyLogin(t, proc, historyEmailC)
	fixtures := newPageFixtures("history-snapshot-responses.json", nil)
	read := func(name, path string, wantStatus int) map[string]any {
		t.Helper()
		status, body, raw := historyGet(t, client, proc.BaseURL, path)
		if status != wantStatus {
			t.Fatalf("GET %s = %d, want %d: %s", path, status, wantStatus, raw)
		}
		fixtures.record(t, name, status, raw)
		return body
	}
	flipIDs := func(body map[string]any) []string {
		var ids []string
		for _, row := range asList(t, "flips", body["flips"]) {
			ids = append(ids, row["sell_uuid"].(string))
		}
		return ids
	}

	newest := read("history", "/api/history", http.StatusOK)
	ids := flipIDs(newest)
	if len(ids) != 20 || ids[0] != "c-vial-sell" || ids[19] != "c-coal-sell-01" {
		t.Fatalf("newest first page = %v", ids)
	}
	next := read("history_page_two", "/api/history?cursor="+url.QueryEscape(newest["next_cursor"].(string)), http.StatusOK)
	if got := flipIDs(next); !reflect.DeepEqual(got, []string{"c-coal-sell-02", "c-coal-sell-00"}) || next["next_cursor"] != nil {
		t.Fatalf("newest second page = %v", got)
	}

	profitDesc := read("history_profit_desc", "/api/history?sort=profit&direction=desc", http.StatusOK)
	profitAsc := read("history_profit_asc", "/api/history?sort=profit&direction=asc", http.StatusOK)
	itemAsc := read("history_item_name_asc", "/api/history?sort=item_name&direction=asc", http.StatusOK)
	read("history_profit_desc_page_two", "/api/history?sort=profit&direction=desc&cursor="+url.QueryEscape(profitDesc["next_cursor"].(string)), http.StatusOK)
	for label, body := range map[string]map[string]any{"profit desc": profitDesc, "profit asc": profitAsc, "item asc": itemAsc} {
		for _, key := range []string{"summary", "buckets", "completeness", "snapshot_id", "start_ms", "end_ms"} {
			if !reflect.DeepEqual(body[key], newest[key]) {
				t.Errorf("%s changed %s: %v, want %v", label, key, body[key], newest[key])
			}
		}
	}
	profits := func(body map[string]any) []float64 {
		var values []float64
		for _, row := range asList(t, "flips", body["flips"]) {
			values = append(values, row["profit"].(float64))
		}
		return values
	}
	if desc, asc := profits(profitDesc), profits(profitAsc); desc[0] <= 0 || asc[0] >= 0 || desc[0] <= desc[19] || asc[0] >= asc[19] {
		t.Fatalf("profit pages: desc %v, asc %v", desc, asc)
	}
	if first := asList(t, "flips", itemAsc["flips"])[0]; first["item_name"] != "Coal" {
		t.Fatalf("item ascending starts with %v", first["item_name"])
	}

	var vial map[string]any
	for _, row := range asList(t, "flips", newest["flips"]) {
		if row["sell_uuid"] == "c-vial-sell" {
			vial = row
		}
	}
	lots := asList(t, "vial lots", vial["lots"])
	if vial["matched_qty"] != num(3) || vial["sold_qty"] != num(4) || vial["buy_cost"] != num(399) || vial["profit"] != num(483) ||
		vial["sell_revenue_net"].(float64)+vial["tax"].(float64) != 900 || len(lots) != 2 ||
		lots[0]["standing_ms"] != nil || lots[1]["standing_ms"] != num(vialSold-vialPosted) {
		t.Fatalf("vial detail = %v", vial)
	}

	fixtures.record(t, "cursor_mismatch", http.StatusUnprocessableEntity, readRefusal(t, client, proc.BaseURL, "/api/history?sort=profit&direction=asc&cursor="+url.QueryEscape(profitDesc["next_cursor"].(string)), http.StatusUnprocessableEntity, "cursor_mismatch"))
	parts := strings.Split(profitDesc["next_cursor"].(string), ".")
	if len(parts) != 2 {
		t.Fatalf("cursor has %d components, want payload and signature", len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	var altered map[string]any
	if err := json.Unmarshal(payload, &altered); err != nil {
		t.Fatal(err)
	}
	altered["o"] = float64(40)
	payload, err = json.Marshal(altered)
	if err != nil {
		t.Fatal(err)
	}
	tampered := base64.RawURLEncoding.EncodeToString(payload) + "." + parts[1]
	historyRefused(t, client, proc.BaseURL, "/api/history?sort=profit&direction=desc&cursor="+url.QueryEscape(tampered), http.StatusUnprocessableEntity, "invalid_fields")
	late := ny(2026, 3, 12, 11, 0, 0, 0)
	w.SeedOffers(t, []harness.GEOffer{{Owner: historyUserC, UUID: "c-coal-late", ItemID: 453, ItemName: "Coal", Price: 400, QtyFilled: 1, QtyTotal: 1, State: "SOLD", CompletedAtMs: &late, ImportedAtMs: 1_700_000_100_001}})
	fixtures.record(t, "snapshot_invalidated", http.StatusConflict, readRefusal(t, client, proc.BaseURL, "/api/history?cursor="+url.QueryEscape(newest["next_cursor"].(string)), http.StatusConflict, "snapshot_invalidated"))
	refreshed := read("history_after_upload", "/api/history", http.StatusOK)
	if refreshed["summary"].(map[string]any)["flip_count"] != num(23) || refreshed["snapshot_id"] == newest["snapshot_id"] {
		t.Fatalf("refreshed = %v", refreshed["summary"])
	}
	fixtures.require(t)
}

func leftPad(i int) string {
	if i < 10 {
		return "0" + strconv.Itoa(i)
	}
	return strconv.Itoa(i)
}

func readRefusal(t *testing.T, client *http.Client, baseURL, path string, wantStatus int, wantCode string) string {
	t.Helper()
	historyRefused(t, client, baseURL, path, wantStatus, wantCode)
	_, _, raw := historyGet(t, client, baseURL, path)
	return raw
}
