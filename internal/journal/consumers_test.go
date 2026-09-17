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
// the same set legacyPersonalTables names, plus plugin_devices, which is
// personal for the same reason even though nothing writes it yet.
var personalTables = append(append([]string{}, legacyPersonalTables...), "plugin_devices")

// personalSQL matches a SQL statement that names a personal table directly.
// It deliberately looks for the clause keyword too: "decisions" and
// "suggestions" are ordinary English words that appear in plenty of honest
// strings, and only `FROM decisions` is a query.
var personalSQL = regexp.MustCompile(
	`(?i)\b(FROM|INTO|UPDATE|JOIN)\s+"?(` + strings.Join(personalTables, "|") + `)"?\b`)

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
		if match := personalSQL.FindString(literal); match != "" {
			t.Errorf("%s:%d: %q queries a personal table directly. Personal rows are reachable "+
				"only through internal/journal's Account-scoped repositories (journal.ForUser); "+
				"a query written here carries no owner predicate the schema can enforce.",
				path, line, match)
		}
	})
}

// TestNoConsumerStillNamesALegacyTimestampColumn pins the other half of the
// port. The owned schema has no `imported_at`, `updated_at`, `notified_at`
// or `decided_at`; it has the `_ms` fields those became. A consumer still
// naming one is reading a column that does not exist, and the only place
// the old spellings may appear is the offline conversion that translates
// them.
func TestNoConsumerStillNamesALegacyTimestampColumn(t *testing.T) {
	conversion := map[string]bool{
		filepath.Join("internal", "journal", "owner_migration.go"):         true,
		filepath.Join("internal", "journal", "owner_migration_execute.go"): true,
		filepath.Join("internal", "journal", "owner_migration_report.go"):  true,
	}
	forEachSourceLiteral(t, func(t *testing.T, path, literal string, line int) {
		if conversion[path] || !personalSQL.MatchString(literal) {
			return
		}
		if match := legacyTimeColumn.FindString(literal); match != "" {
			t.Errorf("%s:%d: %q names the legacy column %q. The owned schema stores explicit "+
				"millisecond fields; only the offline conversion may read the old spellings.",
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
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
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
			t.Fatalf("walk %s: %v", dir, err)
		}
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
