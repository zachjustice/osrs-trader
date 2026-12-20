package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestQALauncherReportsFailedChild(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	flipBin := os.Getenv("FLIP_BIN")
	if !filepath.IsAbs(flipBin) {
		t.Fatal("FLIP_BIN must be absolute")
	}
	qaBin := filepath.Join(t.TempDir(), "qa")
	if output, err := exec.Command("go", "build", "-o", qaBin, "./tools/qa").CombinedOutput(); err != nil {
		t.Fatalf("build QA: %v\n%s", err, output)
	}
	stripeBin := filepath.Join(t.TempDir(), "failed-stripe")
	if err := os.WriteFile(stripeBin, []byte("#!/bin/sh\nprintf 'fake Stripe startup rejected\\n' >&2\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	event, diagnostics, err := launchQA(t, qaBin, []string{
		"-json", "-addr", "127.0.0.1:0", "-root", root, "-bin", flipBin, "-stripe-bin", stripeBin,
	}, filepath.Join(t.TempDir(), "qa-events.ndjson"))
	if event.Event == "ready" || err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Fatalf("QA ready event %q, startup error %v, want failed launcher exit", event.Event, err)
	}
	output := diagnostics.String()
	if !strings.Contains(output, "exit status 7") || !strings.Contains(output, "fake Stripe startup rejected") {
		t.Fatalf("QA startup diagnostics = %s, want failed child exit status and diagnostic", output)
	}
}
