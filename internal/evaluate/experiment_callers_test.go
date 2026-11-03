package evaluate

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// researchCallers are the only non-test sources outside this package that
// may name an experiment identity: the replay, the panel harness, and the
// two research commands. The market scorer, flip web and live
// Recommendation construction call Evaluate or EvaluateGlobal and
// AllocatePersonal, which take none, so production can never select an
// experiment implicitly.
var researchCallers = []string{
	"internal/backtest/",
	"internal/experiment/",
	"cmd/flip/backtest.go",
	"cmd/flip/experiment.go",
	"cmd/flip/explain.go",
}

var experimentIdents = map[string]bool{
	"Experiment": true, "ExperimentIdentity": true, "EvaluateExperiment": true,
	"NewExperiment": true, "ParseExperiment": true, "AllocatePersonalExperiment": true,
}

// TestOnlyResearchCallersNameExperiments walks the module's non-test
// sources and fails on any evaluate.<experiment identifier> outside
// researchCallers.
func TestOnlyResearchCallersNameExperiments(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("no go.mod at %s: %v", root, err)
	}
	fset := token.NewFileSet()
	files, seen := 0, 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			if name := d.Name(); strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules" {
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
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "internal/evaluate/") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		files++
		allowed := false
		for _, prefix := range researchCallers {
			allowed = allowed || strings.HasPrefix(rel, prefix)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			sel, ok := node.(*ast.SelectorExpr)
			if !ok || !experimentIdents[sel.Sel.Name] {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "evaluate" {
				return true
			}
			seen++
			if !allowed {
				t.Errorf("%s:%d names evaluate.%s; only research callers may select an experiment",
					rel, fset.Position(sel.Pos()).Line, sel.Sel.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A walk that found nothing, or no research caller, would make the guard vacuous.
	if files < 20 || seen == 0 {
		t.Fatalf("scanned %d files and found %d experiment references; the walk is not reaching the module", files, seen)
	}
}
