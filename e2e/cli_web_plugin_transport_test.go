package e2e

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// The Java half uses PluginSession, its real OkHttp adapters and its private
// SavedConnections file. This side owns the compiled flip web process, Browser
// approval and restart clock so both production transports meet in CI.
func TestCompiledWebPluginSessionTransport(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	w := seedPreviewPortfolioWorkdir(t)
	clock := harness.NewMutableClock(t, w, 0)
	env := map[string]string{"FLIP_NOW": clock.EnvValue()}
	addr := harness.FreeLoopbackAddr(t)
	proc := w.StartWebAt(t, addr, env)
	browser := followingWebClient(t)
	loginPluginBrowser(t, proc, browser)
	exchange := filepath.Join(w.Dir, "plugin-integration")
	if err := os.Mkdir(exchange, 0o700); err != nil {
		t.Fatal(err)
	}
	// Force the test to use this server and exchange even on a warm build.
	// Recompiling unchanged dependencies can consume the entire handshake deadline.
	cmd := exec.Command("./gradlew", "test", "--tests", "com.qualityflippingalgorithm.auth.CompiledWebSessionTest", "--rerun", "--no-daemon")
	cmd.Dir = filepath.Join(root, "runelite-plugin")
	cmd.Env = append(os.Environ(),
		"FLIP_COMPILED_SESSION_DIR="+exchange,
		"FLIP_COMPILED_SESSION_ORIGIN="+proc.BaseURL,
		"FLIP_COMPILED_SESSION_CHARACTER_ID="+harness.CharacterOf(previewOwnerA))
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start Plugin integration test: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			<-done
		}
	})

	wait := func(name string) string {
		t.Helper()
		path := filepath.Join(exchange, name)
		deadline := time.Now().Add(90 * time.Second)
		for time.Now().Before(deadline) {
			body, err := os.ReadFile(path)
			if err == nil {
				return string(body)
			}
			if !os.IsNotExist(err) {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				t.Fatalf("Plugin integration exited before %s: %v\n%s", name, err, output.String())
			default:
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("Plugin integration did not reach %s\n%s", name, output.String())
		return ""
	}
	signal := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(exchange, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	approveCompiledPluginConnect(t, proc, browser, wait("authorize-1"))
	signal("approved-1", "")
	wait("saved")
	proc.Stop()
	clock.Set(t, 3600)
	proc = w.StartWebAt(t, addr, env)
	signal("restarted-1", "")
	if pending := strings.TrimSpace(wait("lost")); pending == "" {
		t.Fatal("Plugin did not retain a pending refresh request ID")
	}
	proc.Stop()
	clock.Set(t, 7200)
	proc = w.StartWebAt(t, addr, env)
	signal("restarted-2", "")
	loggedOut := strings.TrimSpace(wait("logged-out"))
	form := refreshTokenForm(loggedOut, newE2ERefreshRequestID(t))
	form.Set("client_id", "flip-runelite")
	status, body, _ := exchangeToken(t, independentWebClient(t), proc.BaseURL, form)
	assertInvalidGrant(t, status, body)
	signal("revoked", "")
	loginPluginBrowser(t, proc, browser)
	approveCompiledPluginConnect(t, proc, browser, wait("authorize-2"))
	signal("approved-2", "")
	wait("done")
	if err := <-done; err != nil {
		t.Fatalf("Plugin integration: %v\n%s", err, output.String())
	}
}

func loginPluginBrowser(t *testing.T, proc *harness.WebProcess, browser *http.Client) {
	t.Helper()
	resp := e2eLoginClient(t, browser, proc.BaseURL, previewMailA, loginFixturePassword)
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Plugin approval Browser login = %d: %s", resp.StatusCode, body)
	}
}

// The Plugin supplies the exact authorization URL and owns the callback
// listener. Go only plays the signed-in Browser that approves the request.
func approveCompiledPluginConnect(t *testing.T, proc *harness.WebProcess, browser *http.Client, rawURL string) {
	t.Helper()
	opened, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		t.Fatal(err)
	}
	if opened.Scheme+"://"+opened.Host != proc.BaseURL || opened.Path != "/api/auth/authorize" || opened.Query().Get("client_id") != "flip-runelite" {
		t.Fatalf("unexpected Plugin authorization URL: %s", rawURL)
	}
	status, body := authorizeAt(t, browser, proc.BaseURL, opened.RawQuery)
	if status != http.StatusOK {
		t.Fatalf("GET Plugin authorization URL = %d: %s", status, body)
	}
	var created authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	resp := e2ePostJSON(t, browser, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(created.RequestID))
	captured := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(captured, "Return to RuneLite") {
		t.Fatalf("Plugin callback = %d %q, want the listener success page", resp.StatusCode, captured)
	}
}
