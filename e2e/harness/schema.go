package harness

import (
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// ddlWhitespace collapses every run of whitespace, including the newlines and
// column alignment the schema constants are written with, to one space.
var ddlWhitespace = regexp.MustCompile(`\s+`)

// ddlIfNotExists matches the CREATE ... IF NOT EXISTS guard.
var ddlIfNotExists = regexp.MustCompile(`(?i)\s+IF\s+NOT\s+EXISTS\b`)

// normalizeDDL reduces one stored CREATE statement to the two differences
// that are never structural: how it was wrapped and indented, and whether
// the writer guarded it with IF NOT EXISTS.
//
// Everything else is left alone on purpose. A normalizer that also folded
// keyword case, reordered constraints, or dropped parentheses would start
// deciding which schema differences count, and the whole point of comparing
// two journals this way is that the comparison does not get a vote. CHECK
// constraints in particular survive here and are invisible to every table
// PRAGMA, which is why this compares text rather than pragma output.
//
// Both substitutions are blind to string literals and trigger bodies: a
// DEFAULT 'if not exists', or a literal carrying meaningful whitespace,
// would be rewritten. Neither appears in this schema, and the failure mode
// is a false MATCH rather than a false difference, so the guard would go
// quiet rather than cry wolf -- worth knowing before adding either.
func normalizeDDL(statement string) string {
	statement = ddlIfNotExists.ReplaceAllString(statement, "")
	return strings.TrimSpace(ddlWhitespace.ReplaceAllString(statement, " "))
}

// SchemaDDL renders every schema object a database holds -- tables, indexes,
// views and triggers -- as normalized DDL, sorted, one per line.
//
// Two journals whose SchemaDDL compares equal will enforce the same
// constraints on the same columns, whichever writer created them. That is
// the question the ownership cutover has to answer about a converted
// journal: it is built by the migration command, not by the ordinary create
// path, and its Account identity tables are carried over from the version-7
// writer rather than recreated, so "the converted journal is an ordinary
// owned journal" is a claim about structure that has to be checked and not
// assumed.
//
// Implicitly created objects (SQLite's internal autoindexes and sequence
// table) carry no sql text and are skipped: they are consequences of the
// declarations above them, not independent declarations.
func SchemaDDL(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(
		`SELECT type, name, sql FROM sqlite_master
		 WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatalf("read sqlite_master: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var objectType, name, statement string
		if err := rows.Scan(&objectType, &name, &statement); err != nil {
			t.Fatalf("scan sqlite_master: %v", err)
		}
		lines = append(lines, fmt.Sprintf("%s %s: %s", objectType, name, normalizeDDL(statement)))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate sqlite_master: %v", err)
	}
	if len(lines) == 0 {
		t.Fatal("database has no schema objects (is it the file you meant?)")
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n") + "\n"
}

// SchemaDDLDiff renders the objects present in one rendering and absent from
// the other, both ways round, so a failure names the object that differs
// instead of printing two schemas and leaving the reader to compare them.
func SchemaDDLDiff(wantLabel, want, gotLabel, got string) string {
	only := func(a, b string) []string {
		present := map[string]bool{}
		for _, line := range strings.Split(b, "\n") {
			present[line] = true
		}
		var out []string
		for _, line := range strings.Split(a, "\n") {
			if line != "" && !present[line] {
				out = append(out, "  "+line)
			}
		}
		return out
	}
	var b strings.Builder
	if missing := only(want, got); len(missing) > 0 {
		fmt.Fprintf(&b, "only in %s:\n%s\n", wantLabel, strings.Join(missing, "\n"))
	}
	if extra := only(got, want); len(extra) > 0 {
		fmt.Fprintf(&b, "only in %s:\n%s\n", gotLabel, strings.Join(extra, "\n"))
	}
	if b.Len() == 0 {
		return "(no object-level difference)\n"
	}
	return b.String()
}
