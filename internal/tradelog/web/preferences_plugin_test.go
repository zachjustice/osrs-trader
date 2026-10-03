package web

// preferences_plugin_test.go covers issue #141: GET /api/preferences under
// PolicyBrowserOrPluginScope -- a verified Browser, or a Plugin bearer token
// whose canonical scope includes recommendations:read -- through
// SecureHandler. The handler is unchanged; what is under test is who the
// policy admits, that the Account comes only from the credential, and that
// PUT stays Browser-only.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

const (
	prefsPluginOwnerA = auth.UserID("d4d4d4d4-d4d4-4d4d-8d4d-d4d4d4d4d4d4")
	prefsPluginOwnerB = auth.UserID("e5e5e5e5-e5e5-4e5e-8e5e-e5e5e5e5e5e5")
)

func getPreferencesAsPlugin(s *Server, token, query string, body []byte) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodGet, "/api/preferences"+query, body, token))
	return rr
}

// preferencesPluginFixture is one verified Account with a preferences row and
// a Browser session, plus a Plugin credential per requested scope.
func preferencesPluginFixture(t *testing.T, s *Server, owner auth.UserID, email string, minProfit int64) *authClient {
	t.Helper()
	seedCredential(t, s.journalPath, owner, email, authTestPassword, "active", true)
	seedPreferences(t, s.journalPath, owner, minProfit, `[4151,2]`, `{"theme":"dark","timezone":"Europe/London"}`)
	return loginAs(t, s, email)
}

func TestPluginWithRecommendationsReadReadsItsOwnAccountsPreferences(t *testing.T) {
	s, _ := preferencesServer(t)
	clientA := preferencesPluginFixture(t, s, prefsPluginOwnerA, "prefs-plugin-a@example.com", 111)
	clientB := preferencesPluginFixture(t, s, prefsPluginOwnerB, "prefs-plugin-b@example.com", 222)
	tokenA := issuePluginBearer(t, s, clientA, "recommendations:read")
	tokenB := issuePluginBearer(t, s, clientB, "")

	browserA := clientA.do(http.MethodGet, "/api/preferences", nil, nil)
	pluginA := getPreferencesAsPlugin(s, tokenA, "", nil)
	if pluginA.Code != http.StatusOK || browserA.Code != http.StatusOK {
		t.Fatalf("Plugin GET = %d, Browser GET = %d: %s", pluginA.Code, browserA.Code, pluginA.Body.String())
	}
	if pluginA.Body.String() != browserA.Body.String() {
		t.Errorf("Plugin body =\n%s\nBrowser body =\n%s\nwant identical", pluginA.Body.String(), browserA.Body.String())
	}
	if !strings.Contains(pluginA.Body.String(), `"min_profit_per_slot":111`) ||
		!strings.Contains(pluginA.Body.String(), `"available_horizons":[15,60,120]`) {
		t.Errorf("Plugin A body = %s, want its own complete record", pluginA.Body.String())
	}
	if got := pluginA.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := pluginA.Header().Get("Vary"); got != "Cookie, Authorization" {
		t.Errorf("Vary = %q, want %q", got, "Cookie, Authorization")
	}

	// A full-scope credential for Account B sees B's record, never A's.
	pluginB := getPreferencesAsPlugin(s, tokenB, "", nil)
	if pluginB.Code != http.StatusOK || !strings.Contains(pluginB.Body.String(), `"min_profit_per_slot":222`) ||
		strings.Contains(pluginB.Body.String(), `"min_profit_per_slot":111`) {
		t.Errorf("Plugin B GET = %d %s, want only B's record", pluginB.Code, pluginB.Body.String())
	}
}

func TestPluginWithoutRecommendationsReadIsRefusedPreferences(t *testing.T) {
	s, _ := preferencesServer(t)
	client := preferencesPluginFixture(t, s, prefsPluginOwnerA, "prefs-plugin-scope@example.com", 111)
	// Canonical subset preserving protocol order, omitting recommendations:read.
	token := issuePluginBearer(t, s, client, "trades:read offers:write decisions:write")

	rr := getPreferencesAsPlugin(s, token, "", nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403: %s", rr.Code, rr.Body.String())
	}
	if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "insufficient_scope" {
		t.Errorf("code = %q, want insufficient_scope", got)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if strings.Contains(rr.Body.String(), "min_profit_per_slot") {
		t.Errorf("refused request carried preferences: %s", rr.Body.String())
	}
}

func TestPluginPreferencesRefusesMalformedUnknownAndMissingCredentials(t *testing.T) {
	s, _ := preferencesServer(t)
	preferencesPluginFixture(t, s, prefsPluginOwnerA, "prefs-plugin-bad@example.com", 111)
	for name, authorization := range map[string]string{
		"missing header":     "",
		"wrong scheme":       "Basic dXNlcjpwYXNz",
		"empty bearer":       "Bearer ",
		"short bearer":       "Bearer short",
		"unknown bearer":     "Bearer " + strings.Repeat("A", 43),
		"lowercase scheme":   "bearer " + strings.Repeat("A", 43),
		"bearer with spaces": "Bearer a b",
	} {
		t.Run(name, func(t *testing.T) {
			req := pluginRequest(http.MethodGet, "/api/preferences", nil, "")
			if authorization != "" {
				req.Header.Set("Authorization", authorization)
			}
			rr := httptest.NewRecorder()
			s.SecureHandler().ServeHTTP(rr, req)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401: %s", rr.Code, rr.Body.String())
			}
			if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "authentication_required" {
				t.Errorf("code = %q, want authentication_required", got)
			}
			if strings.Contains(rr.Body.String(), "min_profit_per_slot") {
				t.Errorf("refused request carried preferences: %s", rr.Body.String())
			}
		})
	}
}

func TestPluginPreferencesRevocationTakesEffectOnTheVeryNextRequest(t *testing.T) {
	for _, tc := range []struct{ name, revoke string }{
		{"session", `UPDATE plugin_sessions SET revoked_at_ms = 1 WHERE user_id = ?`},
		{"device", `UPDATE plugin_devices SET revoked_at_ms = 1 WHERE user_id = ?`},
		{"account", `UPDATE users SET status = 'deactivated' WHERE user_id = ?`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := preferencesServer(t)
			client := preferencesPluginFixture(t, s, prefsPluginOwnerA, "prefs-plugin-revoke@example.com", 111)
			token := issuePluginBearer(t, s, client, "recommendations:read")

			if rr := getPreferencesAsPlugin(s, token, "", nil); rr.Code != http.StatusOK {
				t.Fatalf("before revocation = %d: %s", rr.Code, rr.Body.String())
			}
			if _, err := openJournalFile(t, s.journalPath).Exec(tc.revoke, string(prefsPluginOwnerA)); err != nil {
				t.Fatalf("revoke: %v", err)
			}
			rr := getPreferencesAsPlugin(s, token, "", nil)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("after revocation = %d, want 401: %s", rr.Code, rr.Body.String())
			}
			if strings.Contains(rr.Body.String(), "min_profit_per_slot") {
				t.Errorf("revoked request carried preferences: %s", rr.Body.String())
			}
		})
	}
}

func TestPluginPreferencesCombinedWithCookieIsAmbiguous(t *testing.T) {
	s, _ := preferencesServer(t)
	client := preferencesPluginFixture(t, s, prefsPluginOwnerA, "prefs-plugin-both@example.com", 111)
	token := issuePluginBearer(t, s, client, "recommendations:read")
	cookie, ok := client.sessionCookie()
	if !ok {
		t.Fatal("no Browser session cookie after login")
	}

	for name, bearer := range map[string]string{"valid bearer": token, "garbage bearer": "garbage"} {
		t.Run(name, func(t *testing.T) {
			req := pluginRequest(http.MethodGet, "/api/preferences", nil, bearer)
			req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
			rr := httptest.NewRecorder()
			s.SecureHandler().ServeHTTP(rr, req)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rr.Code, rr.Body.String())
			}
			if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "ambiguous_credentials" {
				t.Errorf("code = %q, want ambiguous_credentials", got)
			}
			if strings.Contains(rr.Body.String(), "min_profit_per_slot") {
				t.Errorf("ambiguous request carried preferences: %s", rr.Body.String())
			}
		})
	}
}

func TestPluginPreferencesAcceptsNoQueryOrBody(t *testing.T) {
	s, _ := preferencesServer(t)
	client := preferencesPluginFixture(t, s, prefsPluginOwnerA, "prefs-plugin-input@example.com", 111)
	token := issuePluginBearer(t, s, client, "recommendations:read")

	if rr := getPreferencesAsPlugin(s, token, "?user_id="+string(prefsPluginOwnerB), nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("query = %d, want 422", rr.Code)
	}
	if rr := getPreferencesAsPlugin(s, token, "", []byte(`{}`)); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("body = %d, want 422", rr.Code)
	}
}

// TestPluginBearerCannotWritePreferences: PUT stays verified-Browser-plus-CSRF
// only, even for a credential holding every scope.
func TestPluginBearerCannotWritePreferences(t *testing.T) {
	s, _ := preferencesServer(t)
	client := preferencesPluginFixture(t, s, prefsPluginOwnerA, "prefs-plugin-put@example.com", 111)
	token := issuePluginBearer(t, s, client, "")
	before := client.do(http.MethodGet, "/api/preferences", nil, nil).Body.String()

	body := `{"default_horizon_minutes":60,"members":true,"blacklist_ids":[],"min_profit_per_slot":999,` +
		`"min_net_margin":0.5,"display":{"theme":"light","timezone":"UTC"},` +
		`"notifications":{"fills":true,"sound":true},"version":3}`
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodPut, "/api/preferences", []byte(body), token))
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("Plugin PUT = %d, want 401: %s", rr.Code, rr.Body.String())
	}
	if after := client.do(http.MethodGet, "/api/preferences", nil, nil).Body.String(); after != before {
		t.Errorf("preferences changed by a denied Plugin PUT:\n%s\nwas\n%s", after, before)
	}
}

// TestBrowserOrPluginScopeRouteWithoutRecordedScopeFailsClosed: a corrupted
// registry entry must not turn the scoped route into any-live-session.
func TestBrowserOrPluginScopeRouteWithoutRecordedScopeFailsClosed(t *testing.T) {
	s, _ := preferencesServer(t)
	client := preferencesPluginFixture(t, s, prefsPluginOwnerA, "prefs-plugin-noscope@example.com", 111)
	token := issuePluginBearer(t, s, client, "recommendations:read")

	delete(s.pluginScopes, "GET /api/preferences")
	if rr := getPreferencesAsPlugin(s, token, "", nil); rr.Code != http.StatusInternalServerError {
		t.Errorf("Plugin = %d, want 500 fail-closed: %s", rr.Code, rr.Body.String())
	}
	if rr := client.do(http.MethodGet, "/api/preferences", nil, nil); rr.Code != http.StatusInternalServerError {
		t.Errorf("Browser = %d, want 500 fail-closed: %s", rr.Code, rr.Body.String())
	}
}

func TestRegisterRefusesAScopelessBrowserOrPluginScopeRoute(t *testing.T) {
	s := secureTestServer(t)
	defer func() {
		if recover() == nil {
			t.Error("register accepted PolicyBrowserOrPluginScope without a scope")
		}
	}()
	s.register("GET /api/never", PolicyBrowserOrPluginScope, func(http.ResponseWriter, *http.Request) {})
}
