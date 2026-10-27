package main

import (
	"context"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestQAExampleScriptRuns(t *testing.T) {
	for _, tool := range []string{"bash", "curl", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "example.sh")
	// On timeout, SIGTERM rather than the default SIGKILL, so the script's EXIT
	// trap still stops the launcher it backgrounded and removes its workdir;
	// WaitDelay bounds how long that trap may take.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 15 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("example.sh: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"auth_kind":"plugin"`) {
		t.Errorf("example.sh did not finish as a Plugin principal:\n%s", out)
	}
}
