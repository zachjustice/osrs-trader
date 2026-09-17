package e2e

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// contains, readFile and decodeJSON are tiny local conveniences shared by the
// cli_*_test.go files in this package -- kept here rather than in harness/
// since they're one-liners specific to how these tests read CLI output, not
// reusable harness API surface.
func contains(s, substr string) bool {
	return strings.Contains(s, substr)
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

// decodeJSON is a decode-or-fail helper for the commands that emit JSON.
func decodeJSON[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decode JSON: %v\nbody: %s", err, body)
	}
	return v
}
