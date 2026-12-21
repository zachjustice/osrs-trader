package e2e

import (
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// TestRunCommandRemoved pins that the retired `flip run --live` loop stays
// gone: `run` is an unknown command.
func TestRunCommandRemoved(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	result := w.RunRaw(t, "", 0, "run", "--live")
	if result.ExitCode == 0 || !strings.Contains(result.Stderr, "unknown command") {
		t.Fatalf("removed run command: exit=%d stderr=%q", result.ExitCode, result.Stderr)
	}
}
