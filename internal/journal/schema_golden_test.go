package journal

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// updateGolden regenerates testdata/schema_v{SchemaVersion}.sql.
var updateGolden = flag.Bool("update", false, "regenerate the schema golden file for the current SchemaVersion")

// The golden file is an executable SQL dump of a fresh journal's schema --
// tables, then indexes, then triggers, each in creation order -- under a
// `-- version: N` header. It exists because opening a journal checks only
// user_version, never the schema's shape: a change that redefines version N in
// place passes every other test and is invisible to a journal that is already
// at N. Keeping the previous version's file next to the current one is what
// lets TestUpgradeFromPreviousGolden build a real old journal.

var goldenHeader = regexp.MustCompile(`\A-- version: (\d+)\n`)

func goldenPath(version int) string {
	return filepath.Join("testdata", fmt.Sprintf("schema_v%d.sql", version))
}

// freshSchemaDump opens a new journal built by spec and dumps its schema.
func freshSchemaDump(t *testing.T, spec schemaSpec) string {
	t.Helper()
	j, err := openWith(filepath.Join(t.TempDir(), "journal.db"), spec)
	if err != nil {
		t.Fatalf("open fresh journal: %v", err)
	}
	defer j.Close()
	rows, err := j.db.Query(`SELECT sql FROM sqlite_master
		WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'
		ORDER BY CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 WHEN 'trigger' THEN 2 ELSE 3 END, rowid`)
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	defer rows.Close()
	var b strings.Builder
	fmt.Fprintf(&b, "-- version: %d\n", spec.version)
	b.WriteString("-- Golden dump of a fresh journal's schema; regenerate with\n")
	b.WriteString("--   go test ./internal/journal -run TestSchemaGolden -update\n")
	for rows.Next() {
		var stmt string
		if err := rows.Scan(&stmt); err != nil {
			t.Fatal(err)
		}
		b.WriteString("\n" + stmt + ";\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func readGolden(t *testing.T, version int) (header int, body string) {
	t.Helper()
	raw, err := os.ReadFile(goldenPath(version))
	if err != nil {
		t.Fatalf("read %s: %v\n%s", goldenPath(version), err, bumpAdvice)
	}
	m := goldenHeader.FindSubmatch(raw)
	if m == nil {
		t.Fatalf("%s has no `-- version: N` header", goldenPath(version))
	}
	header, _ = strconv.Atoi(string(m[1]))
	return header, string(raw)
}

const bumpAdvice = "A version's schema is never changed in place. Bump SchemaVersion, add an upgradeStep " +
	"from the old version in upgrade.go, and regenerate the dump with " +
	"`go test ./internal/journal -run TestSchemaGolden -update` (the previous version's golden file stays " +
	"for TestUpgradeFromPreviousGolden)."

func TestSchemaGoldenMatchesFreshJournal(t *testing.T) {
	fresh := freshSchemaDump(t, productionSchema())
	if *updateGolden {
		if err := os.WriteFile(goldenPath(SchemaVersion), []byte(fresh), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", goldenPath(SchemaVersion))
		return
	}

	header, golden := readGolden(t, SchemaVersion)
	if header != SchemaVersion {
		t.Fatalf("%s declares `-- version: %d` but SchemaVersion is %d.\n%s",
			goldenPath(SchemaVersion), header, SchemaVersion, bumpAdvice)
	}
	if golden != fresh {
		t.Fatalf("%s no longer matches the schema a fresh journal creates (first difference: %s).\n%s",
			goldenPath(SchemaVersion), firstDifference(golden, fresh), bumpAdvice)
	}

	// The e2e harness, which cannot import this package, runs the newest
	// golden file it finds; a stray higher-numbered one would silently win.
	files, err := filepath.Glob(filepath.Join("testdata", "schema_v*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		var v int
		if _, err := fmt.Sscanf(filepath.Base(f), "schema_v%d.sql", &v); err == nil && v > SchemaVersion {
			t.Errorf("%s is newer than SchemaVersion %d", f, SchemaVersion)
		}
	}
}

// TestSchemaGoldenIsExecutable proves the dump is a usable construction
// script, the property the e2e harness depends on: running it into an empty
// database yields the schema a fresh journal has.
func TestSchemaGoldenIsExecutable(t *testing.T) {
	_, golden := readGolden(t, SchemaVersion)
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "golden.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(golden); err != nil {
		t.Fatalf("execute %s: %v", goldenPath(SchemaVersion), err)
	}
	fresh, err := openWith(filepath.Join(t.TempDir(), "journal.db"), productionSchema())
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if got, want := schemaStructure(t, db), schemaStructure(t, fresh.db.DB); got != want {
		t.Fatalf("golden file builds a different structure than a fresh journal:\n%s", firstDifference(got, want))
	}
}

func firstDifference(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(al) || i < len(bl); i++ {
		var x, y string
		if i < len(al) {
			x = al[i]
		}
		if i < len(bl) {
			y = bl[i]
		}
		if x != y {
			return fmt.Sprintf("line %d: %q vs %q", i+1, x, y)
		}
	}
	return "none"
}

// schemaStructure renders a database's structure through SQLite pragmas --
// table_xinfo (which includes hidden columns), index_list and index_xinfo,
// foreign_key_list -- rather than stored SQL text, because the stored text of a
// table changed by ALTER TABLE ... ADD COLUMN never equals a fresh CREATE
// TABLE. Triggers have no pragma, so they are compared by name, table and
// whitespace-normalized text; ALTER ADD COLUMN does not touch a trigger's text.
// Everything is sorted so creation order does not matter.
func schemaStructure(t *testing.T, db *sql.DB) string {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// dump runs a pragma and renders every row as pipe-joined fields.
	dump := func(query string) []string {
		rows, err := conn.QueryContext(ctx, query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		defer rows.Close()
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			parts := make([]string, len(vals))
			for i, v := range vals {
				parts[i] = fmt.Sprint(v)
			}
			out = append(out, strings.Join(parts, "|"))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	sorted := func(rows []string) []string {
		out := append([]string(nil), rows...)
		sort.Strings(out)
		return out
	}

	var b strings.Builder
	var tables []string
	for _, row := range dump(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`) {
		tables = append(tables, row)
	}
	sort.Strings(tables)
	for _, table := range tables {
		q := strconv.Quote(table)
		fmt.Fprintf(&b, "table %s\n", table)
		for _, r := range dump("PRAGMA table_xinfo(" + q + ")") {
			fmt.Fprintf(&b, "  column %s\n", r)
		}
		// index_list's first column is a creation-order sequence number and
		// differs between an altered and a fresh table; drop it.
		var indexes []string
		for _, r := range dump("PRAGMA index_list(" + q + ")") {
			indexes = append(indexes, r[strings.Index(r, "|")+1:])
		}
		for _, r := range sorted(indexes) {
			name := r[:strings.Index(r, "|")]
			fmt.Fprintf(&b, "  index %s\n", r)
			for _, c := range dump("PRAGMA index_xinfo(" + strconv.Quote(name) + ")") {
				fmt.Fprintf(&b, "    key %s\n", c)
			}
		}
		// foreign_key_list's id is likewise an ordinal; drop it, keep seq.
		var fks []string
		for _, r := range dump("PRAGMA foreign_key_list(" + q + ")") {
			fks = append(fks, r[strings.Index(r, "|")+1:])
		}
		for _, r := range sorted(fks) {
			fmt.Fprintf(&b, "  foreign_key %s\n", r)
		}
	}
	space := regexp.MustCompile(`\s+`)
	var triggers []string
	for _, r := range dump(`SELECT name || '|' || tbl_name || '|' || sql FROM sqlite_master WHERE type = 'trigger'`) {
		triggers = append(triggers, space.ReplaceAllString(r, " "))
	}
	for _, r := range sorted(triggers) {
		fmt.Fprintf(&b, "trigger %s\n", r)
	}
	return b.String()
}
