package harness

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness/hermetic"
)

func TestWebReadinessRejectsAnotherDeployment(t *testing.T) {
	// Model another compiled server winning the gap between releasing a free
	// port and the intended child binding it. Forwarding tests configure
	// precisely this kind of origin, different from the actual listener.
	addr := FreeLoopbackAddr(t)
	foreign := NewWorkdir(t).StartWebAloneAt(t, addr, map[string]string{
		"FLIP_WEB_ORIGIN": "https://forwarded.example.com",
	})
	response, err := foreign.Client.Post(foreign.BaseURL+"/api/auth/register", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), `"code":"origin_mismatch"`) {
		t.Fatalf("registration against the foreign listener = %d: %s (%v)", response.StatusCode, body, err)
	}

	intended := NewWorkdir(t)
	full := ValidWebEnv(t, intended.Dir, addr)
	env := intended.Env(OfflineAPIBase, 0)
	for k, v := range full {
		env = replaceEnv(env, k, v)
	}
	probe, err := newWebReadiness(foreign.BaseURL, full["FLIP_WEB_ORIGIN"], full["FLIP_WEB_TLS_CERT_FILE"])
	if err != nil {
		t.Fatal(err)
	}
	proc, err := hermetic.StartWeb(hermetic.WebOptions{
		Argv:  append(append([]string{}, flipBin()...), "web"),
		Dir:   intended.Dir,
		Env:   env,
		Ready: probe.check,
	})
	if err == nil {
		proc.Stop()
		t.Fatal("reported ready using another deployment's HTTPS response")
	}
	for _, want := range []string{
		"foreign responder_certificate_sha256=", "exit status 1", "bind: address already in use",
		"configured_origin=" + foreign.BaseURL, "effective_origin=" + foreign.BaseURL,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("startup failure = %v, want %q", err, want)
		}
	}
}
