package harness

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// OpenJournalDBAsIs opens journal.db at path for reading WITHOUT applying any
// schema or stamping any version -- the read-only counterpart to
// OpenJournalDB, for asserting on what the binary under test left behind
// rather than on what the harness itself would have created.
func OpenJournalDBAsIs(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open journal.db %s: %v", path, err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// PersonalRowSnapshot renders every row of tables using SQLite's own quote()
// representation, which preserves NULL, integer, real, text and blob identity
// without converting any value through a Go type on the way to the
// comparison. Two snapshots comparing equal means the bytes are unchanged.
func PersonalRowSnapshot(t *testing.T, db *sql.DB, tables []string) string {
	t.Helper()
	var out strings.Builder
	for _, table := range tables {
		columns := tableColumns(t, db, table)
		quoted := make([]string, len(columns))
		for i, c := range columns {
			quoted[i] = fmt.Sprintf("quote(%q)", c)
		}
		query := fmt.Sprintf("SELECT %s FROM %q", strings.Join(quoted, `||'|'||`), table)
		rows, err := db.Query(query)
		if err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
		var lines []string
		for rows.Next() {
			var line sql.NullString
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				t.Fatalf("scan %s snapshot: %v", table, err)
			}
			lines = append(lines, line.String)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatalf("iterate %s snapshot: %v", table, err)
		}
		rows.Close()
		// Sorted in Go rather than by SQL: a table without a stable single
		// sort column would otherwise make an unchanged database look changed.
		sort.Strings(lines)
		fmt.Fprintf(&out, "== %s (%d rows)\n", table, len(lines))
		for _, line := range lines {
			out.WriteString(line)
			out.WriteString("\n")
		}
	}
	return out.String()
}

func tableColumns(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatalf("inspect %s columns: %v", table, err)
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan %s column: %v", table, err)
		}
		columns = append(columns, name)
	}
	if len(columns) == 0 {
		t.Fatalf("table %s has no columns (does it exist?)", table)
	}
	return columns
}
