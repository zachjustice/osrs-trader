package harness

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// AgeTool returns the path of the standard age command-line tool name
// ("age" or "age-keygen"), built once per test process from the version the
// repository's go.mod pins as a tool. Backup tests decrypt with it rather than
// with the library flip links, so an artifact only passes if the CLI an
// operator restores with can read it.
func AgeTool(t *testing.T, name string) string {
	t.Helper()
	path, err := ageTools()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(path, name)
}

var ageTools = sync.OnceValues(func() (string, error) {
	root, err := findRepoRoot()
	if err != nil {
		return "", fmt.Errorf("harness: find repo root to build age: %w", err)
	}
	dir, err := os.MkdirTemp("", "flip-e2e-age-")
	if err != nil {
		return "", err
	}
	for _, name := range []string{"age", "age-keygen"} {
		cmd := exec.Command("go", "build", "-o", filepath.Join(dir, name), "filippo.io/age/cmd/"+name)
		cmd.Dir = root
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("harness: go build filippo.io/age/cmd/%s: %v\n%s", name, err, stderr.String())
		}
	}
	return dir, nil
})
