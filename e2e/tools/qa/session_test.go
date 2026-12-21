package main

// session_test.go is the launcher's own acceptance test, and the reason the
// launcher is a package with a seam rather than a script: everything a QA
// operator is told to do by hand here is done once, mechanically, against the
// same compiled binary.
//
// It is also the "true browser test against the compiled server" groundwork
// this tool was asked for: a Playwright run needs exactly what this test
// needs -- a reachable HTTPS deployment, a trustable certificate, a disposable
// journal, and a way to read the verification link the server actually mailed.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness/hermetic"
)

// TestSessionServesAVerifiableRegistrationEnvironment is the whole promise of
// this tool in one test: one call stands up the compiled HTTPS server with a
// disposable journal and a capture relay, the Plugin URL it prints is one the
// server accepts, and registering produces a verification link -- delivered
// over real authenticated TLS SMTP -- that points back at this very
// deployment, so a QA operator can click it.
//
// It needs a flip binary with web/dist beside it: FLIP_BIN, else it builds
// bin/flip (see e2e/README.md).
func TestSessionServesAVerifiableRegistrationEnvironment(t *testing.T) {
	session, err := startSession(options{Log: io.Discard})
	if err != nil {
		t.Fatalf("startSession: %v", err)
	}
	t.Cleanup(session.close)

	// What the operator is told. Every value here is one they cannot
	// reconstruct from anything else on screen.
	var described bytes.Buffer
	session.describe(&described)
	for _, want := range []string{
		session.BaseURL,
		session.Dir,
		session.CertFile,
		session.JournalPath,
		session.Plugin.EntryURL(session.BaseURL),
		session.Plugin.Verifier,
		// Browser preview's same-browser-profile limit, which a manual QA
		// pass has to know about before it opens a verification link.
		"browser profile",
	} {
		if !strings.Contains(described.String(), want) {
			t.Errorf("describe() never mentions %q:\n%s", want, described.String())
		}
	}
	if strings.Contains(described.String(), session.cookieHashKey) || strings.Contains(described.String(), session.Mail.Password) {
		t.Error("describe() printed a deployment secret")
	}

	// The certificate it printed is the deployment's own: this client trusts
	// that file and nothing else -- no InsecureSkipVerify anywhere.
	client, err := session.newClient()
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}
	shell, err := client.Get(session.BaseURL + "/register")
	if err != nil {
		t.Fatalf("GET /register: %v", err)
	}
	shellBody := readAll(t, shell)
	if shell.StatusCode != http.StatusOK || !strings.Contains(shellBody, `id="root"`) {
		t.Fatalf("GET /register = %d, want the built registration shell: %s", shell.StatusCode, shellBody)
	}

	// The Plugin URL it printed is one the compiled server accepts, and a
	// browser navigation to it lands on the preview page with only a handle.
	entry, err := http.NewRequest(http.MethodGet, session.Plugin.EntryURL(session.BaseURL), nil)
	if err != nil {
		t.Fatal(err)
	}
	entry.Header.Set("Accept", "text/html,application/xhtml+xml")
	authorize, err := client.Do(entry)
	if err != nil {
		t.Fatalf("GET the plugin entry URL: %v", err)
	}
	authorizeBody := readAll(t, authorize)
	if authorize.StatusCode != http.StatusSeeOther {
		t.Fatalf("the printed Plugin URL = %d, want a 303 to the preview page: %s",
			authorize.StatusCode, authorizeBody)
	}
	if location := authorize.Header.Get("Location"); !strings.HasPrefix(location, "/authorize?request_id=") {
		t.Errorf("Location = %q, want the /authorize page carrying only the handle", location)
	}

	// Registration: the journey the launcher exists to make possible without a
	// mail relay.
	tail := &hermetic.LockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	followed := make(chan error, 1)
	go func() { followed <- session.follow(ctx, humanReporter{tail}) }()

	const address = "qa-launcher@example.com"
	registerThrough(t, client, session.BaseURL, address)

	link := waitForCapturedLink(t, tail, address)
	if !strings.HasPrefix(link, session.BaseURL+"/verify-email#") {
		t.Errorf("captured link = %q, want this deployment's own verify page so it can be clicked", link)
	}

	cancel()
	select {
	case err := <-followed:
		if err != nil {
			t.Errorf("follow() returned %v, want a clean stop on cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("follow() did not return after its context was cancelled")
	}

	// The journal it wrote is the disposable one, under the workdir -- never
	// the developer's own data/journal.db.
	if _, err := os.Stat(session.JournalPath); err != nil {
		t.Errorf("stat the disposable journal: %v", err)
	}
	if !strings.HasPrefix(session.JournalPath, session.Dir) {
		t.Errorf("journal %q is not under the disposable workdir %q", session.JournalPath, session.Dir)
	}

	// close() takes the workdir with it, and stays safe for the t.Cleanup
	// call that follows.
	session.close()
	if _, err := os.Stat(session.Dir); !os.IsNotExist(err) {
		t.Errorf("stat the workdir after close() = %v, want it removed", err)
	}
}

// TestSessionRunsTheScorerBesideFlipWeb: the deployment is the two processes
// production runs. The scorer publishes into the session's own workdir, even
// with a generation directory inherited from the developer's shell, and flip
// web installs what it publishes. main_test's closed FLIP_API_BASE makes that
// a failed generation, which is installed like any other.
func TestSessionRunsTheScorerBesideFlipWeb(t *testing.T) {
	inherited := t.TempDir()
	t.Setenv("FLIP_GENERATION_DIR", inherited)
	session, err := startSession(options{Log: io.Discard})
	if err != nil {
		t.Fatalf("startSession: %v", err)
	}
	t.Cleanup(session.close)

	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(session.serverOut.String(), "flip web: installed generation 1") {
		if time.Now().After(deadline) {
			t.Fatalf("flip web never installed the scorer's first generation:\n%s", session.serverOut.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if out := session.serverOut.String(); !strings.Contains(out, "flip scorer: published generation 1: failed") {
		t.Errorf("the scorer did not report its generation:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(session.Dir, "data", "generations", "current")); err != nil {
		t.Errorf("no generation in the session's workdir: %v", err)
	}
	if entries, err := os.ReadDir(inherited); err != nil || len(entries) != 0 {
		t.Errorf("the inherited generation directory holds %v (%v), want nothing", entries, err)
	}

	session.close()
	select {
	case <-session.scorer.Exited():
	default:
		t.Error("close() left the scorer running")
	}
}

// TestSessionKeepsTheWorkdirWhenAsked covers the one reason to keep a QA
// run's journal: inspecting it with sqlite3 after the fact.
func TestSessionKeepsTheWorkdirWhenAsked(t *testing.T) {
	session, err := startSession(options{Log: io.Discard, KeepDir: true})
	if err != nil {
		t.Fatalf("startSession: %v", err)
	}
	dir := session.Dir
	session.close()
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("stat the kept workdir: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
}

// TestSessionIgnoresAnInheritedRemovedLocalUserAndFrozenClock pins the
// inherited variables that would break, quietly cheapen or leak a QA pass.
//
// FLIP_WEB_LOCAL_USER_ID is retired and `flip web` refuses to start with it
// set, so a developer who left it exported would otherwise see the session
// fail to come up. FLIP_NOW would freeze the clock, so every action token and
// session in the run would share one instant. A partial
// FLIP_ERROR_REPORTING_* would refuse startup, and a complete one would send
// disposable failures to a real provider project.
func TestSessionIgnoresAnInheritedRemovedLocalUserAndFrozenClock(t *testing.T) {
	t.Setenv("FLIP_WEB_LOCAL_USER_ID", "11111111-1111-4111-8111-111111111111")
	t.Setenv("FLIP_NOW", "0")
	t.Setenv("FLIP_ERROR_REPORTING_DSN", "https://0123456789abcdef@errors.invalid/1")

	// Starting at all is most of the proof: the binary refuses a set
	// FLIP_WEB_LOCAL_USER_ID, so the session could not come up with it set.
	session, err := startSession(options{Log: io.Discard})
	if err != nil {
		t.Fatalf("startSession with an inherited removed variable: %v", err)
	}
	t.Cleanup(session.close)

	for _, key := range []string{"FLIP_WEB_LOCAL_USER_ID=", "FLIP_NOW=", "FLIP_ERROR_REPORTING_DSN="} {
		var seen int
		for _, entry := range session.serverEnv("127.0.0.1:0") {
			if strings.HasPrefix(entry, key) {
				seen++
				if entry != key {
					t.Errorf("the server environment carries %q, want %q cleared", entry, key)
				}
			}
		}
		if seen != 1 {
			t.Errorf("%q appears %d times in the server environment, want exactly once", key, seen)
		}
	}

	// And the route the adapter restores outside the production registry is
	// still absent.
	client, err := session.newClient()
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}
	resp, err := client.Get(session.BaseURL + "/api/recommendations")
	if err != nil {
		t.Fatalf("GET /api/recommendations: %v", err)
	}
	if body := readAll(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET /api/recommendations = %d, want the production registry's 401: %s",
			resp.StatusCode, body)
	}
}

// TestSessionReportsWhyTheServerDidNotStart covers the likeliest first-run
// failure -- something else already holds the address -- and the trap inside
// it. The squatter here accepts the connection and then answers nothing,
// which is what a readiness probe on the caller's ordinary timeout hangs on:
// it would spend the whole startup deadline on one request and then report
// "never became reachable" instead of the bind error the server had already
// printed.
func TestSessionReportsWhyTheServerDidNotStart(t *testing.T) {
	squatter, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer squatter.Close()
	go func() {
		// Held, not closed: a connection this goroutine dropped would be
		// finalized and closed, which is the easy case rather than the one
		// under test.
		var held []net.Conn
		for {
			conn, err := squatter.Accept()
			if err != nil {
				for _, c := range held {
					_ = c.Close()
				}
				return
			}
			held = append(held, conn)
		}
	}()

	start := time.Now()
	session, err := startSession(options{Addr: squatter.Addr().String(), Log: io.Discard})
	if err == nil {
		session.close()
		t.Fatal("startSession succeeded against an address already in use")
	}
	if !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("startSession error = %v, want the server's own bind failure", err)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Errorf("startSession spent %s deciding the server was not coming up", elapsed)
	}
}

// TestSessionRefusesAWorkdirThatAlreadyHoldsAJournal is the guard on the one
// way this tool could touch a real operator record.
//
// The server's working directory decides where the relative data/journal.db it
// opens resolves to, so `-dir ..` from e2e/ would hand it the repository's own
// journal -- and a QA pass would then register fictional Accounts into it.
// Refusing an existing journal keeps "disposable" a property of the tool
// rather than of how carefully it was invoked.
func TestSessionRefusesAWorkdirThatAlreadyHoldsAJournal(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(dir, "data", "journal.db")
	if err := os.WriteFile(existing, []byte("not really a journal"), 0o600); err != nil {
		t.Fatal(err)
	}

	session, err := startSession(options{Dir: dir, Log: io.Discard})
	if err == nil {
		session.close()
		t.Fatal("startSession opened a workdir that already held a journal")
	}
	if !strings.Contains(err.Error(), "already holds a journal") {
		t.Errorf("error = %v, want a refusal naming the existing journal", err)
	}
	// And it left that journal exactly as it found it.
	content, readErr := os.ReadFile(existing)
	if readErr != nil || string(content) != "not really a journal" {
		t.Errorf("the pre-existing journal is now %q (err %v), want it untouched", content, readErr)
	}
}

// TestSessionHonorsFlipBin pins the other half of that isolation: this
// package's tests run under the suite's documented `FLIP_BIN=../bin/flip go
// test ./...`, and a launcher that ignored it would rebuild over the very
// binary the caller (or CI) had just built and asked it to use.
func TestSessionHonorsFlipBin(t *testing.T) {
	root, err := findRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	// Build it once here so the assertion is about which binary is USED, not
	// about whether one exists.
	bin, err := buildFlip(root, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLIP_BIN", bin)

	session, err := startSession(options{Log: io.Discard})
	if err != nil {
		t.Fatalf("startSession with FLIP_BIN set: %v", err)
	}
	t.Cleanup(session.close)
	if session.FlipBin != bin {
		t.Errorf("ran %s, want the FLIP_BIN binary %s", session.FlipBin, bin)
	}

	// A multi-word FLIP_BIN is refused rather than misused: a runner resolves
	// its module from the working directory, which here is a throwaway workdir
	// outside the module, and has no executable beside which to find web/dist.
	t.Setenv("FLIP_BIN", "go run ./cmd/flip")
	if runner, err := startSession(options{Log: io.Discard}); err == nil {
		runner.close()
		t.Error("startSession accepted a multi-word FLIP_BIN")
	} else if !strings.Contains(err.Error(), "multi-word") {
		t.Errorf("error = %v, want a refusal naming the multi-word command", err)
	}
}

// registerThrough submits one registration, CSRF token and all.
func registerThrough(t *testing.T, client *http.Client, baseURL, email string) {
	t.Helper()
	csrfResp, err := client.Get(baseURL + "/api/auth/csrf")
	if err != nil {
		t.Fatalf("GET /api/auth/csrf: %v", err)
	}
	var csrf struct {
		Token string `json:"csrf_token"`
	}
	if err := json.NewDecoder(csrfResp.Body).Decode(&csrf); err != nil {
		t.Fatalf("decode the CSRF token: %v", err)
	}
	csrfResp.Body.Close()

	body, err := json.Marshal(map[string]string{
		"email": email, "password": "qa launcher horse battery staple", "display_name": "QA Launcher",
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/auth/register", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", csrf.Token)
	req.Header.Set("Referer", baseURL+"/register")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /api/auth/register: %v", err)
	}
	if got := readAll(t, resp); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/auth/register = %d, want 202: %s", resp.StatusCode, got)
	}
}

// waitForCapturedLink blocks until follow() has printed a message addressed
// to email and returns the link it carried.
func waitForCapturedLink(t *testing.T, tail *hermetic.LockedBuffer, email string) string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		printed := tail.String()
		if strings.Contains(printed, email) {
			for _, field := range strings.Fields(printed) {
				if strings.HasPrefix(field, "https://") && strings.Contains(field, "/verify-email#") {
					return field
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no captured message for %s appeared in the launcher's output:\n%s", email, tail.String())
	return ""
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the response body: %v", err)
	}
	return string(body)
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

func TestSessionPortZeroRecoversWhenAnotherProcessClaimsItsPort(t *testing.T) {
	var squatter net.Listener
	chosen := 0
	choosePort := func(host string) (string, error) {
		chosen++
		if chosen == 1 {
			var err error
			squatter, err = net.Listen("tcp", net.JoinHostPort(host, "0"))
			if err != nil {
				return "", err
			}
			_, port, err := net.SplitHostPort(squatter.Addr().String())
			return port, err
		}
		return freePortOn(host)
	}

	session, err := startSessionWithPort(options{Addr: "127.0.0.1:0", Log: io.Discard}, choosePort)
	if squatter != nil {
		t.Cleanup(func() { _ = squatter.Close() })
	}
	if err != nil {
		t.Fatalf("startSession after the first port was claimed: %v", err)
	}
	t.Cleanup(session.close)
	if chosen < 2 {
		t.Fatalf("chose %d ports, want a fresh port after the collision", chosen)
	}
	if session.BaseURL == "https://"+squatter.Addr().String() {
		t.Fatalf("BaseURL = %q, still names the occupied port", session.BaseURL)
	}
	client, err := session.newClient()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Get(session.BaseURL + "/api/tax-config")
	if err != nil {
		t.Fatalf("GET the recovered deployment: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET the recovered deployment = %d, want 200", resp.StatusCode)
	}
}
