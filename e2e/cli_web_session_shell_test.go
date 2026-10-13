package e2e

// Issue #184: the server behavior the routed, authenticated web client
// relies on, against the compiled `flip web` over real HTTPS -- and the
// producer of web/tests/fixtures/session-responses.json, which
// web/tests/session.pw.js imports instead of hand-written literals
// (page_fixtures_test.go). Regenerate the file with
//
//	cd e2e && go test . -run TestWebSessionShell -update
//
// What the client needs from the server, pinned here:
//   - GET /api/me tells anonymous (401), pending, and verified apart, and
//     names the Account by a stable user id;
//   - a CSRF failure is its own 403 code, distinct from any other forbidden,
//     and changes nothing, so one retry with a fresh token is safe;
//   - logout is a CSRF-protected 204 after which /api/me is 401;
//   - protected page shells enforce sign-in on direct navigation, while a
//     pending Account can load the workspace shell and receive client-side
//     verification guidance;
//   - an unknown page path is the app shell as a 404, while an unknown
//     /api path stays a JSON error whatever the request accepts.
//
// The Accounts are seeded with fixed ids, so nothing but the CSRF token
// varies between runs. The verified Account's display name is markup on
// purpose: the Playwright suite renders this live value and asserts it
// stays text.

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	sessionShellVerifiedID    = "18418418-4184-4184-8184-184184184184"
	sessionShellVerifiedEmail = "ledger@example.com"
	sessionShellVerifiedName  = `Ledger <b onmouseover=alert(1)>Operator</b>`
	sessionShellOtherID       = "18518518-5185-4185-8185-185185185185"
	sessionShellOtherEmail    = "second@example.com"
	sessionShellOtherName     = "Second Operator"
	sessionShellPendingID     = "18618618-6186-4186-8186-186186186186"
	sessionShellPendingEmail  = "pending-shell@example.com"
	sessionShellPendingName   = "Pending Operator"
)

// sessionShellRequest sends one browser request through client. accept is
// the request's Accept header; csrf, when not empty, its X-CSRF-Token.
func sessionShellRequest(t *testing.T, client *http.Client, method, target, accept, csrf string, body []byte) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(method, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	// gorilla/csrf checks a same-origin Referer under TLS, as a browser sends.
	req.Header.Set("Referer", target)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	return resp.StatusCode, resp.Header, readAndClose(t, resp)
}

func TestWebSessionShellServesWhatTheAuthenticatedClientRelyOn(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.SeedUsers(t, []harness.User{
		{UserID: sessionShellVerifiedID, Email: sessionShellVerifiedEmail, DisplayName: sessionShellVerifiedName, Status: "active", Role: "user", CreatedAtMs: 1_700_000_000_000, UpdatedAtMs: 1_700_000_000_000},
		{UserID: sessionShellOtherID, Email: sessionShellOtherEmail, DisplayName: sessionShellOtherName, Status: "active", Role: "user", CreatedAtMs: 1_700_000_000_000, UpdatedAtMs: 1_700_000_000_000},
		{UserID: sessionShellPendingID, Email: sessionShellPendingEmail, DisplayName: sessionShellPendingName, Status: "pending", Role: "user", CreatedAtMs: 1_700_000_000_000, UpdatedAtMs: 1_700_000_000_000},
	})
	for _, id := range []string{sessionShellVerifiedID, sessionShellOtherID, sessionShellPendingID} {
		w.SeedPasswordCredential(t, id, loginFixtureHash, 1_700_000_000_000)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE users SET email_verified_at_ms = 1700000000000 WHERE user_id IN (?, ?)`, sessionShellVerifiedID, sessionShellOtherID); err != nil {
		t.Fatal(err)
	}
	db.Close()
	proc := w.StartWeb(t, nil)
	live := newPageFixtures("session-responses.json", map[string]string{"csrf_token": "fixture-csrf-token"})

	const html = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	const data = "application/json"
	browser := independentWebClient(t)
	get := func(path, accept string) (int, http.Header, string) {
		t.Helper()
		return sessionShellRequest(t, browser, http.MethodGet, proc.BaseURL+path, accept, "", nil)
	}
	post := func(path, csrf string, body []byte) (int, string) {
		t.Helper()
		status, _, got := sessionShellRequest(t, browser, http.MethodPost, proc.BaseURL+path, data, csrf, body)
		return status, got
	}
	login := func(email, password string) (int, string) {
		t.Helper()
		return post("/api/auth/login", e2eCSRFToken(t, browser, proc.BaseURL),
			[]byte(`{"email":"`+email+`","password":"`+password+`"}`))
	}
	requireMe := func(name string, wantStatus int, want string) {
		t.Helper()
		status, _, body := get("/api/me", data)
		if status != wantStatus || !strings.Contains(body, want) {
			t.Fatalf("%s: GET /api/me = %d %s, want %d containing %s", name, status, body, wantStatus, want)
		}
		if name != "" {
			live.record(t, name, status, body)
		}
	}
	requirePage := func(who, path string, wantStatus int) string {
		t.Helper()
		status, header, body := get(path, html)
		if status != wantStatus {
			t.Fatalf("%s navigate %s = %d, want %d: %s", who, path, status, wantStatus, body)
		}
		if status == http.StatusOK && !strings.Contains(body, `id="root"`) {
			t.Fatalf("%s navigate %s is not the app shell: %s", who, path, body)
		}
		return header.Get("Location")
	}

	// -- anonymous: nothing personal, and protected pages go to sign-in ------
	requireMe("me_anonymous", http.StatusUnauthorized, `"code":"authentication_required"`)
	requirePage("anonymous", "/", http.StatusOK)
	for path, want := range map[string]string{
		"/account?tab=profile":       "/login?return_to=%2Faccount%3Ftab%3Dprofile",
		"/account/identity":          "/login?return_to=%2Faccount%2Fidentity",
		"/account/sessions":          "/login?return_to=%2Faccount%2Fsessions",
		"/account/devices":           "/login?return_to=%2Faccount%2Fdevices",
		"/settings":                  "/login?return_to=%2Fsettings",
		"/authorize?request_id=abc1": "/login?return_to=%2Fauthorize%3Frequest_id%3Dabc1",
	} {
		if got := requirePage("anonymous", path, http.StatusSeeOther); got != want {
			t.Errorf("anonymous navigate %s Location = %q, want %q", path, got, want)
		}
	}

	// -- unknown paths: the app's not-found view, never for an API path ------
	for _, path := range []string{"/no-such-page", "/account/no-such-tab"} {
		status, _, body := get(path, html)
		if status != http.StatusNotFound || !strings.Contains(body, `id="root"`) {
			t.Errorf("navigate unknown page %s = %d, want the app shell as a 404: %s", path, status, body)
		}
	}
	for _, accept := range []string{html, data} {
		status, header, body := get("/api/no-such-route", accept)
		if strings.Contains(body, `id="root"`) || !strings.HasPrefix(header.Get("Content-Type"), "application/json") ||
			!strings.Contains(body, `"code":"authentication_required"`) {
			t.Errorf("unknown API path (Accept %s) = %d %q %s, want a JSON error and never the shell", accept, status, header.Get("Content-Type"), body)
		}
	}

	// -- CSRF: its own code, and a rejected mutation changes nothing ---------
	status, _, body := get("/api/auth/csrf", data)
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/csrf = %d: %s", status, body)
	}
	live.record(t, "csrf", status, body)
	status, body = post("/api/auth/login", "forged-token", []byte(`{"email":"`+sessionShellVerifiedEmail+`","password":"`+loginFixturePassword+`"}`))
	if status != http.StatusForbidden || !strings.Contains(body, `"code":"csrf_invalid"`) {
		t.Fatalf("forged-CSRF login = %d %s, want 403 csrf_invalid", status, body)
	}
	live.record(t, "csrf_rejected", status, body)
	requireMe("", http.StatusUnauthorized, `"code":"authentication_required"`)

	status, body = login(sessionShellVerifiedEmail, "not the password at all")
	if status != http.StatusUnauthorized || !strings.Contains(body, `"code":"invalid_credentials"`) {
		t.Fatalf("wrong-password login = %d %s, want 401 invalid_credentials", status, body)
	}
	live.record(t, "login_invalid", status, body)

	// -- verified: every protected page, and /api/me names the Account -------
	status, body = login(sessionShellVerifiedEmail, loginFixturePassword)
	if status != http.StatusOK {
		t.Fatalf("verified login = %d: %s", status, body)
	}
	live.record(t, "login", status, body)
	requireMe("me", http.StatusOK, `"user_id":"`+sessionShellVerifiedID+`"`)
	for _, path := range []string{"/", "/account", "/account/identity", "/account/sessions", "/account/devices", "/settings"} {
		requirePage("verified", path, http.StatusOK)
	}

	// -- logout: CSRF-protected, then the session is gone --------------------
	if status, body = post("/api/auth/logout", "", nil); status != http.StatusForbidden || !strings.Contains(body, `"code":"csrf_invalid"`) {
		t.Fatalf("logout without CSRF = %d %s, want 403 csrf_invalid", status, body)
	}
	requireMe("", http.StatusOK, `"user_id":"`+sessionShellVerifiedID+`"`)
	status, body = post("/api/auth/logout", e2eCSRFToken(t, browser, proc.BaseURL), nil)
	if status != http.StatusNoContent || body != "" {
		t.Fatalf("logout = %d %q, want an empty 204", status, body)
	}
	live.record(t, "logout", status, body)
	requireMe("", http.StatusUnauthorized, `"code":"authentication_required"`)
	requirePage("signed-out", "/account", http.StatusSeeOther)

	// -- a different Account in the same browser has a different user id -----
	if status, body = login(sessionShellOtherEmail, loginFixturePassword); status != http.StatusOK {
		t.Fatalf("second login = %d: %s", status, body)
	}
	requireMe("me_other", http.StatusOK, `"user_id":"`+sessionShellOtherID+`"`)
	if status, body = post("/api/auth/logout", e2eCSRFToken(t, browser, proc.BaseURL), nil); status != http.StatusNoContent {
		t.Fatalf("second logout = %d: %s", status, body)
	}

	// -- pending: all Browser shells load; personal APIs stay verified-only ---
	status, body = login(sessionShellPendingEmail, loginFixturePassword)
	if status != http.StatusOK {
		t.Fatalf("pending login = %d: %s", status, body)
	}
	live.record(t, "login_pending", status, body)
	requireMe("me_pending", http.StatusOK, `"status":"pending"`)
	for _, path := range []string{"/account", "/account/identity", "/account/sessions", "/account/devices", "/settings"} {
		requirePage("pending", path, http.StatusOK)
	}
	status, _, body = get("/", html)
	if status != http.StatusOK || !strings.Contains(body, `id="root"`) {
		t.Fatalf("pending navigate / = %d %s, want public Home shell", status, body)
	}

	live.require(t)
}
