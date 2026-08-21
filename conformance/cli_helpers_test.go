package conformance

import (
	"os"
	"strings"
)

// contains and readFile are tiny local conveniences shared by the cli_*_test.go
// files in this package -- kept here rather than in harness/ since they're
// one-liners specific to how these tests read CLI output, not reusable
// harness API surface.
func contains(s, substr string) bool {
	return strings.Contains(s, substr)
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}
