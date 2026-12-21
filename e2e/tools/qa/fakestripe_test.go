package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness/hermetic"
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

	log := &hermetic.LockedBuffer{}
	s, err := startSession(options{Addr: "127.0.0.1:0", FakeStripeBin: wrapper, Log: log})
	if err != nil {
		t.Fatalf("startSession: %v", err)
	}
	t.Cleanup(s.close)
	if !strings.Contains(log.String(), "fake Stripe listening on ") {
		t.Error("fake Stripe's listener announcement was not forwarded to the QA log")
	}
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

func TestSessionForwardsFakeStripeRuntimeOutput(t *testing.T) {
	// A child emits diagnostics only after an HTTP request made by the caller
	// of startSession, so this checks forwarding after readiness has returned.
	source := filepath.Join(t.TempDir(), "stripe.go")
	if err := os.WriteFile(source, []byte(`package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
)

func main() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("fake Stripe listening on %s\n", ln.Addr())
	log.Fatal(http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/emit" {
			fmt.Fprintln(os.Stdout, "runtime Stripe stdout diagnostic")
			fmt.Fprintln(os.Stderr, "runtime Stripe stderr diagnostic")
		}
		w.WriteHeader(http.StatusOK)
	})))
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "stripe")
	if output, err := exec.Command("go", "build", "-o", bin, source).CombinedOutput(); err != nil {
		t.Fatalf("build diagnostic child: %v\n%s", err, output)
	}
	// Use an ordinary writer to exercise the launcher's synchronization.
	// Read it only after all the child output has been drained.
	var log bytes.Buffer
	s, err := startSession(options{Addr: "127.0.0.1:0", FakeStripeBin: bin, Log: &log})
	if err != nil {
		t.Fatalf("startSession: %v", err)
	}
	t.Cleanup(s.close)
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Post(s.FakeStripeURL+"/emit", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("diagnostic child HTTP status = %d", resp.StatusCode)
	}
	s.close()
	output := log.String()
	if !strings.Contains(output, "runtime Stripe stdout diagnostic") || !strings.Contains(output, "runtime Stripe stderr diagnostic") {
		t.Fatal("fake Stripe runtime diagnostics were not forwarded to the QA log")
	}
}
