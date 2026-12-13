package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Abbreviated shapes of the pre-port tables.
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

// An owned suggestions table, as journal.db has.
const journalSuggestionsFixture = `
CREATE TABLE suggestions (
    user_id   TEXT NOT NULL,
    item_id   INTEGER NOT NULL,
    buy_price INTEGER NOT NULL
);
INSERT INTO suggestions VALUES ('u1', 2, 90);
`

// marketTables orders each market table's rows for a before/after comparison.
var marketTables = map[string]string{
	"five_minute":   "ts, item_id",
	"hourly":        "hour, item_id",
	"hourly_rolled": "hour",
}

// TestOpenDropsRetiredTables reopens a market.db written by the current
// schema plus whatever tables an older or misconfigured file carried, and
// holds Open to dropping only the pre-port tables without touching market rows.
func TestOpenDropsRetiredTables(t *testing.T) {
	for _, tc := range []struct {
		name     string
		extra    string
		wantKept []string
	}{
		{name: "with retired tables", extra: retiredTablesFixture},
		{name: "without retired tables"},
		{name: "owned suggestions table", extra: journalSuggestionsFixture, wantKept: []string{"suggestions"}},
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
			if _, err := s.db.Exec(tc.extra); err != nil {
				t.Fatalf("create extra tables: %v", err)
			}
			before := dumpRows(t, s.db, marketTables)
			if len(before["hourly"]) == 0 || len(before["hourly_rolled"]) == 0 {
				t.Fatalf("fixture did not roll up any hours: %v", before)
			}
			s.Close()

			s, err = Open(path)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			defer s.Close()

			got := retiredNamedTables(t, s.db)
			if !reflect.DeepEqual(got, tc.wantKept) {
				t.Errorf("retired-named tables after Open = %v, want %v", got, tc.wantKept)
			}
			after := dumpRows(t, s.db, marketTables)
			if !reflect.DeepEqual(after, before) {
				t.Errorf("market rows changed across Open\nbefore: %v\n after: %v", before, after)
			}
		})
	}
}

// retiredNamedTables lists the tables named like a retired table, by name.
func retiredNamedTables(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master
		WHERE type = 'table' AND name IN ('collected_windows', 'suggestions') ORDER BY name`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list tables: %v", err)
	}
	return names
}

// dumpRows renders every row of each table, ordered by the given columns, as
// "|"-joined text.
func dumpRows(t *testing.T, db *sql.DB, orderBy map[string]string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for table, order := range orderBy {
		rows, err := db.Query(fmt.Sprintf(`SELECT * FROM %s ORDER BY %s`, table, order))
		if err != nil {
			t.Fatalf("dump %s: %v", table, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatalf("columns of %s: %v", table, err)
		}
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
