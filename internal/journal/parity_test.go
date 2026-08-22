package journal

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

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
// equivalent (modulo whitespace) to the schema flip/journal.py's Journal
// produces. See testdata/gen_fixtures.py for how the Python side
// (testdata/parity_journal.db) was produced.
func TestSchemaMatchesPython(t *testing.T) {
	pythonDBPath := filepath.Join("testdata", "parity_journal.db")
	if _, err := os.Stat(pythonDBPath); err != nil {
		t.Fatalf("missing parity fixture %s (regenerate with `uv run python %s`): %v",
			pythonDBPath, filepath.Join("internal", "journal", "testdata", "gen_fixtures.py"), err)
	}
	pythonSchema := normalizeSchema(dumpSchema(t, pythonDBPath))

	goDBPath := filepath.Join(t.TempDir(), "journal.db")
	j, err := Open(goDBPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer j.Close()
	goSchema := normalizeSchema(dumpSchema(t, goDBPath))

	if goSchema != pythonSchema {
		t.Errorf("schema mismatch:\n  python: %s\n      go: %s", pythonSchema, goSchema)
	}
}

// TestUserVersionMatchesPython asserts the Go schema stamps the same
// PRAGMA user_version the Python SCHEMA_VERSION constant does, since the
// downgrade guard depends on both sides agreeing on what "current" means.
func TestUserVersionMatchesPython(t *testing.T) {
	pythonDBPath := filepath.Join("testdata", "parity_journal.db")
	db, err := sql.Open("sqlite", pythonDBPath)
	if err != nil {
		t.Fatalf("open %s: %v", pythonDBPath, err)
	}
	defer db.Close()
	var pythonVersion int
	if err := db.QueryRow("PRAGMA user_version").Scan(&pythonVersion); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if pythonVersion != SchemaVersion {
		t.Errorf("Python fixture user_version=%d, Go SchemaVersion=%d", pythonVersion, SchemaVersion)
	}
}

// TestReadsPythonFixture asserts the Go Journal reads back the exact rows
// flip/journal.py's Journal wrote into testdata/parity_journal.db: one run
// with a sorted-keys config, one suggestion with every nullable estimate
// column populated, and one suggestion with them all NULL (Python's
// per-field default).
func TestReadsPythonFixture(t *testing.T) {
	src := filepath.Join("testdata", "parity_journal.db")
	dst := filepath.Join(t.TempDir(), "journal.db")
	copyFile(t, src, dst)

	j, err := Open(dst)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer j.Close()

	run, err := j.GetRun(1000)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if run == nil {
		t.Fatal("GetRun(1000): expected a row, got nil")
	}
	if run.GitSHA != "deadbeef" || run.Semantics != 6 {
		t.Errorf("unexpected run: %+v", run)
	}
	if run.Config["a"] != float64(2) || run.Config["b"] != float64(1) {
		t.Errorf("unexpected run config: %+v", run.Config)
	}

	suggestions, err := j.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("LoadSuggestions: %v", err)
	}
	if len(suggestions) != 2 {
		t.Fatalf("expected 2 suggestions, got %d: %+v", len(suggestions), suggestions)
	}

	byItem := map[int64]Suggestion{}
	for _, s := range suggestions {
		byItem[s.ItemID] = s
	}

	natureRune := byItem[5]
	if natureRune.Name != "Nature rune" || natureRune.BuyPrice != 100 || natureRune.SellPrice != 110 {
		t.Errorf("unexpected item 5: %+v", natureRune)
	}
	if natureRune.PBuyLCB == nil || *natureRune.PBuyLCB != 0.8 {
		t.Errorf("item 5: expected PBuyLCB=0.8, got %v", natureRune.PBuyLCB)
	}
	if natureRune.SellWindowHours == nil || *natureRune.SellWindowHours != 36.0 {
		t.Errorf("item 5: expected SellWindowHours=36, got %v", natureRune.SellWindowHours)
	}

	cannonball := byItem[6]
	if cannonball.Name != "Cannonball" {
		t.Errorf("unexpected item 6: %+v", cannonball)
	}
	if cannonball.PBuyLCB != nil {
		t.Errorf("item 6: expected a NULL PBuyLCB (Python left it unset), got %v", *cannonball.PBuyLCB)
	}
	if cannonball.SellWindowHours != nil {
		t.Errorf("item 6: expected a NULL SellWindowHours, got %v", *cannonball.SellWindowHours)
	}
	if cannonball.ExpectedHoldH != nil {
		t.Errorf("item 6: expected a NULL ExpectedHoldH, got %v", *cannonball.ExpectedHoldH)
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
