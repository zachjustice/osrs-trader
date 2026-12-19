package journal

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Every journal table stays private to this package. Account and Portfolio
// operations go through ForUser, including Character and billing changes.
var personalTables = []string{
	"recommendations", "suggestions", "decisions", "ge_offers", "ge_offer_observations", "flip_overrides", "notified_fills",
	"plugin_devices", "characters", "primary_characters", "character_slots", "character_assignments", "character_connections",
	"usage_windows", "usage_ideas", "usage_uses", "usage_allocated_buys",
	"billing_accounts", "billing_purchases", "billing_increases", "billing_futures", "billing_reduction_mutations",
	"billing_future_mutations", "billing_interval_mutations", "billing_grace_assignments",

	// Sign-in, recovery and Plugin authorization resolve an owner from a proof.
	"users", "password_credentials", "browser_sessions", "account_actions", "plugin_authorizations",
	"plugin_sessions", "plugin_access_tokens", "plugin_refresh_tokens", "plugin_refresh_recoveries",

	// Bootstrap and audit can precede an Account or outlast its deletion.
	"bootstrap_state", "security_events",
	// Choices precede sign-in. Webhooks and cancellations identify a Stripe Customer.
	"billing_contexts", "billing_events", "billing_cancellations",
}

// Match SQL clauses in source literals, including quoted and qualified names.
// Dynamically constructed table names still require review.
var personalSQL = regexp.MustCompile(
	`(?i)\b(?:FROM|INTO|JOIN|ON|REFERENCES|UPDATE(?:\s+OR\s+\w+)?|ALTER\s+TABLE|DROP\s+TABLE(?:\s+IF\s+EXISTS)?|CREATE\s+TABLE(?:\s+IF\s+NOT\s+EXISTS)?)\s+` +
		`(?:["'\x60\[]?\w+["'\x60\]]?\s*\.\s*)?["'\x60\[]?(?:` + strings.Join(personalTables, "|") + `)\b`)

// Non-test files may only drop market.db's ownerless pre-port suggestions
// or seed slots in the test helper. The helper itself is test-only.
var allowedPersonalSQL = map[string]func(string) bool{
	filepath.Join("internal", "store", "store.go"): func(query string) bool {
		return query == "DROP TABLE IF EXISTS suggestions"
	},
	filepath.Join("internal", "journal", "journaltest", "slots.go"): func(query string) bool {
		if len(personalSQL.FindAllString(query, 2)) != 1 {
			return false
		}
		return strings.HasPrefix(query, "INSERT INTO character_slots ") ||
			strings.HasPrefix(query, "UPDATE character_slots ") || strings.HasPrefix(query, "UPDATE character_assignments ")
	},
}

// Track exemptions used by the scan so a deleted caller cannot leave a hole.
type usedExceptions map[string]bool

func (used usedExceptions) violation(path, literal string) string {
	if literal == "github.com/zachjustice/osrs-trader/internal/journal/journaltest" {
		return "import of test-only journal fixtures"
	}
	if filepath.Dir(path) == filepath.Join("internal", "journal") {
		return ""
	}
	match := personalSQL.FindString(literal)
	if allow := allowedPersonalSQL[path]; match != "" && allow != nil && allow(literal) {
		used[path] = true
		return ""
	}
	return match
}

var legacyTimeColumn = regexp.MustCompile(`\b(imported_at|updated_at|notified_at|decided_at)\b`)

func TestPersonalSQLLivesOnlyInOwnedStorage(t *testing.T) {
	used := make(usedExceptions)
	forEachSourceLiteral(t, func(t *testing.T, path, literal string, line int) {
		if match := used.violation(path, literal); match != "" {
			t.Errorf("%s:%d: %q bypasses internal/journal. Use journal.ForUser for Account data.", path, line, match)
		}
	})
	for path := range allowedPersonalSQL {
		if !used[path] {
			t.Errorf("unused journal SQL exception in %s", path)
		}
	}
}

// Only SQL still using pre-migration timestamp names violates the contract.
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

func TestJournalTableInventory(t *testing.T) {
	j := newTestJournal(t)
	if err := checkJournalTables(j); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec("CREATE TABLE future_recovery (proof TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := checkJournalTables(j); err == nil || !strings.Contains(err.Error(), "future_recovery") {
		t.Fatalf("unclassified table: %v", err)
	}
	if _, err := j.db.Exec("DROP TABLE future_recovery; DROP TABLE billing_contexts"); err != nil {
		t.Fatal(err)
	}
	if err := checkJournalTables(j); err == nil || !strings.Contains(err.Error(), "billing_contexts") {
		t.Fatalf("removed table: %v", err)
	}
}

func checkJournalTables(j *Journal) error {
	rows, err := j.db.Query(`SELECT name FROM sqlite_schema WHERE type='table' AND name NOT GLOB 'sqlite_*' ORDER BY name`)
	if err != nil {
		return err
	}
	defer rows.Close()
	classified := make(map[string]bool, len(personalTables))
	for _, name := range personalTables {
		if classified[name] {
			return fmt.Errorf("duplicate journal table classification: %s", name)
		}
		classified[name] = true
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if !classified[name] {
			return fmt.Errorf("unclassified journal table: %s", name)
		}
		delete(classified, name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(classified) != 0 {
		return fmt.Errorf("stale journal table classifications: %v", slices.Sorted(maps.Keys(classified)))
	}
	return nil
}

func TestJournalSQLDetection(t *testing.T) {
	used := make(usedExceptions)
	for _, query := range []string{
		`SELECT password_hash FROM password_credentials`,
		`SELECT email FROM main."users"`,
		"DELETE FROM `plugin_refresh_tokens`",
		`UPDATE [plugin_refresh_recoveries] SET expires_at_ms = 0`,
		`SELECT * FROM main.character_connections`,
		`INSERT INTO billing_contexts VALUES (?)`,
		`SELECT * FROM x JOIN billing_purchases p ON p.user_id = x.id`,
		`SELECT subject_user_id FROM security_events`,
	} {
		if used.violation(filepath.Join("internal", "web", "handler.go"), query) == "" {
			t.Errorf("missed %q", query)
		}
	}
	for _, forbidden := range []struct{ path, literal string }{
		{"internal/journal/helper/queries.go", "SELECT * FROM users"},
		{"internal/journal/journaltest/slots.go", "UPDATE character_slots SET kind = ?; SELECT * FROM users"},
		{"internal/store/store.go", "DROP TABLE IF EXISTS suggestions; SELECT * FROM users"},
		{"cmd/flip/main.go", "github.com/zachjustice/osrs-trader/internal/journal/journaltest"},
	} {
		if used.violation(filepath.FromSlash(forbidden.path), forbidden.literal) == "" {
			t.Errorf("missed %s: %q", forbidden.path, forbidden.literal)
		}
	}
	for _, ok := range []struct{ path, literal string }{
		{"internal/journal/journaltest/slots.go", "UPDATE character_slots SET retired_at_ms = ? WHERE user_id = ?"},
		{"internal/journal/accounts.go", "SELECT password_hash FROM password_credentials"},
		{"internal/journal/characters.go", "SELECT * FROM characters WHERE user_id = ?"},
		{"internal/store/store.go", "SELECT * FROM five_minute"},
		{"internal/store/store.go", "DROP TABLE IF EXISTS suggestions"},
	} {
		if match := used.violation(filepath.FromSlash(ok.path), ok.literal); match != "" {
			t.Errorf("refused %s: %q", ok.path, match)
		}
	}
}

// Tests may use raw SQL to seed fixtures and exercise schema constraints.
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
