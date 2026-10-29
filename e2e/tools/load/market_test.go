package main

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
)

// A seeded market.db holds the window before the capture, moved forward by
// whole hours only, so the Prefilter's hourly rollups keep their boundaries.
func TestSeedMarketShiftsTheWindowByWholeHours(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src's.db")
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	const capturedAt = int64(1_000_000 * 3600)
	tooOld := capturedAt - int64(marketSeedWindow.Seconds()) - 300
	if _, err := db.Exec(fiveMinuteDDL); err != nil {
		t.Fatal(err)
	}
	for _, r := range [][]any{
		{capturedAt - 300, 2, 100, 3},
		{capturedAt, 2, nil, 0},
		{tooOld, 7, 5, 1},
	} {
		if _, err := db.Exec("INSERT INTO five_minute VALUES (?, ?, ?, 90, ?, 4)", r...); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	dst := filepath.Join(dir, "data", "market.db")
	if err := seedMarket(src, dst, capturedAt, 2*3600+1234); err != nil {
		t.Fatalf("seedMarket: %v", err)
	}
	out, err := sql.Open("sqlite", dst)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	rows, err := out.Query("SELECT ts, item_id, avg_high_price FROM five_minute ORDER BY ts")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct {
		ts, item int64
		high     sql.NullInt64
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.ts, &r.item, &r.high); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	want := []row{
		{capturedAt - 300 + 7200, 2, sql.NullInt64{Int64: 100, Valid: true}},
		{capturedAt + 7200, 2, sql.NullInt64{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("seeded rows = %+v, want %+v", got, want)
	}
}

func TestMarketPassesReadsEachCycleLine(t *testing.T) {
	log := "[server] 2026/10/29 11:19:10 flip web: market pass scored in 10.489s: bulk fetch 22ms, score 480m 2.216s\n" +
		"[server] 2026/10/29 11:20:00 flip web: POST /api/recommendations 429\n" +
		"[server] 2026/10/29 11:24:10 flip web: market pass failed in 1s: bulk fetch 1s\n"
	want := []string{
		"[server] 2026/10/29 11:19:10 flip web: market pass scored in 10.489s: bulk fetch 22ms, score 480m 2.216s",
		"[server] 2026/10/29 11:24:10 flip web: market pass failed in 1s: bulk fetch 1s",
	}
	if got := marketPasses(log); !reflect.DeepEqual(got, want) {
		t.Errorf("marketPasses = %q, want %q", got, want)
	}
}
