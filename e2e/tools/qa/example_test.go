package main

// example_test.go keeps the README's worked example honest: the script in the
// README is example.sh byte for byte, and example.sh is run against the
// compiled server, so the documented flow cannot drift from the API.

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	out, err := exec.CommandContext(ctx, "bash", "example.sh").CombinedOutput()
	if err != nil {
		t.Fatalf("example.sh: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"auth_kind":"plugin"`) {
		t.Errorf("example.sh did not finish as a Plugin principal:\n%s", out)
	}
}

// Asking for port 0 yields a working deployment on a real, distinct port.
func TestSessionPortZeroPicksAFreePort(t *testing.T) {
	session, err := startSession(options{Addr: "127.0.0.1:0", Log: io.Discard})
	if err != nil {
		t.Fatalf("startSession: %v", err)
	}
	t.Cleanup(session.close)
	if strings.HasSuffix(session.BaseURL, ":0") {
		t.Errorf("BaseURL = %q, want a resolved port", session.BaseURL)
	}
}
