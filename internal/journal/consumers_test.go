package journal

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The owned-journal cutover's consumer inventory, kept as an invariant
// rather than as a list somebody once checked.
//
// The cutover's premise is that a personal row is reachable only through an
// Account-scoped repository: internal/journal owns the SQL, every consumer
// holds a *UserJournal, and the owner predicate is therefore not something
// a caller can forget. That premise is only as good as its weakest
// consumer. One package that reaches past the repository and writes
// `SELECT ... FROM ge_offers` itself has not broken any test -- it has
// simply reintroduced the unowned query the whole feature exists to remove,
// and it will keep passing until two Accounts share a journal in
// production.
//
// So these tests re-derive the inventory from the source on every run.

// personalTables are the tables whose rows belong to one Account. They are
// the seven trading tables, plus plugin_devices (personal for
// the same reason even though nothing writes it yet), the two credential
// stores browser_sessions and account_actions, and the Plugin
// authorization and session tables: plugin_authorizations, plugin_sessions,
// and plugin_access_tokens; the Character links, Primary
// selection, slots and assignments; and the Free tier's Usage windows, ideas,
// uses and allocated buys.
//
// browser_sessions, account_actions and plugin_authorizations are reached
// through UNSCOPED repositories rather than through ForUser, because the
// owner is exactly what a caller presenting a credential is trying to
// establish -- and that is precisely why they belong in this list.
// Ownership is not something their repositories can be constructed with, so
// the guard below is what keeps "the SQL lives in internal/journal" true for
// them.
var personalTables = []string{
	"recommendations", "suggestions", "decisions", "ge_offers", "ge_offer_observations", "flip_overrides", "notified_fills",
	"plugin_devices", "browser_sessions", "account_actions",
	"plugin_sessions", "plugin_access_tokens", "plugin_authorizations",
	"characters", "primary_characters", "character_slots", "character_assignments",
	"usage_windows", "usage_ideas", "usage_uses", "usage_allocated_buys"}

// personalSQL matches a statement that names a personal table directly,
// through any of the clauses that can reach one.
//
// It deliberately requires the clause keyword: "decisions" and "suggestions"
// are ordinary English words that appear in plenty of honest strings, and
// only `FROM decisions` is a query.
//
// Two limits are worth naming rather than discovering. A table name built by
// concatenation or fmt.Sprintf is invisible here, because the literal never
// contains it; and a schema-qualified name (`main.ge_offers`) would slip the
// quote-optional table group. Both are conspicuous enough in review that a
// guard aimed at the ordinary case is worth more than one aimed at evasion.
var personalSQL = regexp.MustCompile(
	`(?i)\b(FROM|INTO|UPDATE|JOIN|ALTER\s+TABLE|DROP\s+TABLE(?:\s+IF\s+EXISTS)?|CREATE\s+TABLE(?:\s+IF\s+NOT\s+EXISTS)?|ON)\s+"?(` +
		strings.Join(personalTables, "|") + `)"?\b`)

// allowedPersonalSQL is the exact literal each non-journal file may hold
// despite naming a personal table. store.Open drops market.db's pre-port
// suggestions table, which has no owner, and keeps any table with a user_id
// column, so a db_path pointed at journal.db cannot lose Suggestions.
var allowedPersonalSQL = map[string]string{
	filepath.Join("internal", "store", "store.go"): "DROP TABLE IF EXISTS suggestions",
}

// legacyTimeColumn matches the proof-of-concept second-granularity
// timestamp column names. The owned schema renamed every one of them to an
// explicit `_ms` field, so a surviving reference is either a consumer that
// never ported or an alias somebody kept for compatibility -- and the word
// boundary after `at` means `imported_at_ms` does not match.
var legacyTimeColumn = regexp.MustCompile(`\b(imported_at|updated_at|notified_at|decided_at)\b`)

// TestPersonalSQLLivesOnlyInOwnedStorage walks the module and fails if any
// package outside internal/journal builds a query against a personal table.
//
// It reads string literals from the parsed syntax tree rather than grepping
// the file text, because the interesting difference between a query and a
// sentence about a query is exactly the difference between a literal and a
// comment. internal/journal itself is the one package exempt: the SQL is
// its job.
func TestPersonalSQLLivesOnlyInOwnedStorage(t *testing.T) {
	forEachSourceLiteral(t, func(t *testing.T, path, literal string, line int) {
		if strings.HasPrefix(path, filepath.Join("internal", "journal")+string(filepath.Separator)) {
			return
		}
		if allowedPersonalSQL[path] == literal {
			return
		}
		if match := personalSQL.FindString(literal); match != "" {
			t.Errorf("%s:%d: %q queries a personal table directly. Personal rows are reachable "+
				"only through internal/journal's Account-scoped repositories (journal.ForUser); "+
				"a query written here carries no owner predicate the schema can enforce.",
				path, line, match)
		}
	})
}

// TestNoQueryStillNamesALegacyTimestampColumn pins the other half of the
// port. The owned schema has no `imported_at`, `updated_at`, `notified_at`
// or `decided_at`; it has the `_ms` fields those became. A query still
// naming one is reading a column that does not exist.
//
// Its scope is queries, not every mention: it checks a literal only once
// personalSQL has already recognized it as a statement against a personal
// table. Prose is deliberately out of scope; a guard that could not tell
// a query from a sentence about one would be disabled
// within a week. The cost is that a fragment assembled separately
// ("ORDER BY imported_at" concatenated onto a SELECT elsewhere) is not
// caught here.
func TestNoQueryStillNamesALegacyTimestampColumn(t *testing.T) {
	forEachSourceLiteral(t, func(t *testing.T, path, literal string, line int) {
		if !personalSQL.MatchString(literal) {
			return
		}
		if match := legacyTimeColumn.FindString(literal); match != "" {
			t.Errorf("%s:%d: %q names the legacy column %q. The owned schema stores explicit "+
				"millisecond fields; current queries cannot read the old spellings.",
				path, line, literal, match)
		}
	})
}

// forEachSourceLiteral calls visit for every string literal in every
// non-test Go file in the module, with a module-relative path.
//
// Test files are excluded on purpose. A test may legitimately write raw SQL
// against a personal table -- that is how several of this package's own
// tests prove the schema refuses something the repository would never
// attempt -- and a guard that forbade it would be a guard against writing
// good tests.
func forEachSourceLiteral(t *testing.T, visit func(t *testing.T, path, literal string, line int)) {
	t.Helper()
	root := moduleRoot(t)
	fset := token.NewFileSet()
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Walk the whole module rather than a list of directories, so a
		// package added somewhere new is covered without anyone
		// remembering to add it here. A directory with its own go.mod is a
		// different module (e2e/) and not this one's to police.
		if d.IsDir() {
			if path == root {
				return nil
			}
			if name := d.Name(); strings.HasPrefix(name, ".") || name == "testdata" {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files++
		ast.Inspect(file, func(node ast.Node) bool {
			lit, ok := node.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			visit(t, rel, value, fset.Position(lit.Pos()).Line)
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	// A walk that silently found nothing would make both guards vacuous.
	if files < 20 {
		t.Fatalf("scanned only %d source files under %s; the walk is not reaching the module", files, root)
	}
}

// moduleRoot walks up from this package's directory to the directory
// holding go.mod.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("working directory: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the journal package")
		}
		dir = parent
	}
}
