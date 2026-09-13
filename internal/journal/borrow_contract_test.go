package journal

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// borrowMarker is what a call to this package's raw-pool seam looks like in
// another package's source.
const borrowMarker = "journal.Borrow("

// borrowCallers is the complete set of packages allowed to take the
// journal's connection pool, as directories relative to the repository root.
//
// There is exactly one, and adding a second is a design decision rather than
// a convenience: it means another package is about to compose SQL that the
// composite foreign keys, not the type system, are the last defense for.
var borrowCallers = []string{
	filepath.Join("internal", "tradelog", "offers"),
}

// TestBorrowHasExactlyOneCaller is the enforcement half of "application-
// facing APIs do not expose borrowed raw journal access".
//
// TestScopedRepositoryExposesNoRawPool proves UserJournal hands nobody the
// pool. That alone would leave the other half to good intentions: Borrow is
// exported, so any handler could call journal.Borrow(u).Pool() and write
// whatever SQL it liked, and every doc comment in this package claiming
// otherwise would quietly become false.
//
// So this test reads the source. The claim in Borrowed's doc comment -- that
// grep gives you the complete list of places with raw access -- is checked
// by doing exactly that grep, against the whole repository, on every run.
//
// A new caller fails here with the file that added it. If the addition is
// deliberate, add its package to borrowCallers in the same change, so the
// list stays a decision somebody made rather than a fact nobody noticed.
func TestBorrowHasExactlyOneCaller(t *testing.T) {
	root := repositoryRoot(t)
	found := map[string][]string{}

	for _, tree := range []string{"internal", "cmd", "e2e"} {
		base := filepath.Join(root, tree)
		if _, err := os.Stat(base); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			// Tests are excluded deliberately: this is about what SHIPS.
			// A test reaching for the pool to seed or inspect a fixture is
			// not an application-facing API, and several already do.
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !strings.Contains(string(src), borrowMarker) {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			dir := filepath.Dir(rel)
			found[dir] = append(found[dir], rel)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", tree, err)
		}
	}

	allowed := map[string]bool{}
	for _, pkg := range borrowCallers {
		allowed[pkg] = true
	}
	for dir, files := range found {
		if !allowed[dir] {
			sort.Strings(files)
			t.Errorf("%s calls %s: only %v may borrow the journal's pool. "+
				"Use a typed UserJournal method, or add this package to borrowCallers if the raw access is deliberate.",
				strings.Join(files, ", "), borrowMarker, borrowCallers)
		}
	}
	for _, pkg := range borrowCallers {
		if len(found[pkg]) == 0 {
			t.Errorf("borrowCallers lists %s, but nothing there calls %s any more -- drop it from the list", pkg, borrowMarker)
		}
	}
}

// repositoryRoot locates the checkout from this source file's own path,
// rather than from the working directory, which `go test` sets to the
// package under test.
func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	// .../internal/journal/borrow_contract_test.go -> repository root
	root := filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("resolved repository root %s has no go.mod: %v", root, err)
	}
	return root
}
