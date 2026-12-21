package main

// report_test.go pins -json as the published contract it is: an agent reads
// these keys by name, so a rename is a breaking change and must fail here
// first. It drives the same path the CLI does (startSession, serveSession)
// with a jsonReporter, against the compiled server.

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness/hermetic"
)

func TestJSONModeStreamsTheReadyMailAndStoppingEvents(t *testing.T) {
	session, err := startSession(options{Log: io.Discard})
	if err != nil {
		t.Fatalf("startSession: %v", err)
	}
	t.Cleanup(session.close)

	out := &hermetic.LockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() {
		served <- serveSession(ctx, session, &jsonReporter{out: out, diagnostics: io.Discard})
	}()

	// The readiness line is complete, and available before anything else.
	ready := waitForEvent(t, out, "ready", 1)
	wantKeys := []string{
		"base_url", "cert_file", "dir", "dir_removed_on_exit", "event", "flip_bin",
		"journal_path", "mail_addr", "plugin", "scorer_pid", "web_dist", "web_pid",
	}
	if got := sortedKeys(ready); !slices.Equal(got, wantKeys) {
		t.Errorf("ready keys = %v, want %v", got, wantKeys)
	}
	plugin, _ := ready["plugin"].(map[string]any)
	wantPlugin := []string{"authorization_url", "client_id", "code_verifier", "device_name", "redirect_uri", "state"}
	if got := sortedKeys(plugin); !slices.Equal(got, wantPlugin) {
		t.Errorf("ready.plugin keys = %v, want %v", got, wantPlugin)
	}

	// The values are the live session's own, the same ones describe() prints.
	for key, want := range map[string]string{
		"base_url":     session.BaseURL,
		"cert_file":    session.CertFile,
		"dir":          session.Dir,
		"journal_path": session.JournalPath,
		"flip_bin":     session.FlipBin,
		"web_dist":     session.WebDist,
		"mail_addr":    session.Mail.Addr(),
	} {
		if ready[key] != want {
			t.Errorf("ready.%s = %v, want %q", key, ready[key], want)
		}
	}
	for key, want := range map[string]int{
		"web_pid":    session.proc.PID(),
		"scorer_pid": session.scorer.PID(),
	} {
		if want <= 0 || ready[key] != float64(want) {
			t.Errorf("ready.%s = %v, want live process ID %d", key, ready[key], want)
		}
	}
	if plugin["authorization_url"] != session.Plugin.EntryURL(session.BaseURL) ||
		plugin["code_verifier"] != session.Plugin.Verifier ||
		plugin["state"] != session.Plugin.State ||
		plugin["client_id"] != pluginClientID {
		t.Errorf("ready.plugin = %v does not match the session's PKCE request", plugin)
	}

	// One mail event per captured message, its links already structured.
	client, err := session.newClient()
	if err != nil {
		t.Fatal(err)
	}
	const address = "qa-json@example.com"
	registerThrough(t, client, session.BaseURL, address)
	mail := waitForEvent(t, out, "mail", 1)
	if to, _ := mail["to"].([]any); len(to) != 1 || to[0] != address {
		t.Errorf("mail.to = %v, want [%s]", mail["to"], address)
	}
	if subject, _ := mail["subject"].(string); subject == "" {
		t.Error("mail.subject is empty")
	}
	links, _ := mail["links"].([]any)
	if len(links) != 1 || !strings.HasPrefix(links[0].(string), session.BaseURL+"/verify-email#") {
		t.Errorf("mail.links = %v, want the one verification link", mail["links"])
	}

	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("serveSession = %v, want a clean stop", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveSession did not return after cancellation")
	}

	// stdout is nothing but events: ready first and once, stopping last.
	events := parseEvents(t, out.String())
	var names []string
	for _, e := range events {
		names = append(names, e["event"].(string))
	}
	if want := []string{"ready", "mail", "stopping"}; !slices.Equal(names, want) {
		t.Errorf("events = %v, want %v", names, want)
	}

	// No withheld secret appears anywhere in the stream.
	for name, secret := range map[string]string{
		"cookie hash key": session.cookieHashKey,
		"CSRF key":        session.csrfKey,
		"SMTP password":   session.Mail.Password,
		"TLS key path":    session.KeyFile,
	} {
		if secret != "" && strings.Contains(out.String(), secret) {
			t.Errorf("the JSON stream leaked the %s", name)
		}
	}
}

// A start failure is plain text on stderr and an error return: no line on
// stdout, so a consumer can tell "never came up" from "came up then died".
func TestJSONModeEmitsNothingWhenTheSessionDoesNotStart(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data", "journal.db"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := &hermetic.LockedBuffer{}
	err := serve(context.Background(), options{Dir: dir, Log: io.Discard},
		&jsonReporter{out: out, diagnostics: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "already holds a journal") {
		t.Fatalf("serve error = %v, want the refusal of the existing journal", err)
	}
	if got := out.String(); got != "" {
		t.Errorf("a failed start wrote %q to the event stream, want nothing", got)
	}
}

// escapedAmpersand is what encoding/json writes for & unless HTML escaping is
// off. Built by concatenation so no editor, formatter or heredoc can
// normalize the escape into a bare & and silently turn the assertion that
// uses it into a different one.
const escapedAmpersand = "\\u" + "0026"

// Events are flat objects whose URLs are not HTML-escaped, so an agent can
// use them verbatim.
func TestJSONEventsKeepURLsLiteral(t *testing.T) {
	var out strings.Builder
	rep := &jsonReporter{out: &out, diagnostics: io.Discard}
	if err := rep.ready(environment{Plugin: pluginEnvironment{AuthorizationURL: "https://x/?a=1&b=2"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "a=1&b=2") || strings.Contains(out.String(), escapedAmpersand) {
		t.Errorf("URL was escaped: %s", out.String())
	}
}

func parseEvents(t *testing.T, stream string) []map[string]any {
	t.Helper()
	var events []map[string]any
	sc := bufio.NewScanner(strings.NewReader(stream))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var e map[string]any
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("stdout line %q is not a JSON object: %v", sc.Text(), err)
		}
		if _, ok := e["event"].(string); !ok {
			t.Fatalf("stdout line %q has no event discriminator", sc.Text())
		}
		events = append(events, e)
	}
	return events
}

// waitForEvent returns the nth (1-based) event of the given kind.
func waitForEvent(t *testing.T, out *hermetic.LockedBuffer, kind string, n int) map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		// Only complete lines are parsed: a partial trailing line is not yet
		// an event.
		text := out.String()
		if i := strings.LastIndex(text, "\n"); i >= 0 {
			seen := 0
			for _, e := range parseEvents(t, text[:i+1]) {
				if e["event"] == kind {
					if seen++; seen == n {
						return e
					}
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no %s event #%d appeared:\n%s", kind, n, out.String())
	return nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
