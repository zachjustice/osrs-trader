package main

import (
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionWaitsForDelayedFakeStripe(t *testing.T) {
	root, err := findRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(t.TempDir(), "delayed-stripe")
	build := exec.Command("go", "build", "-o", wrapper+"-real", "./cmd/fakestripe")
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fake Stripe: %v\n%s", err, output)
	}
	// The former five-second polling loop abandoned a healthy child whose
	// startup was delayed by the full suite's workload.
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nsleep 6\nexec \"$0-real\" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	s, err := startSession(options{Addr: "127.0.0.1:0", FakeStripeBin: wrapper, Log: io.Discard})
	if err != nil {
		t.Fatalf("startSession: %v", err)
	}
	t.Cleanup(s.close)
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(s.FakeStripeURL + "/_fake/state")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("fake Stripe state = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestSessionReportsFakeStripeExit(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "failed-stripe")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf 'fake Stripe startup rejected\\n' >&2\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := startSession(options{Addr: "127.0.0.1:0", FakeStripeBin: bin, Log: io.Discard})
	if s != nil {
		s.close()
		t.Fatal("session started despite fake Stripe exiting")
	}
	if err == nil || !strings.Contains(err.Error(), "exit status 7") || !strings.Contains(err.Error(), "fake Stripe startup rejected") {
		t.Fatalf("startSession = %v, want child exit status and diagnostic", err)
	}
}
