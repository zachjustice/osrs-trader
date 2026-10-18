package e2e

// A Plugin holding recommendations:read reads Personal
// preferences through GET /api/preferences, driven against the compiled
// `flip web` binary over real HTTPS. It reuses cli_web_preferences_test.go's seeded workdir (two
// verified Accounts with deliberately different records) so a bearer read
// that lost its Account, or served the wrong one, returns the wrong numbers.

import (
	"net/http"
	"strings"
	"testing"
)

// getPreferencesWithBearer reads GET /api/preferences presenting only token,
// through client (which may carry a cookie jar when a test wants the
// both-credentials case).
func getPreferencesWithBearer(t *testing.T, client *http.Client, baseURL, token string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/preferences", nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /api/preferences (bearer): %v", err)
	}
	return resp, readAndClose(t, resp)
}

func TestWebPluginWithRecommendationsReadReadsItsOwnAccountsPreferences(t *testing.T) {
	t.Parallel()
	w := seedPreferencesWorkdir(t)
	proc := w.StartWeb(t, nil)

	for _, tc := range []struct{ email, want string }{
		{prefsEmailA, prefsBodyA},
		{prefsEmailB, prefsBodyB},
	} {
		browser := followingWebClient(t)
		if resp := e2eLoginClient(t, browser, proc.BaseURL, tc.email, loginFixturePassword); resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", tc.email, resp.StatusCode, readAndClose(t, resp))
		} else {
			readAndClose(t, resp)
		}
		_, browserRaw := getPreferences(t, browser, proc.BaseURL, "", "")
		token := issuePluginBearerFrom(t, proc, browser, pluginBearerRequest{email: tc.email, scope: "recommendations:read"})

		resp, raw := getPreferencesWithBearer(t, independentWebClient(t), proc.BaseURL, token)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s Plugin GET = %d: %s", tc.email, resp.StatusCode, raw)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s Cache-Control = %q, want no-store", tc.email, got)
		}
		if got := strings.TrimSpace(raw); got != tc.want {
			t.Errorf("%s Plugin body =\n%s\nwant\n%s", tc.email, got, tc.want)
		}
		if raw != browserRaw {
			t.Errorf("%s Plugin body differs from the Browser's:\n%s\n%s", tc.email, raw, browserRaw)
		}
		assertPreferencesJSONTypes(t, raw)
	}
}

func TestWebPluginWithoutRecommendationsReadIsRefusedPreferences(t *testing.T) {
	t.Parallel()
	w := seedPreferencesWorkdir(t)
	proc := w.StartWeb(t, nil)
	token := issuePluginBearer(t, proc, prefsEmailA, "trades:read offers:write decisions:write")

	resp, raw := getPreferencesWithBearer(t, independentWebClient(t), proc.BaseURL, token)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(raw, "insufficient_scope") {
		t.Fatalf("GET = %d, want 403 insufficient_scope: %s", resp.StatusCode, raw)
	}
	if strings.Contains(raw, "min_profit_per_slot") || strings.Contains(raw, "America/New_York") {
		t.Errorf("a refused request carried a preference record: %s", raw)
	}

	for name, bearer := range map[string]string{"no credential": "", "unknown token": strings.Repeat("A", 43), "short token": "short"} {
		resp, raw := getPreferencesWithBearer(t, independentWebClient(t), proc.BaseURL, bearer)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: GET = %d, want 401: %s", name, resp.StatusCode, raw)
		}
	}
}

// TestWebPluginPreferencesReadFollowsRevocationOnTheNextRequest revokes the
// credential through the real Browser routes, once as a Plugin session and
// once as a Linked device.
func TestWebPluginPreferencesReadFollowsRevocationOnTheNextRequest(t *testing.T) {
	t.Parallel()
	w := seedPreferencesWorkdir(t)
	proc := w.StartWeb(t, nil)
	browser := followingWebClient(t)
	if resp := e2eLoginClient(t, browser, proc.BaseURL, prefsEmailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	read := func(token string) int {
		resp, raw := getPreferencesWithBearer(t, independentWebClient(t), proc.BaseURL, token)
		if resp.StatusCode == http.StatusOK && strings.TrimSpace(raw) != prefsBodyA {
			t.Errorf("Plugin body = %s, want A's record", raw)
		}
		return resp.StatusCode
	}

	t.Run("session", func(t *testing.T) {
		token := issuePluginBearerFrom(t, proc, browser, pluginBearerRequest{email: prefsEmailA, scope: "recommendations:read"})
		if got := read(token); got != http.StatusOK {
			t.Fatalf("before revocation = %d, want 200", got)
		}
		_, sessions, _ := e2eListSessions(t, browser, proc.BaseURL)
		var pluginSession string
		for _, s := range sessions.Sessions {
			if s.Kind == "plugin" {
				pluginSession = s.ID
			}
		}
		if pluginSession == "" {
			t.Fatalf("sessions = %+v, want a plugin entry", sessions.Sessions)
		}
		resp := e2eDeleteSession(t, browser, proc.BaseURL, pluginSession)
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("delete session = %d: %s", resp.StatusCode, readAndClose(t, resp))
		}
		readAndClose(t, resp)
		if got := read(token); got != http.StatusUnauthorized {
			t.Errorf("after session revocation = %d, want 401", got)
		}
	})

	t.Run("device", func(t *testing.T) {
		token := issuePluginBearerFrom(t, proc, browser, pluginBearerRequest{email: prefsEmailA, scope: "recommendations:read"})
		if got := read(token); got != http.StatusOK {
			t.Fatalf("before revocation = %d, want 200", got)
		}
		status, me := meAsPluginE2E(t, proc, token)
		if status != http.StatusOK {
			t.Fatalf("GET /api/me = %d: %s", status, me)
		}
		resp := e2eDeleteDevice(t, browser, proc.BaseURL, pluginDeviceIDFromMe(t, me))
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("delete device = %d: %s", resp.StatusCode, readAndClose(t, resp))
		}
		readAndClose(t, resp)
		if got := read(token); got != http.StatusUnauthorized {
			t.Errorf("after device revocation = %d, want 401", got)
		}
	})
}

// TestWebPluginPreferencesRefusesBothCredentialsAndAnyWrite: a cookie plus a
// bearer is refused before either is inspected, and a Plugin holding every
// scope still cannot PUT.
func TestWebPluginPreferencesRefusesBothCredentialsAndAnyWrite(t *testing.T) {
	t.Parallel()
	w := seedPreferencesWorkdir(t)
	proc := w.StartWeb(t, nil)
	browser := followingWebClient(t)
	if resp := e2eLoginClient(t, browser, proc.BaseURL, prefsEmailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	token := issuePluginBearerFrom(t, proc, browser, pluginBearerRequest{email: prefsEmailA})

	resp, raw := getPreferencesWithBearer(t, browser, proc.BaseURL, token)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(raw, "ambiguous_credentials") {
		t.Fatalf("cookie + bearer GET = %d, want 400 ambiguous_credentials: %s", resp.StatusCode, raw)
	}

	req, err := http.NewRequest(http.MethodPut, proc.BaseURL+"/api/preferences", strings.NewReader(prefsPutBody("4")))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	putResp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatalf("PUT /api/preferences (bearer): %v", err)
	}
	if body := readAndClose(t, putResp); putResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("Plugin PUT = %d, want 401: %s", putResp.StatusCode, body)
	}
	if _, raw := getPreferences(t, browser, proc.BaseURL, "", ""); strings.TrimSpace(raw) != prefsBodyA {
		t.Errorf("record after a denied Plugin PUT = %s, want unchanged %s", raw, prefsBodyA)
	}
}
