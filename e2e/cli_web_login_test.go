package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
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
	noteLoginOwner(proc.Client, resp)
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
// comment), so this is a literal kept in step with it deliberately.
const maxActiveSessionsPerAccount = 20

// TestWebLoginRefusesAtSessionCapacityThenAllowsAReplacement is the
// complete issue #30 capacity contract at the compiled-server boundary. It
// creates real cookie-backed credentials (never fabricated database rows),
// uses process restarts to reset only the in-memory login limiter, races two
// creations for the final slot, proves a later cap refusal evicts nobody,
// and recovers capacity from both API revocation and expiry.
func TestWebLoginRefusesAtSessionCapacityThenAllowsAReplacement(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	userID := "e0000000-0000-4000-8000-000000000009"
	seedLoginFixture(t, w, userID, "capacity@example.com", "active", true)

	// Login limiters admit five attempts per process. Four batches create 19
	// real Browser sessions while preserving every cookie jar across restarts.
	clients := make([]*http.Client, 0, maxActiveSessionsPerAccount+3)
	var proc *harness.WebProcess
	for i := 0; i < maxActiveSessionsPerAccount-1; i++ {
		if i%5 == 0 {
			if proc != nil {
				proc.Stop()
			}
			proc = w.StartWeb(t, nil)
		}
		client := independentWebClient(t)
		response := e2eLoginClient(t, client, proc.BaseURL, "capacity@example.com", loginFixturePassword)
		if body := readAndClose(t, response); response.StatusCode != http.StatusOK {
			t.Fatalf("create real session %d = %d: %s", i+1, response.StatusCode, body)
		}
		clients = append(clients, client)
	}

	// A fresh process resets only limiter memory. Two simultaneous valid
	// logins race for the twentieth slot; Commit's transaction must admit one.
	proc.Stop()
	proc = w.StartWeb(t, nil)
	contenders := []*http.Client{independentWebClient(t), independentWebClient(t)}
	type loginResult struct {
		status int
		body   string
	}
	results := make([]loginResult, len(contenders))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, client := range contenders {
		wg.Add(1)
		go func(i int, client *http.Client) {
			defer wg.Done()
			<-start
			response := e2eLoginClient(t, client, proc.BaseURL, "capacity@example.com", loginFixturePassword)
			results[i] = loginResult{status: response.StatusCode, body: readAndClose(t, response)}
		}(i, client)
	}
	close(start)
	wg.Wait()
	winner := -1
	for i, result := range results {
		switch result.status {
		case http.StatusOK:
			if winner != -1 {
				t.Fatalf("both contenders filled the final slot: %+v", results)
			}
			winner = i
		case http.StatusForbidden:
			var body e2eErrorBody
			if err := json.Unmarshal([]byte(result.body), &body); err != nil || body.Code != "session_limit_reached" {
				t.Fatalf("losing contender = %d %q, want session_limit_reached", result.status, result.body)
			}
		default:
			t.Fatalf("concurrent contender %d = %d: %s", i, result.status, result.body)
		}
	}
	if winner == -1 {
		t.Fatalf("no contender filled the final slot: %+v", results)
	}
	clients = append(clients, contenders[winner])
	manager := clients[0]

	// A later valid login sees the full set and fails generically. The exact
	// list remains twenty and every credential that existed before the refusal
	// still authenticates, proving there was no implicit eviction.
	overflow := independentWebClient(t)
	atCapacity := e2eLoginClient(t, overflow, proc.BaseURL, "capacity@example.com", loginFixturePassword)
	capacityBody := readAndClose(t, atCapacity)
	if atCapacity.StatusCode != http.StatusForbidden {
		t.Fatalf("login at capacity = %d, want 403: %s", atCapacity.StatusCode, capacityBody)
	}
	var capacityError e2eErrorBody
	if err := json.Unmarshal([]byte(capacityBody), &capacityError); err != nil || capacityError.Code != "session_limit_reached" {
		t.Fatalf("capacity error = %q, want session_limit_reached", capacityBody)
	}
	_, fullList, _ := e2eListSessions(t, manager, proc.BaseURL)
	if len(fullList.Sessions) != maxActiveSessionsPerAccount {
		t.Fatalf("active sessions after refusal = %d, want %d", len(fullList.Sessions), maxActiveSessionsPerAccount)
	}
	for i, client := range clients {
		response, err := client.Get(proc.BaseURL + "/api/me")
		if err != nil {
			t.Fatalf("existing session %d: %v", i, err)
		}
		if body := readAndClose(t, response); response.StatusCode != http.StatusOK {
			t.Fatalf("existing session %d was evicted: %d %s", i, response.StatusCode, body)
		}
	}

	// Revoke one real non-current credential through the API and fill exactly
	// that recovered slot with the previously refused browser.
	revokedClient := clients[1]
	revokeID := e2eCurrentSessionID(t, revokedClient, proc.BaseURL)
	revocation := e2eDeleteSession(t, manager, proc.BaseURL, revokeID)
	if body := readAndClose(t, revocation); revocation.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke one session through API = %d: %s", revocation.StatusCode, body)
	}
	replacement := e2eLoginClient(t, overflow, proc.BaseURL, "capacity@example.com", loginFixturePassword)
	if body := readAndClose(t, replacement); replacement.StatusCode != http.StatusOK {
		t.Fatalf("replacement after revocation = %d, want 200: %s", replacement.StatusCode, body)
	}
	if response, err := revokedClient.Get(proc.BaseURL + "/api/me"); err != nil {
		t.Fatal(err)
	} else if body := readAndClose(t, response); response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked capacity credential = %d, want 401: %s", response.StatusCode, body)
	}

	// Expire a different real credential and prove that it also stops counting
	// by successfully creating one more replacement.
	expiredClient := clients[2]
	expiredID := e2eCurrentSessionID(t, expiredClient, proc.BaseURL)
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE browser_sessions SET expires_at_ms = 0 WHERE session_id = ?`, expiredID); err != nil {
		t.Fatal(err)
	}
	db.Close()
	expiredReplacement := independentWebClient(t)
	response := e2eLoginClient(t, expiredReplacement, proc.BaseURL, "capacity@example.com", loginFixturePassword)
	if body := readAndClose(t, response); response.StatusCode != http.StatusOK {
		t.Fatalf("replacement after expiry = %d, want 200: %s", response.StatusCode, body)
	}
	_, restoredList, _ := e2eListSessions(t, manager, proc.BaseURL)
	if len(restoredList.Sessions) != maxActiveSessionsPerAccount {
		t.Fatalf("active sessions after both replacements = %d, want %d", len(restoredList.Sessions), maxActiveSessionsPerAccount)
	}
}
