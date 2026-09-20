package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// Issue #29 (T2): browser login, GET /api/me and logout with durable,
// cookie-backed sessions, exercised end to end through the compiled `flip
// web` server -- the same real-HTTPS-process boundary
// TestWebServesOnlyThePublicSurface already drives (e2e/cli_web_test.go).
//
// loginFixtureHash is a real Argon2id encoding internal/auth.HashPassword
// produced for loginFixturePassword. It is a fixed literal, not computed at
// test time, because e2e is a separate Go module (see e2e/go.mod) that
// deliberately does not depend on this repository's internal packages --
// these tests are black-box against the compiled binary, the same
// constraint every other e2e suite in this package follows. Regenerate it
// only if internal/auth's write profile ever changes (its own test suite
// would fail first).
const (
	loginFixturePassword = "correct horse battery staple e2e"
	loginFixtureHash     = "$argon2id$v=19$m=65536,t=3,p=1$sjpi2iULElI9GFPEOjO26g$PTkPR/9+e1EVco5D/T0BbA2u+vTWsXfq3w63Jw7KG1c"
)

// seedLoginFixture creates one Account with a real, verifiable credential
// and returns its id. verified controls email_verified_at_ms; status is the
// account's users.status.
func seedLoginFixture(t *testing.T, w *harness.Workdir, userID, email, status string, verified bool) {
	t.Helper()
	w.SeedUsers(t, []harness.User{{
		UserID: userID, Email: email, DisplayName: "Fixture",
		Status: status, Role: "user",
		CreatedAtMs: 1_700_000_000_000, UpdatedAtMs: 1_700_000_000_000,
	}})
	w.SeedPasswordCredential(t, userID, loginFixtureHash, 1_700_000_000_000)
	if verified {
		db := harness.OpenJournalDB(t, w.JournalPath())
		defer db.Close()
		if _, err := db.Exec(`UPDATE users SET email_verified_at_ms = 1700000000000 WHERE user_id = ?`, userID); err != nil {
			t.Fatalf("mark %s verified: %v", userID, err)
		}
	}
}

type e2eErrorBody struct {
	Detail string `json:"detail"`
	Code   string `json:"code"`
}

// e2eLogin performs GET /api/auth/csrf then POST /api/auth/login through
// proc.Client (whose cookie jar carries the CSRF and, on success, session
// cookies automatically for every later request against proc.BaseURL).
func e2eLogin(t *testing.T, proc *harness.WebProcess, email, password string) *http.Response {
	t.Helper()
	csrfResp, err := proc.Client.Get(proc.BaseURL + "/api/auth/csrf")
	if err != nil {
		t.Fatalf("GET /api/auth/csrf: %v", err)
	}
	var csrfBody struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.NewDecoder(csrfResp.Body).Decode(&csrfBody); err != nil {
		t.Fatalf("decode csrf response: %v", err)
	}
	csrfResp.Body.Close()

	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/login", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("build login request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", csrfBody.CSRFToken)
	req.Header.Set("Referer", proc.BaseURL+"/login")
	resp, err := proc.Client.Do(req)
	if err != nil {
		t.Fatalf("POST /api/auth/login: %v", err)
	}
	return resp
}

func e2ePostCSRF(t *testing.T, proc *harness.WebProcess, path string) *http.Response {
	t.Helper()
	csrfResp, err := proc.Client.Get(proc.BaseURL + "/api/auth/csrf")
	if err != nil {
		t.Fatalf("GET /api/auth/csrf: %v", err)
	}
	var csrfBody struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.NewDecoder(csrfResp.Body).Decode(&csrfBody); err != nil {
		t.Fatalf("decode csrf response: %v", err)
	}
	csrfResp.Body.Close()

	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+path, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("X-CSRF-Token", csrfBody.CSRFToken)
	req.Header.Set("Referer", proc.BaseURL+"/")
	resp, err := proc.Client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return resp
}

// TestWebLoginSetsAConformingSessionCookie exercises the full login success
// path over real HTTPS and pins every documented cookie attribute
// (schema.md step 03) at once.
func TestWebLoginSetsAConformingSessionCookie(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, "e0000000-0000-4000-8000-000000000001", "login@example.com", "active", true)
	proc := w.StartWeb(t, nil)

	resp := e2eLogin(t, proc, "login@example.com", loginFixturePassword)
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d, want 200: %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", resp.Header.Get("Cache-Control"))
	}

	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "__Host-flip_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatalf("no __Host-flip_session cookie in login response; headers: %v", resp.Header)
	}
	if !sessionCookie.Secure || !sessionCookie.HttpOnly {
		t.Errorf("session cookie = %+v, want Secure and HttpOnly", sessionCookie)
	}
	if sessionCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite = %v, want Lax", sessionCookie.SameSite)
	}
	if sessionCookie.Path != "/" {
		t.Errorf("Path = %q, want /", sessionCookie.Path)
	}
	if sessionCookie.Domain != "" {
		t.Errorf("Domain = %q, want empty (required for __Host-)", sessionCookie.Domain)
	}
	if contains(body, "password") || contains(body, loginFixturePassword) {
		t.Errorf("login response body leaked credential material: %s", body)
	}
}

// TestWebLoginFailuresAreIndistinguishable covers absent/wrong/disabled/
// deactivated accounts through the real process: all four must answer the
// identical 401 invalid_credentials, with no session cookie.
func TestWebLoginFailuresAreIndistinguishable(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, "e0000000-0000-4000-8000-000000000002", "wrongpw@example.com", "active", true)
	seedLoginFixture(t, w, "e0000000-0000-4000-8000-000000000003", "disabled@example.com", "disabled", true)
	seedLoginFixture(t, w, "e0000000-0000-4000-8000-000000000004", "deactivated@example.com", "deactivated", true)
	proc := w.StartWeb(t, nil)

	for _, tc := range []struct {
		name, email, password string
	}{
		{"absent account", "nobody@example.com", loginFixturePassword},
		{"wrong password", "wrongpw@example.com", "definitely the wrong password"},
		{"disabled account", "disabled@example.com", loginFixturePassword},
		{"deactivated account", "deactivated@example.com", loginFixturePassword},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := e2eLogin(t, proc, tc.email, tc.password)
			body := readAndClose(t, resp)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401: %s", resp.StatusCode, body)
			}
			var eb e2eErrorBody
			if err := json.Unmarshal([]byte(body), &eb); err != nil {
				t.Fatalf("decode error body: %v: %s", err, body)
			}
			if eb.Code != "invalid_credentials" {
				t.Errorf("code = %q, want invalid_credentials", eb.Code)
			}
			for _, c := range resp.Cookies() {
				if c.Name == "__Host-flip_session" {
					t.Error("a failed login set a session cookie")
				}
			}
		})
	}
}

// TestWebPendingAccountLoginMeLogout is the pending-Account slice of user
// story 17/18: valid credentials for a pending Account create a restricted
// session that can use /api/me and log out.
func TestWebPendingAccountLoginMeLogout(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, "e0000000-0000-4000-8000-000000000005", "pending@example.com", "pending", false)
	proc := w.StartWeb(t, nil)

	loginResp := e2eLogin(t, proc, "pending@example.com", loginFixturePassword)
	loginBody := readAndClose(t, loginResp)
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("pending login = %d, want 200: %s", loginResp.StatusCode, loginBody)
	}

	meResp, err := proc.Client.Get(proc.BaseURL + "/api/me")
	if err != nil {
		t.Fatalf("GET /api/me: %v", err)
	}
	meBody := readAndClose(t, meResp)
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/me = %d, want 200: %s", meResp.StatusCode, meBody)
	}
	if !contains(meBody, `"status":"pending"`) || !contains(meBody, `"auth_kind":"browser"`) {
		t.Errorf("me body = %s, want pending status and browser auth_kind", meBody)
	}

	logoutResp := e2ePostCSRF(t, proc, "/api/auth/logout")
	logoutBody := readAndClose(t, logoutResp)
	if logoutResp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout = %d, want 204: %s", logoutResp.StatusCode, logoutBody)
	}

	afterResp, err := proc.Client.Get(proc.BaseURL + "/api/me")
	if err != nil {
		t.Fatalf("GET /api/me after logout: %v", err)
	}
	afterBody := readAndClose(t, afterResp)
	if afterResp.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET /api/me after logout = %d, want 401: %s", afterResp.StatusCode, afterBody)
	}
}

// TestWebSessionSurvivesRestartWithinLifetime proves durability: a session
// created against one `flip web` process remains valid when a NEW process
// opens the SAME journal.db, matching schema.md step 03's "Active sessions
// remain valid across restart only within both limits."
func TestWebSessionSurvivesRestartWithinLifetime(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, "e0000000-0000-4000-8000-000000000006", "restart@example.com", "active", true)
	proc := w.StartWeb(t, nil)

	loginResp := e2eLogin(t, proc, "restart@example.com", loginFixturePassword)
	loginBody := readAndClose(t, loginResp)
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", loginResp.StatusCode, loginBody)
	}
	var sessionCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == "__Host-flip_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("no session cookie after login")
	}

	// Stop the first process (its journal.db is left on disk) and start a
	// second one over the same workdir/journal.
	proc.Stop()
	proc2 := w.StartWeb(t, nil)

	req, err := http.NewRequest(http.MethodGet, proc2.BaseURL+"/api/me", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: sessionCookie.Name, Value: sessionCookie.Value})
	resp, err := proc2.Client.Do(req)
	if err != nil {
		t.Fatalf("GET /api/me after restart: %v", err)
	}
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /api/me after restart = %d, want 200 (session must survive restart): %s", resp.StatusCode, body)
	}
}

// TestWebLoginWithoutCSRFIsForbidden proves the compiled server enforces
// gorilla/csrf on POST /api/auth/login, not just the package-level unit
// tests: no X-CSRF-Token and no CSRF cookie at all.
func TestWebLoginWithoutCSRFIsForbidden(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, "e0000000-0000-4000-8000-000000000007", "nocsrf@example.com", "active", true)
	proc := w.StartWeb(t, nil)

	body, _ := json.Marshal(map[string]string{"email": "nocsrf@example.com", "password": loginFixturePassword})
	resp, err := proc.Client.Post(proc.BaseURL+"/api/auth/login", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("POST /api/auth/login: %v", err)
	}
	got := readAndClose(t, resp)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403 without a CSRF token: %s", resp.StatusCode, got)
	}
}

// TestWebLoginRateLimitedByClientAddress drives six rapid login attempts
// through the real process boundary (so the real client-address resolution
// in security.go is what is under test, not a mock), and expects the sixth
// to be refused with 429 and Retry-After.
func TestWebLoginRateLimitedByClientAddress(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, "e0000000-0000-4000-8000-000000000008", "ratelimit@example.com", "active", true)
	proc := w.StartWeb(t, nil)

	var last *http.Response
	for i := 0; i < 6; i++ {
		if last != nil {
			last.Body.Close()
		}
		last = e2eLogin(t, proc, "ratelimit@example.com", "wrong password every time")
	}
	body := readAndClose(t, last)
	if last.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("6th rapid attempt = %d, want 429: %s", last.StatusCode, body)
	}
	if last.Header.Get("Retry-After") == "" {
		t.Error("429 response missing Retry-After")
	}
}

// maxActiveSessionsPerAccount mirrors internal/journal.MaxActiveSessionsPerAccount.
// e2e cannot import that internal package (see this file's package doc
// comment), so this is a literal kept in step with it deliberately, the
// same way journalSchema/journalSchemaVersion in e2e/harness/seed.go are
// kept in step with internal/journal's real schema.
const maxActiveSessionsPerAccount = 20

// seedSessionCapacity directly inserts count distinct, far-future,
// unrevoked browser_sessions rows for userID -- the
// same technique e2e/harness/seed.go already uses to seed other personal
// tables directly, avoiding needing 20 real logins (each a real Argon2id
// verification) just to reach the boundary this test is actually about.
func seedSessionCapacity(t *testing.T, w *harness.Workdir, userID string, count int) {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	const farFutureMs = 4_102_444_800_000 // 2100-01-01, well past any real test's runtime
	for i := 0; i < count; i++ {
		sessionID := fmt.Sprintf("capacity-fixture-session-%02d", i)
		tokenHash := fmt.Sprintf("capacity-fixture-token-hash-%02d", i)
		if _, err := db.Exec(
			`INSERT INTO browser_sessions
			 (session_id, user_id, token_hash, data, created_at_ms, last_seen_at_ms, expires_at_ms, authenticated_at_ms, user_agent_label)
			 VALUES (?, ?, ?, X'00', 1700000000000, 1700000000000, ?, 1700000000000, '')`,
			sessionID, userID, tokenHash, farFutureMs,
		); err != nil {
			t.Fatalf("seed session #%d: %v", i, err)
		}
	}
}

// TestWebLoginRefusesAtSessionCapacityThenAllowsAReplacement is the
// capacity/replacement e2e coverage plans/userlogin/README.md's shared
// acceptance rules and issue #29's own testing decisions call for at the
// compiled-server boundary: a login for an Account already at
// maxActiveSessionsPerAccount active sessions is refused with a generic
// recoverable error (never evicting an existing session), and revoking one
// of them permits a normal replacement login to succeed.
func TestWebLoginRefusesAtSessionCapacityThenAllowsAReplacement(t *testing.T) {
	w := harness.NewWorkdir(t)
	userID := "e0000000-0000-4000-8000-000000000009"
	seedLoginFixture(t, w, userID, "capacity@example.com", "active", true)
	seedSessionCapacity(t, w, userID, maxActiveSessionsPerAccount-1)
	db := harness.OpenJournalDB(t, w.JournalPath())
	for _, fixture := range []struct {
		id, hash string
		expires  int64
		revoked  any
	}{
		{"capacity-expired", "capacity-expired-hash", 0, nil},
		{"capacity-revoked", "capacity-revoked-hash", 4_102_444_800_000, int64(1)},
	} {
		if _, err := db.Exec(`INSERT INTO browser_sessions
			(session_id, user_id, token_hash, data, created_at_ms, last_seen_at_ms, expires_at_ms, authenticated_at_ms, revoked_at_ms, user_agent_label)
			VALUES (?, ?, ?, X'00', 0, 0, ?, 0, ?, 'Browser')`,
			fixture.id, userID, fixture.hash, fixture.expires, fixture.revoked); err != nil {
			t.Fatalf("seed inactive session: %v", err)
		}
	}
	db.Close()
	proc := w.StartWeb(t, nil)
	manager := e2eLogin(t, proc, "capacity@example.com", loginFixturePassword)
	if managerBody := readAndClose(t, manager); manager.StatusCode != http.StatusOK {
		t.Fatalf("management login = %d, want 200: %s", manager.StatusCode, managerBody)
	}
	replacementClient := independentWebClient(t)

	atCapacity := e2eLoginClient(t, replacementClient, proc.BaseURL, "capacity@example.com", loginFixturePassword)
	body := readAndClose(t, atCapacity)
	if atCapacity.StatusCode != http.StatusForbidden {
		t.Fatalf("login at capacity = %d, want 403: %s", atCapacity.StatusCode, body)
	}
	var eb e2eErrorBody
	if err := json.Unmarshal([]byte(body), &eb); err != nil {
		t.Fatalf("decode error body: %v: %s", err, body)
	}
	if eb.Code != "session_limit_reached" {
		t.Errorf("code = %q, want session_limit_reached", eb.Code)
	}
	for _, c := range atCapacity.Cookies() {
		if c.Name == "__Host-flip_session" {
			t.Error("a refused login must not set a session cookie")
		}
	}

	_, sessions, _ := e2eListSessions(t, proc.Client, proc.BaseURL)
	var revokeID string
	for _, session := range sessions.Sessions {
		if !session.Current {
			revokeID = session.ID
			break
		}
	}
	if revokeID == "" {
		t.Fatal("capacity list contains no non-current session to revoke")
	}
	revocation := e2eDeleteSession(t, proc.Client, proc.BaseURL, revokeID)
	if revocationBody := readAndClose(t, revocation); revocation.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke one session through API = %d: %s", revocation.StatusCode, revocationBody)
	}

	replacement := e2eLoginClient(t, replacementClient, proc.BaseURL, "capacity@example.com", loginFixturePassword)
	replacementBody := readAndClose(t, replacement)
	if replacement.StatusCode != http.StatusOK {
		t.Fatalf("replacement login after revoking one session = %d, want 200: %s", replacement.StatusCode, replacementBody)
	}
}
