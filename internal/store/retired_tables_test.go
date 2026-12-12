package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Abbreviated shapes of the pre-port tables; only their names matter to Open.
const retiredTablesFixture = `
CREATE TABLE collected_windows (
    ts          INTEGER PRIMARY KEY,
    fetched_at  INTEGER NOT NULL,
    row_count   INTEGER NOT NULL
);
INSERT INTO collected_windows VALUES (3600, 3700, 2), (3900, 4000, 0);

CREATE TABLE suggestions (
    run_ts     INTEGER NOT NULL,
    item_id    INTEGER NOT NULL,
    name       TEXT NOT NULL,
    buy_price  INTEGER NOT NULL,
    sell_price INTEGER NOT NULL
);
INSERT INTO suggestions VALUES (4000, 2, 'Cannonball', 90, 100);
`

func TestOpenDropsRetiredTables(t *testing.T) {
	for _, tc := range []struct {
		name    string
		retired bool
	}{
		{"with retired tables", true},
		{"without retired tables", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "market.db")
			s, err := Open(path)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			for ts := int64(3600); ts < 3*3600; ts += BucketSeconds {
				if _, err := s.InsertWindow(ts, map[int64]Row{
					2: {AvgHighPrice: p(100 + ts%7), AvgLowPrice: p(90), HighPriceVolume: 5, LowPriceVolume: 3},
					3: {AvgLowPrice: p(80), LowPriceVolume: 1},
				}); err != nil {
					t.Fatalf("InsertWindow(%d): %v", ts, err)
				}
			}
			if _, err := s.HourlyMetrics(3600, 3*3600-1, nil, 0.5); err != nil {
				t.Fatalf("HourlyMetrics: %v", err)
			}
			if tc.retired {
				if _, err := s.db.Exec(retiredTablesFixture); err != nil {
					t.Fatalf("create retired tables: %v", err)
				}
			}
			before := dumpMarketTables(t, s.db)
			if len(before["hourly"]) == 0 || len(before["hourly_rolled"]) == 0 {
				t.Fatalf("fixture did not roll up any hours: %v", before)
			}
			s.Close()

			s, err = Open(path)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			defer s.Close()

			var leftover []string
			rows, err := s.db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name IN ('collected_windows', 'suggestions')`)
			if err != nil {
				t.Fatalf("list tables: %v", err)
			}
			defer rows.Close()
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					t.Fatalf("scan table name: %v", err)
				}
				leftover = append(leftover, name)
			}
			if len(leftover) > 0 {
				t.Errorf("retired tables survived Open: %v", leftover)
			}
			if after := dumpMarketTables(t, s.db); !reflect.DeepEqual(after, before) {
				t.Errorf("market rows changed across Open\nbefore: %v\n after: %v", before, after)
			}
		})
	}
}

// dumpMarketTables renders every row of the kept tables as text, in key order.
func dumpMarketTables(t *testing.T, db *sql.DB) map[string][]string {
	t.Helper()
	queries := map[string]string{
		"five_minute":   `SELECT ts, item_id, avg_high_price, avg_low_price, high_price_volume, low_price_volume FROM five_minute ORDER BY ts, item_id`,
		"hourly":        `SELECT hour, item_id, ask_vwap, bid_vwap, ask_q, bid_q, ask_volume, bid_volume FROM hourly ORDER BY hour, item_id`,
		"hourly_rolled": `SELECT hour, bid_quantile FROM hourly_rolled ORDER BY hour`,
	}
	out := map[string][]string{}
	for table, q := range queries {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatalf("dump %s: %v", table, err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatalf("scan %s: %v", table, err)
			}
			fields := make([]string, len(vals))
			for i, v := range vals {
				fields[i] = fmt.Sprint(v)
			}
			out[table] = append(out[table], strings.Join(fields, "|"))
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("dump %s: %v", table, err)
		}
		rows.Close()
	}
	return out
}
