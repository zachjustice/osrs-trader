package journal

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal/journaltest"
)

// TestFreshJournalTemplateMatchesOpen pins what lets newTestJournal (and the
// web tests) copy a template instead of running the schema DDL per test: the
// copy must be indistinguishable from the journal Open lays down on an empty
// path -- same schema objects, version, journal mode and seeded rows.
func TestFreshJournalTemplateMatchesOpen(t *testing.T) {
	opened, err := Open(filepath.Join(t.TempDir(), "journal.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer opened.Close()
	copied, err := Open(journaltest.Fresh(t, createFreshJournal))
	if err != nil {
		t.Fatalf("Open template copy: %v", err)
	}
	defer copied.Close()

	if got, want := fingerprint(t, copied), fingerprint(t, opened); !reflect.DeepEqual(got, want) {
		t.Fatalf("template copy differs from a freshly opened journal:\n got %v\nwant %v", got, want)
	}
}

// fingerprint lists everything about a just-created journal a test could
// observe: every schema object's SQL, the pragmas Open sets durably, and a
// row count per table.
func fingerprint(t *testing.T, j *Journal) []string {
	t.Helper()
	var out []string
	rows, err := j.db.Query(`SELECT type, name, COALESCE(sql, '') FROM sqlite_master ORDER BY type, name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var typ, name, sqlText string
		if err := rows.Scan(&typ, &name, &sqlText); err != nil {
			t.Fatal(err)
		}
		out = append(out, typ+" "+name+": "+sqlText)
		if typ == "table" {
			tables = append(tables, name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	for _, pragma := range []string{"user_version", "journal_mode", "application_id"} {
		var v any
		if err := j.db.QueryRow("PRAGMA " + pragma).Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("pragma %s = %v", pragma, v))
	}
	for _, name := range tables {
		var n int
		if err := j.db.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM %q`, name)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("rows %s = %d", name, n))
	}
	return out
}
