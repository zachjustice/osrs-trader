package main

// example_test.go keeps the README's worked example honest: the script in the
// README is example.sh byte for byte, and example.sh is run against the
// compiled server, so the documented flow cannot drift from the API.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReadmeWorkedExampleIsTheScriptAndItRuns(t *testing.T) {
	script, err := os.ReadFile("example.sh")
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "```sh\n"+string(script)+"```") {
		t.Fatal("e2e/README.md's worked example is not tools/qa/example.sh verbatim; paste the script into the README's `-json` section")
	}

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
