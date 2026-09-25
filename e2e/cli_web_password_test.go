package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	passwordActiveUser   = "e7600000-0000-4000-8000-000000000001"
	passwordPendingUser  = "e7600000-0000-4000-8000-000000000002"
	passwordActiveEmail  = "password-active@example.com"
	passwordPendingEmail = "password-pending@example.com"
)

func passwordChangeBody(current, replacement string) []byte {
	body, _ := json.Marshal(map[string]string{"current_password": current, "new_password": replacement})
	return body
}

// assertProcessLogsNoSecrets checks the compiled flip web process's own
// stdout/stderr, not just an HTTP response body: a regression that logs a
// submitted password would still pass a response-body-only check.
//
// Call it only on a STOPPED process. harness.WebProcess.Stdout/Stderr read a
// strings.Builder that os/exec's copy goroutine writes concurrently, so against
// a live process this would both race that writer and pass vacuously -- the log
// line it exists to catch may not have been copied into the builder yet.
// WebProcess.Stop calls cmd.Wait, which joins those goroutines and completes
// both buffers; every other harness read of them happens after exit too.
func assertProcessLogsNoSecrets(t *testing.T, proc *harness.WebProcess, secrets ...string) {
	t.Helper()
	// A "no secret appeared" assertion over empty output proves nothing. Every
	// started process printed cmd/flip/web.go's "Serving on <addr>" line, so
	// seeing it is how this knows it is reading real captured output.
	if !strings.Contains(proc.Stdout(), "Serving on ") {
		t.Fatalf("flip web stdout does not contain its startup line, so a secret-free result would be vacuous; stdout:\n%s\nstderr:\n%s",
			proc.Stdout(), proc.Stderr())
	}
	for _, output := range []struct {
		name string
		text string
	}{
		{"stdout", proc.Stdout()},
		{"stderr", proc.Stderr()},
	} {
		for _, secret := range secrets {
			if strings.Contains(output.text, secret) {
				t.Errorf("flip web %s leaked a submitted password %q", output.name, secret)
			}
		}
	}
}

func TestWebPasswordChangeRevokesSessionsExpiresCookieAndSurvivesRestart(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, passwordActiveUser, passwordActiveEmail, "active", true)
	proc := w.StartWeb(t, nil)

	caller, other := independentWebClient(t), independentWebClient(t)
	for _, client := range []*http.Client{caller, other} {
		if resp := e2eLoginClient(t, client, proc.BaseURL, passwordActiveEmail, loginFixturePassword); resp.StatusCode != http.StatusOK {
			t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
		} else {
			readAndClose(t, resp)
		}
	}

	const replacement = "  a replacement password with spaces 😀  "
	resp := e2ePutJSON(t, caller, proc.BaseURL, "/api/me/password", passwordChangeBody(loginFixturePassword, replacement))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("password change = %d, want 204: %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", resp.Header.Get("Cache-Control"))
	}
	var expired bool
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "__Host-flip_session" && cookie.MaxAge < 0 {
			expired = true
		}
	}
	if !expired {
		t.Error("successful password change did not expire the caller's session cookie")
	}
	if response, err := other.Get(proc.BaseURL + "/api/me"); err != nil {
		t.Fatal(err)
	} else if body := readAndClose(t, response); response.StatusCode != http.StatusUnauthorized {
		t.Errorf("other session after password change = %d, want 401: %s", response.StatusCode, body)
	}
	if response := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, passwordActiveEmail, loginFixturePassword); response.StatusCode != http.StatusUnauthorized {
		t.Errorf("old password login = %d, want 401: %s", response.StatusCode, readAndClose(t, response))
	} else {
		readAndClose(t, response)
	}

	// Stopping before the assertion, not only before the restart: cmd.Wait has
	// then joined the output-copy goroutines, so the buffers this reads are
	// complete rather than whatever had been copied mid-request.
	first := proc
	first.Stop()
	assertProcessLogsNoSecrets(t, first, loginFixturePassword, replacement)

	proc = w.StartWeb(t, nil)
	if response := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, passwordActiveEmail, replacement); response.StatusCode != http.StatusOK {
		t.Errorf("replacement password after restart = %d, want 200: %s", response.StatusCode, readAndClose(t, response))
	} else {
		readAndClose(t, response)
	}
}

func TestWebPendingAccountCanChangePassword(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, passwordPendingUser, passwordPendingEmail, "pending", false)
	proc := w.StartWeb(t, nil)
	client := independentWebClient(t)
	if response := e2eLoginClient(t, client, proc.BaseURL, passwordPendingEmail, loginFixturePassword); response.StatusCode != http.StatusOK {
		t.Fatalf("pending login = %d: %s", response.StatusCode, readAndClose(t, response))
	} else {
		readAndClose(t, response)
	}
	if response := e2ePutJSON(t, client, proc.BaseURL, "/api/me/password", passwordChangeBody(loginFixturePassword, "pending replacement password")); response.StatusCode != http.StatusNoContent {
		t.Errorf("pending password change = %d, want 204: %s", response.StatusCode, readAndClose(t, response))
	} else {
		readAndClose(t, response)
	}
}

func TestWebPasswordChangePinsBoundariesWrongCurrentCSRFAndSamePassword(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	for _, fixture := range []struct{ id, email string }{
		{"e7600000-0000-4000-8000-000000000011", "password-fourteen@example.com"},
		{"e7600000-0000-4000-8000-000000000012", "password-fifteen@example.com"},
		{"e7600000-0000-4000-8000-000000000013", "password-128@example.com"},
		{"e7600000-0000-4000-8000-000000000014", "password-129@example.com"},
		{"e7600000-0000-4000-8000-000000000015", "password-safety@example.com"},
	} {
		seedLoginFixture(t, w, fixture.id, fixture.email, "active", true)
	}
	proc := w.StartWeb(t, nil)
	for _, tc := range []struct {
		email, replacement string
		want               int
	}{
		{"password-fourteen@example.com", strings.Repeat("a", 14), http.StatusUnprocessableEntity},
		{"password-fifteen@example.com", strings.Repeat("a", 15), http.StatusNoContent},
		{"password-128@example.com", strings.Repeat("a", 128), http.StatusNoContent},
		{"password-129@example.com", strings.Repeat("a", 129), http.StatusUnprocessableEntity},
	} {
		client := independentWebClient(t)
		if response := e2eLoginClient(t, client, proc.BaseURL, tc.email, loginFixturePassword); response.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", tc.email, response.StatusCode, readAndClose(t, response))
		} else {
			readAndClose(t, response)
		}
		response := e2ePutJSON(t, client, proc.BaseURL, "/api/me/password", passwordChangeBody(loginFixturePassword, tc.replacement))
		if body := readAndClose(t, response); response.StatusCode != tc.want {
			t.Errorf("%s password change = %d, want %d: %s", tc.email, response.StatusCode, tc.want, body)
		}
	}

	// The process-local login limiter deliberately caps five attempts by one
	// address. Start a fresh process for the independent safety cases below.
	proc.Stop()
	proc = w.StartWeb(t, nil)
	client := independentWebClient(t)
	if response := e2eLoginClient(t, client, proc.BaseURL, "password-safety@example.com", loginFixturePassword); response.StatusCode != http.StatusOK {
		t.Fatalf("safety login = %d: %s", response.StatusCode, readAndClose(t, response))
	} else {
		readAndClose(t, response)
	}
	const wrong = "definitely wrong current password"
	if response := e2ePutJSON(t, client, proc.BaseURL, "/api/me/password", passwordChangeBody(wrong, "new password is long enough")); response.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong current password = %d, want 401: %s", response.StatusCode, readAndClose(t, response))
	} else if body := readAndClose(t, response); strings.Contains(body, wrong) || strings.Contains(body, "new password is long enough") {
		t.Errorf("credential failure leaked a supplied secret: %s", body)
	}
	// The matching log-secrecy assertion runs at the end of this test, once
	// this process has been stopped and its output buffers are complete.
	// The same current password is intentionally a valid replacement and still
	// revokes this session; a fresh login proves the durable replacement.
	if response := e2ePutJSON(t, client, proc.BaseURL, "/api/me/password", passwordChangeBody(loginFixturePassword, loginFixturePassword)); response.StatusCode != http.StatusNoContent {
		t.Errorf("same-password change = %d, want 204: %s", response.StatusCode, readAndClose(t, response))
	} else {
		readAndClose(t, response)
	}
	if response, err := client.Get(proc.BaseURL + "/api/me"); err != nil {
		t.Fatal(err)
	} else if body := readAndClose(t, response); response.StatusCode != http.StatusUnauthorized {
		t.Errorf("same-password caller session after change = %d, want 401: %s", response.StatusCode, body)
	}
	if response := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, "password-safety@example.com", loginFixturePassword); response.StatusCode != http.StatusOK {
		t.Errorf("same replacement password login = %d, want 200: %s", response.StatusCode, readAndClose(t, response))
	} else {
		readAndClose(t, response)
	}

	csrfClient := independentWebClient(t)
	if response := e2eLoginClient(t, csrfClient, proc.BaseURL, "password-fourteen@example.com", loginFixturePassword); response.StatusCode != http.StatusOK {
		t.Fatalf("csrf login = %d: %s", response.StatusCode, readAndClose(t, response))
	} else {
		readAndClose(t, response)
	}
	request, err := http.NewRequest(http.MethodPut, proc.BaseURL+"/api/me/password", strings.NewReader(string(passwordChangeBody(loginFixturePassword, "new password is long enough"))))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if response, err := csrfClient.Do(request); err != nil {
		t.Fatal(err)
	} else if body := readAndClose(t, response); response.StatusCode != http.StatusForbidden {
		t.Errorf("missing CSRF token = %d, want 403: %s", response.StatusCode, body)
	}

	// Every request above submitted one of these two sentinels to this process.
	// Stop it first so cmd.Wait has flushed its output buffers -- see
	// assertProcessLogsNoSecrets.
	proc.Stop()
	assertProcessLogsNoSecrets(t, proc, wrong, "new password is long enough")
}
