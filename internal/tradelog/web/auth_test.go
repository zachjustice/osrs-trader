package web

import (
	"bytes"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// -- fixtures -----------------------------------------------------------

const authTestPassword = "correct horse battery staple 42"

// seedCredential inserts a users row plus a real Argon2id password_credentials
// row directly (bypassing registration), so login tests can exercise every
// status/verification combination against a server that never needed to
// authenticate to create its own fixtures.
func seedCredential(t testing.TB, journalPath string, userID auth.UserID, email, password, status string, verified bool) {
	t.Helper()
	hash, err := auth.HashPassword([]byte(password))
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	db := openJournalFile(t, journalPath)
	const now = int64(1_700_000_000_000)
	var verifiedAtMs sql.NullInt64
	if verified {
		verifiedAtMs = sql.NullInt64{Int64: now, Valid: true}
	}
	if _, err := db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, 'Fixture', ?, 'user', ?, ?, ?)`,
		string(userID), email, strings.ToLower(email), status, verifiedAtMs, now, now,
	); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES (?, ?, ?)`,
		string(userID), string(hash), now,
	); err != nil {
		t.Fatalf("seed password_credentials: %v", err)
	}
}

// authClient is a tiny hand-rolled cookie jar over a Server's SecureHandler,
// standing in for a browser: it remembers every Set-Cookie it has been
// given and replays the current value of each on every subsequent request,
// exactly like net/http/cookiejar would against a real client -- but
// without pulling e2e's real-TLS-process machinery into a package test.
type authClient struct {
	t          testing.TB
	s          *Server
	cookies    map[string]*http.Cookie
	remoteAddr string
	// owner is the Account loginAs signed in, "" for a client that never
	// signed in through it.
	owner auth.UserID
}

// char is a Portfolio route under the seeded Character (seedCharacter) of the
// Account this client signed in as.
func (c *authClient) char(suffix string) string {
	c.t.Helper()
	if c.owner == "" {
		c.t.Fatal("authClient.char: this client did not sign in through loginAs")
	}
	return charPath(c.owner, suffix)
}

// authClientSeq gives each authClient a distinct fake client address, so
// unrelated clients within (and across) one test's IP-keyed login limiter
// never contend with each other the way every httptest.NewRequest sharing
// its fixed default RemoteAddr otherwise would -- a test about ONE client's
// rate limiting sets its own shared address deliberately instead (see
// TestLoginRateLimitedByIP, which builds several clients on purpose but
// asserts on IP-limiting, so it does not use this default).
var authClientSeq int32

func newAuthClient(t testing.TB, s *Server) *authClient {
	n := atomic.AddInt32(&authClientSeq, 1)
	return &authClient{
		t: t, s: s, cookies: map[string]*http.Cookie{},
		remoteAddr: fmt.Sprintf("203.0.113.%d:%d", n%254+1, 10000+n),
	}
}

func (c *authClient) do(method, path string, body []byte, extraHeaders map[string]string) *httptest.ResponseRecorder {
	c.t.Helper()
	var req *http.Request
	if body != nil {
		req = httptest.NewRequest(method, path, bytes.NewReader(body))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	req.Host = "example.com"
	req.TLS = &tls.ConnectionState{}
	req.Header.Set("Referer", "https://example.com/")
	if c.remoteAddr != "" {
		req.RemoteAddr = c.remoteAddr
	}
	for _, ck := range c.cookies {
		req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	c.s.SecureHandler().ServeHTTP(rr, req)
	for _, ck := range rr.Result().Cookies() {
		if ck.MaxAge < 0 || (!ck.Expires.IsZero() && ck.Expires.Before(time.Now())) {
			delete(c.cookies, ck.Name)
			continue
		}
		c.cookies[ck.Name] = ck
	}
	return rr
}

// csrfToken fetches a fresh CSRF token, remembering its cookie in the jar,
// and returns the token string to send as X-CSRF-Token.
func (c *authClient) csrfToken() string {
	c.t.Helper()
	rr := c.do(http.MethodGet, "/api/auth/csrf", nil, nil)
	if rr.Code != http.StatusOK {
		c.t.Fatalf("GET /api/auth/csrf = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	return decode[csrfTokenResponse](c.t, rr.Body.Bytes()).CSRFToken
}

// postCSRF performs a CSRF-protected POST, fetching a fresh token first.
func (c *authClient) postCSRF(path string, body []byte) *httptest.ResponseRecorder {
	c.t.Helper()
	token := c.csrfToken()
	return c.do(http.MethodPost, path, body, map[string]string{"X-CSRF-Token": token})
}

func (c *authClient) sessionCookie() (*http.Cookie, bool) {
	ck, ok := c.cookies[browserSessionCookieName]
	return ck, ok
}

func loginBody(email, password string) []byte {
	b, _ := json.Marshal(loginRequest{Email: email, Password: password})
	return b
}

// -- POST /api/auth/login -------------------------------------------------

func TestLoginSucceedsForPendingAndActiveAccounts(t *testing.T) {
	s := secureTestServer(t)
	for _, tc := range []struct {
		name   string
		status string
	}{
		{"pending", "pending"},
		{"active", "active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userID := auth.UserID("11111111-1111-4111-8111-11111111111" + tc.name[:1])
			email := tc.name + "@example.com"
			seedCredential(t, s.journalPath, userID, email, authTestPassword, tc.status, tc.status == "active")

			c := newAuthClient(t, s)
			rr := c.postCSRF("/api/auth/login", loginBody(email, authTestPassword))
			if rr.Code != http.StatusOK {
				t.Fatalf("login = %d, want 200: %s", rr.Code, rr.Body.String())
			}
			resp := decode[loginResponse](t, rr.Body.Bytes())
			if resp.User.UserID != string(userID) {
				t.Errorf("user_id = %q, want %q", resp.User.UserID, userID)
			}
			if resp.User.Status != tc.status {
				t.Errorf("status = %q, want %q", resp.User.Status, tc.status)
			}
			if _, ok := c.sessionCookie(); !ok {
				t.Error("no browser session cookie set after successful login")
			}
		})
	}
}

func TestLoginCookieAttributes(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("22222222-2222-4222-8222-222222222222")
	seedCredential(t, s.journalPath, userID, "cookie@example.com", authTestPassword, "active", true)

	c := newAuthClient(t, s)
	rr := c.postCSRF("/api/auth/login", loginBody("cookie@example.com", authTestPassword))
	if rr.Code != http.StatusOK {
		t.Fatalf("login = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	var cookie *http.Cookie
	for _, ck := range rr.Result().Cookies() {
		if ck.Name == browserSessionCookieName {
			cookie = ck
		}
	}
	if cookie == nil {
		t.Fatalf("no %s cookie in response", browserSessionCookieName)
	}
	if !strings.HasPrefix(cookie.Name, "__Host-") {
		t.Errorf("cookie name = %q, want __Host- prefix", cookie.Name)
	}
	if !cookie.Secure {
		t.Error("session cookie is not Secure")
	}
	if !cookie.HttpOnly {
		t.Error("session cookie is not HttpOnly")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite = %v, want Lax", cookie.SameSite)
	}
	if cookie.Path != "/" {
		t.Errorf("Path = %q, want /", cookie.Path)
	}
	if cookie.Domain != "" {
		t.Errorf("Domain = %q, want empty", cookie.Domain)
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rr.Header().Get("Cache-Control"))
	}
}

func TestLoginFailsIndistinguishablyForAbsentWrongDisabledDeactivated(t *testing.T) {
	s := secureTestServer(t)
	seedCredential(t, s.journalPath, "33333333-3333-4333-8333-333333333331", "wrongpw@example.com", authTestPassword, "active", true)
	seedCredential(t, s.journalPath, "33333333-3333-4333-8333-333333333332", "disabled@example.com", authTestPassword, "disabled", true)
	seedCredential(t, s.journalPath, "33333333-3333-4333-8333-333333333333", "deactivated@example.com", authTestPassword, "deactivated", true)

	cases := []struct {
		name     string
		email    string
		password string
	}{
		{"absent account", "nobody@example.com", authTestPassword},
		{"wrong password", "wrongpw@example.com", "not the right password at all"},
		{"disabled account", "disabled@example.com", authTestPassword},
		{"deactivated account", "deactivated@example.com", authTestPassword},
	}
	var bodies []int
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newAuthClient(t, s)
			rr := c.postCSRF("/api/auth/login", loginBody(tc.email, tc.password))
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401: %s", rr.Code, rr.Body.String())
			}
			body := decode[errorBody](t, rr.Body.Bytes())
			if body.Code != "invalid_credentials" {
				t.Errorf("code = %q, want invalid_credentials", body.Code)
			}
			if _, ok := c.sessionCookie(); ok {
				t.Error("a failed login must not set a browser session cookie")
			}
			bodies = append(bodies, rr.Body.Len())
		})
	}
	for i := 1; i < len(bodies); i++ {
		if bodies[i] != bodies[0] {
			t.Errorf("response body size class differs across failure reasons: %v", bodies)
		}
	}
}

func TestLoginRejectsQueryAndUnknownFields(t *testing.T) {
	s := secureTestServer(t)
	c := newAuthClient(t, s)
	token := c.csrfToken()

	rr := c.do(http.MethodPost, "/api/auth/login?foo=bar",
		loginBody("a@example.com", authTestPassword), map[string]string{"X-CSRF-Token": token})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("query param: status = %d, want 422", rr.Code)
	}

	extra := []byte(`{"email":"a@example.com","password":"x","admin":true}`)
	rr = c.do(http.MethodPost, "/api/auth/login", extra, map[string]string{"X-CSRF-Token": token})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("unknown field: status = %d, want 422", rr.Code)
	}
}

func TestLoginRequiresCSRF(t *testing.T) {
	s := secureTestServer(t)
	seedCredential(t, s.journalPath, "44444444-4444-4444-8444-444444444444", "csrf@example.com", authTestPassword, "active", true)
	c := newAuthClient(t, s)
	// No X-CSRF-Token, no CSRF cookie at all.
	rr := c.do(http.MethodPost, "/api/auth/login", loginBody("csrf@example.com", authTestPassword), nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (CSRF middleware denial) without a CSRF token", rr.Code)
	}
	if _, ok := c.sessionCookie(); ok {
		t.Error("a CSRF-denied login must not set a browser session cookie")
	}
}

func TestLoginRateLimitedByIP(t *testing.T) {
	s := secureTestServer(t)

	// Independent clients (no shared cookies) but the SAME httptest remote
	// address, so the IP limiter -- not the email one -- is what this test
	// exhausts. Empty passwords are refused after charging the IP allowance,
	// without slow password hashing that can refill the bucket under -race.
	var last *httptest.ResponseRecorder
	for i := 0; i < 6; i++ {
		c := newAuthClient(t, s)
		c.remoteAddr = "198.51.100.7:5555" // deliberately shared: this test is about the IP limiter
		last = c.postCSRF("/api/auth/login", loginBody("rate@example.com", ""))
		if i < 5 && last.Code != http.StatusUnprocessableEntity {
			t.Fatalf("attempt %d = %d, want 422 before the IP allowance is exhausted: %s", i+1, last.Code, last.Body.String())
		}
	}
	if last.Code != http.StatusTooManyRequests {
		t.Fatalf("6th rapid login attempt = %d, want 429: %s", last.Code, last.Body.String())
	}
	if last.Header().Get("Retry-After") == "" {
		t.Error("429 response has no Retry-After header")
	}
	body := decode[errorBody](t, last.Body.Bytes())
	if body.Code != "rate_limited" {
		t.Errorf("code = %q, want rate_limited", body.Code)
	}
}

func TestLoginRefusesAtSessionCapacityWithoutEvicting(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("66666666-6666-4666-8666-666666666666")
	seedCredential(t, s.journalPath, userID, "capacity@example.com", authTestPassword, "active", true)

	fillBrowserSessionCapacity(t, openJournal(t, s.journalPath), userID)

	c := newAuthClient(t, s)
	rr := c.postCSRF("/api/auth/login", loginBody("capacity@example.com", authTestPassword))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("login at capacity = %d, want 403: %s", rr.Code, rr.Body.String())
	}
	body := decode[errorBody](t, rr.Body.Bytes())
	if body.Code != "session_limit_reached" {
		t.Errorf("code = %q, want session_limit_reached", body.Code)
	}
	if _, ok := c.sessionCookie(); ok {
		t.Error("a refused login must not set a browser session cookie")
	}
}

func fillBrowserSessionCapacity(t *testing.T, j *journal.Journal, userID auth.UserID) {
	t.Helper()
	cred, err := j.Accounts().LookupCredentialByUserID(userID)
	if err != nil || cred == nil {
		t.Fatalf("lookup fixture: %v", err)
	}
	owner := &journal.SessionOwner{UserID: userID, AuthenticatedAtMs: nowMS(), Login: &journal.BrowserLogin{
		EmailKey: strings.ToLower(cred.User.Email), ExpectedHash: cred.Hash,
		Status: cred.User.Status, EmailVerified: cred.User.EmailVerified,
	}}
	sessions := j.Sessions()
	farFuture := nowMS() + int64(30*24*time.Hour/time.Millisecond)
	for i := range journal.MaxActiveSessionsPerAccount {
		tokenHash := fmt.Sprintf("capacity-fixture-%d", i)
		if err := sessions.Commit(t.Context(), tokenHash, []byte("x"), nowMS(), farFuture, owner, ""); err != nil {
			t.Fatalf("seed session #%d: %v", i, err)
		}
	}
}

// A shared browser can present another Account's cookie. Refusing a login
// for lack of capacity must leave that session intact.
func TestLoginRefusedAtCapacityDoesNotEvictAnUnrelatedSession(t *testing.T) {
	s := secureTestServer(t)
	bystanderID := auth.UserID("66666666-bbbb-4666-8666-666666666bb1")
	atCapacityID := auth.UserID("66666666-cccc-4666-8666-666666666cc1")
	seedCredential(t, s.journalPath, bystanderID, "bystander@example.com", authTestPassword, "active", true)
	seedCredential(t, s.journalPath, atCapacityID, "atcapacity@example.com", authTestPassword, "active", true)

	fillBrowserSessionCapacity(t, openJournal(t, s.journalPath), atCapacityID)

	// One client, one cookie jar: log in as the bystander Account first.
	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody("bystander@example.com", authTestPassword)); rr.Code != http.StatusOK {
		t.Fatalf("bystander login = %d: %s", rr.Code, rr.Body.String())
	}
	bystanderCookie, ok := c.sessionCookie()
	if !ok {
		t.Fatal("no session cookie after bystander login")
	}

	// The SAME browser now attempts to log in as the at-capacity Account --
	// its cookie jar presents the bystander's live session cookie on this
	// request.
	rr := c.postCSRF("/api/auth/login", loginBody("atcapacity@example.com", authTestPassword))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("login at capacity = %d, want 403: %s", rr.Code, rr.Body.String())
	}
	if body := decode[errorBody](t, rr.Body.Bytes()); body.Code != "session_limit_reached" {
		t.Errorf("code = %q, want session_limit_reached", body.Code)
	}

	// The bystander's session must be completely undisturbed: same cookie
	// value, still authenticated as the bystander.
	afterCookie, ok := c.sessionCookie()
	if !ok || afterCookie.Value != bystanderCookie.Value {
		t.Fatalf("bystander cookie changed after the refused login: before=%+v after=%+v (ok=%v)", bystanderCookie, afterCookie, ok)
	}
	meRR := c.do(http.MethodGet, "/api/me", nil, nil)
	if meRR.Code != http.StatusOK {
		t.Fatalf("GET /api/me for the bystander after the refused login = %d, want 200: %s", meRR.Code, meRR.Body.String())
	}
	me := decode[meResponse](t, meRR.Body.Bytes())
	if me.User.UserID != string(bystanderID) {
		t.Errorf("me.User.UserID = %q after the refused login, want the bystander %q (session must be untouched)", me.User.UserID, bystanderID)
	}
}

// -- GET /api/me ------------------------------------------------------------

func TestMeReturnsCurrentAccountForPendingAndActive(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("77777777-aaaa-4777-8777-777777777777")
	seedCredential(t, s.journalPath, userID, "me@example.com", authTestPassword, "pending", false)

	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody("me@example.com", authTestPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login = %d: %s", rr.Code, rr.Body.String())
	}

	rr := c.do(http.MethodGet, "/api/me", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/me = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	resp := decode[meResponse](t, rr.Body.Bytes())
	if resp.User.UserID != string(userID) || resp.AuthKind != "browser" || resp.DeviceID != nil {
		t.Errorf("me = %+v, want user=%s auth_kind=browser device_id=nil", resp, userID)
	}
	if resp.User.Status != "pending" {
		t.Errorf("status = %q, want pending (pending Accounts may use /api/me)", resp.User.Status)
	}
}

func TestMeUpgradesOnNextRequestAfterVerification(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("88888888-8888-4888-8888-888888888888")
	seedCredential(t, s.journalPath, userID, "upgrade@example.com", authTestPassword, "pending", false)

	c := newAuthClient(t, s)
	c.postCSRF("/api/auth/login", loginBody("upgrade@example.com", authTestPassword))

	rr := c.do(http.MethodGet, "/api/me", nil, nil)
	if got := decode[meResponse](t, rr.Body.Bytes()).User.Status; got != "pending" {
		t.Fatalf("status before verification = %q, want pending", got)
	}

	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`UPDATE users SET status='active', email_verified_at_ms=1700000000001 WHERE user_id=?`, string(userID)); err != nil {
		t.Fatalf("promote to verified: %v", err)
	}

	rr = c.do(http.MethodGet, "/api/me", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/me after promotion = %d: %s", rr.Code, rr.Body.String())
	}
	resp := decode[meResponse](t, rr.Body.Bytes())
	if resp.User.Status != "active" || !resp.User.EmailVerified {
		t.Errorf("me after promotion = %+v, want active+verified, using the SAME cookie", resp)
	}
}

func TestMeDeniesDisabledAccountImmediately(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("99999999-9999-4999-8999-999999999999")
	seedCredential(t, s.journalPath, userID, "disable-me@example.com", authTestPassword, "active", true)

	c := newAuthClient(t, s)
	c.postCSRF("/api/auth/login", loginBody("disable-me@example.com", authTestPassword))
	if rr := c.do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusOK {
		t.Fatalf("GET /api/me before disabling = %d: %s", rr.Code, rr.Body.String())
	}

	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`UPDATE users SET status='disabled' WHERE user_id=?`, string(userID)); err != nil {
		t.Fatalf("disable account: %v", err)
	}

	rr := c.do(http.MethodGet, "/api/me", nil, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/me after disabling = %d, want 401 (immediate, same cookie)", rr.Code)
	}
}

func TestMeWithoutCookieIs401(t *testing.T) {
	s := secureTestServer(t)
	c := newAuthClient(t, s)
	rr := c.do(http.MethodGet, "/api/me", nil, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rr.Code)
	}
}

func TestMeWithMalformedCookieIs401NotError(t *testing.T) {
	s := secureTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Host = "example.com"
	req.TLS = &tls.ConnectionState{}
	req.AddCookie(&http.Cookie{Name: browserSessionCookieName, Value: "not-a-real-token"})
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rr.Code)
	}
}

func TestMeRejectsQueryAndBody(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("10101010-1010-4101-8101-101010101010")
	seedCredential(t, s.journalPath, userID, "strict@example.com", authTestPassword, "active", true)
	c := newAuthClient(t, s)
	c.postCSRF("/api/auth/login", loginBody("strict@example.com", authTestPassword))

	if rr := c.do(http.MethodGet, "/api/me?x=1", nil, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("query: status = %d, want 422", rr.Code)
	}
	if rr := c.do(http.MethodGet, "/api/me", []byte(`{}`), nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("body: status = %d, want 422", rr.Code)
	}
}

// -- POST /api/auth/logout ---------------------------------------------------

func TestLogoutRevokesSessionAndExpiresCookie(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("20202020-2020-4202-8202-202020202020")
	seedCredential(t, s.journalPath, userID, "logout@example.com", authTestPassword, "active", true)

	c := newAuthClient(t, s)
	c.postCSRF("/api/auth/login", loginBody("logout@example.com", authTestPassword))
	sessionCookieBefore, ok := c.sessionCookie()
	if !ok {
		t.Fatal("no session cookie after login")
	}

	rr := c.postCSRF("/api/auth/logout", nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("logout = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	var expired *http.Cookie
	for _, ck := range rr.Result().Cookies() {
		if ck.Name == browserSessionCookieName {
			expired = ck
		}
	}
	if expired == nil {
		t.Fatal("logout did not expire the session cookie")
	}
	if expired.MaxAge >= 0 && !expired.Expires.Before(time.Now()) {
		t.Errorf("expired cookie = %+v, want MaxAge<0 or Expires in the past", expired)
	}

	// The OLD cookie value (as if a copy had been made before logout, or
	// the browser had not yet processed the clearing Set-Cookie) must be
	// durably revoked, not merely dropped by the client.
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Host, req.TLS = "example.com", &tls.ConnectionState{}
	req.AddCookie(&http.Cookie{Name: sessionCookieBefore.Name, Value: sessionCookieBefore.Value})
	rr2 := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr2, req)
	if rr2.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/me with the pre-logout cookie value = %d, want 401", rr2.Code)
	}
}

func TestLogoutWithoutSessionIs401(t *testing.T) {
	s := secureTestServer(t)
	c := newAuthClient(t, s)
	rr := c.postCSRF("/api/auth/logout", nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rr.Code)
	}
}

func TestLogoutRequiresCSRF(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("30303030-3030-4303-8303-303030303030")
	seedCredential(t, s.journalPath, userID, "logout-csrf@example.com", authTestPassword, "active", true)
	c := newAuthClient(t, s)
	c.postCSRF("/api/auth/login", loginBody("logout-csrf@example.com", authTestPassword))

	// Deliberately drop the CSRF cookie the jar remembered, so this request
	// carries the session cookie but no CSRF state at all.
	delete(c.cookies, csrfCookieName)
	rr := c.do(http.MethodPost, "/api/auth/logout", nil, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("logout without CSRF = %d, want 403", rr.Code)
	}
	// The session must still be usable -- a CSRF-denied logout must not
	// have revoked it.
	if rr := c.do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusOK {
		t.Errorf("GET /api/me after CSRF-denied logout = %d, want 200 (still logged in)", rr.Code)
	}
}

// -- login rotation -----------------------------------------------------

func TestLoginRotatesAwayThePreviousSession(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("40404040-4040-4404-8404-404040404040")
	seedCredential(t, s.journalPath, userID, "rotate@example.com", authTestPassword, "active", true)

	c := newAuthClient(t, s)
	c.postCSRF("/api/auth/login", loginBody("rotate@example.com", authTestPassword))
	firstCookie, _ := c.sessionCookie()

	// Log in again with the SAME client (same cookie jar): the request
	// carries the first session's cookie, and login must rotate it away
	// rather than reuse or extend it.
	c.postCSRF("/api/auth/login", loginBody("rotate@example.com", authTestPassword))
	secondCookie, ok := c.sessionCookie()
	if !ok {
		t.Fatal("no session cookie after second login")
	}
	if secondCookie.Value == firstCookie.Value {
		t.Fatal("second login reused the first session's token; expected rotation")
	}

	j := openJournal(t, s.journalPath)
	cred, err := j.Accounts().LookupCredentialByUserID(userID)
	if err != nil || cred == nil {
		t.Fatalf("lookup fixture: %v", err)
	}
	data, found, err := j.Sessions().Find(t.Context(), sessionTokenHash(secondCookie.Value), nowMS())
	if err != nil || !found {
		t.Fatalf("rotated session found = %v, err = %v", found, err)
	}
	for _, secret := range []string{string(cred.Hash), authTestPassword, sessionTokenHash(firstCookie.Value)} {
		if bytes.Contains(data, []byte(secret)) {
			t.Error("session data retained a login secret")
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Host, req.TLS = "example.com", &tls.ConnectionState{}
	req.AddCookie(&http.Cookie{Name: firstCookie.Name, Value: firstCookie.Value})
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/me with the rotated-away first cookie = %d, want 401", rr.Code)
	}
}
