package e2e

import (
	"bytes"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// The Java half uses PluginSession, its real OkHttp adapters and its private
// SavedConnections file. This side owns the compiled flip web process, Browser
// approval and restart clock so both production transports meet in CI.
func TestCompiledWebPluginSessionTransport(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	w := seedPreviewWorkdir(t)
	clock := harness.NewMutableClock(t, w, 0)
	env := map[string]string{"FLIP_NOW": clock.EnvValue()}
	addr := harness.FreeLoopbackAddr(t)
	proc := w.StartWebAt(t, addr, env)
	initial := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA, clientID: "flip-runelite-persistent"})
	if initial.ExpiresIn != 3600 {
		t.Fatalf("initial access lifetime = %d, want one hour", initial.ExpiresIn)
	}
	_, me := meAsPluginE2E(t, proc, initial.AccessToken)
	device := pluginDeviceIDFromMe(t, me)
	exchange := filepath.Join(w.Dir, "plugin-integration")
	if err := os.Mkdir(exchange, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("./gradlew", "test", "--tests", "com.flipcopilot.auth.CompiledWebSessionTest", "--no-daemon", "--rerun-tasks")
	cmd.Dir = filepath.Join(root, "runelite-plugin")
	cmd.Env = append(os.Environ(),
		"FLIP_COMPILED_SESSION_DIR="+exchange,
		"FLIP_COMPILED_SESSION_ORIGIN="+proc.BaseURL,
		"FLIP_COMPILED_SESSION_DEVICE="+device,
		"FLIP_COMPILED_SESSION_REFRESH="+initial.RefreshToken)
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

	wait("saved")
	proc.Stop()
	clock.Set(t, 3600)
	proc = w.StartWebAt(t, addr, env)
	signal("restarted", "")
	pending := strings.Split(strings.TrimSpace(wait("pending")), "\n")
	if len(pending) != 2 {
		t.Fatalf("Plugin pending operation has %d fields, want 2", len(pending))
	}
	form := refreshTokenForm(pending[0], pending[1])
	form.Set("client_id", "flip-runelite-persistent")
	status, body, _ := exchangeToken(t, independentWebClient(t), proc.BaseURL, form)
	if status != http.StatusOK {
		t.Fatalf("committed refresh = %d: %s", status, body)
	}
	lost := strictTokenAnswer(t, body)
	if lost.ExpiresIn != 3600 {
		t.Fatalf("committed refresh lifetime = %d, want one hour", lost.ExpiresIn)
	}
	proc.Stop()
	clock.Set(t, 7200)
	proc = w.StartWebAt(t, addr, env)
	signal("committed", lost.RefreshToken)
	loggedOut := strings.TrimSpace(wait("logged-out"))
	form = refreshTokenForm(loggedOut, newE2ERefreshRequestID(t))
	form.Set("client_id", "flip-runelite-persistent")
	status, body, _ = exchangeToken(t, independentWebClient(t), proc.BaseURL, form)
	assertInvalidGrant(t, status, body)
	signal("revoked", "")
	replacement := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA, clientID: "flip-runelite-persistent", deviceID: device})
	_, me = meAsPluginE2E(t, proc, replacement.AccessToken)
	signal("reconnected", pluginDeviceIDFromMe(t, me)+"\n"+replacement.RefreshToken+"\n")
	wait("done")
	if err := <-done; err != nil {
		t.Fatalf("Plugin integration: %v\n%s", err, output.String())
	}
}
