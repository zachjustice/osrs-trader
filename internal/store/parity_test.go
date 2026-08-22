package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// normalizeSchema collapses runs of whitespace so a schema dump compares
// equal regardless of incidental formatting differences (trailing newline,
// blank lines between CREATE TABLE statements, ...).
func normalizeSchema(s string) string {
	return strings.TrimSpace(regexp.MustCompile(`\s+`).ReplaceAllString(s, " "))
}

func dumpSchema(t *testing.T, dbPath string) string {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open %s: %v", dbPath, err)
	}
	defer db.Close()

	rows, err := db.Query("SELECT sql FROM sqlite_master WHERE type='table' AND sql IS NOT NULL ORDER BY name")
	if err != nil {
		t.Fatalf("read sqlite_master: %v", err)
	}
	defer rows.Close()

	var b strings.Builder
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("scan sqlite_master.sql: %v", err)
		}
		b.WriteString(s)
		b.WriteString(";\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate sqlite_master: %v", err)
	}
	return b.String()
}

// TestSchemaMatchesPython asserts this package's schema is byte-for-byte
// equivalent (modulo whitespace) to the schema flip/store.py's MarketStore
// produces, by building a fresh database with each and comparing their
// sqlite_master dumps. See testdata/gen_fixtures.py for how the Python side
// (testdata/parity_market.db) was produced.
func TestSchemaMatchesPython(t *testing.T) {
	pythonDBPath := filepath.Join("testdata", "parity_market.db")
	if _, err := os.Stat(pythonDBPath); err != nil {
		t.Fatalf("missing parity fixture %s (regenerate with `uv run python %s`): %v",
			pythonDBPath, filepath.Join("internal", "store", "testdata", "gen_fixtures.py"), err)
	}
	pythonSchema := normalizeSchema(dumpSchema(t, pythonDBPath))

	goDBPath := filepath.Join(t.TempDir(), "market.db")
	s, err := Open(goDBPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	goSchema := normalizeSchema(dumpSchema(t, goDBPath))

	if goSchema != pythonSchema {
		t.Errorf("schema mismatch:\n  python: %s\n      go: %s", pythonSchema, goSchema)
	}
}

// TestReadsPythonFixture asserts the Go Store reads back the exact rows
// flip/store.py's MarketStore wrote into testdata/parity_market.db:
// item 2 has both sides trading across two 5-minute buckets; item 3 has a
// NULL avg_high_price/zero high_price_volume row (sell-side-only bucket),
// pinning the nullable-column scan path.
func TestReadsPythonFixture(t *testing.T) {
	src := filepath.Join("testdata", "parity_market.db")
	dst := filepath.Join(t.TempDir(), "market.db")
	copyFile(t, src, dst)

	s, err := Open(dst)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	item2, err := s.LoadItemSeries(2, nil, nil)
	if err != nil {
		t.Fatalf("LoadItemSeries(2): %v", err)
	}
	if len(item2) != 2 {
		t.Fatalf("item 2: expected 2 points, got %d: %+v", len(item2), item2)
	}
	if item2[0].Timestamp != 1000 || *item2[0].AvgHighPrice != 100 || *item2[0].AvgLowPrice != 90 ||
		item2[0].HighPriceVolume != 5 || item2[0].LowPriceVolume != 3 {
		t.Errorf("item 2, bucket 0: unexpected %+v", item2[0])
	}
	if item2[1].Timestamp != 1300 || *item2[1].AvgHighPrice != 105 || *item2[1].AvgLowPrice != 95 {
		t.Errorf("item 2, bucket 1: unexpected %+v", item2[1])
	}

	item3, err := s.LoadItemSeries(3, nil, nil)
	if err != nil {
		t.Fatalf("LoadItemSeries(3): %v", err)
	}
	if len(item3) != 1 {
		t.Fatalf("item 3: expected 1 point, got %d: %+v", len(item3), item3)
	}
	if item3[0].AvgHighPrice != nil {
		t.Errorf("item 3: expected NULL avg_high_price, got %v", *item3[0].AvgHighPrice)
	}
	if item3[0].HighPriceVolume != 0 {
		t.Errorf("item 3: expected high_price_volume=0 (Python's `v.get(..., 0) or 0` default), got %d", item3[0].HighPriceVolume)
	}
	if item3[0].AvgLowPrice == nil || *item3[0].AvgLowPrice != 80 {
		t.Errorf("item 3: expected avg_low_price=80, got %v", item3[0].AvgLowPrice)
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}
