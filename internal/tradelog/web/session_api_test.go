package web

import (
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

func (c *authClient) deleteCSRF(path string) *httptest.ResponseRecorder {
	c.t.Helper()
	token := c.csrfToken()
	return c.do(http.MethodDelete, path, nil, map[string]string{"X-CSRF-Token": token})
}

func TestSessionListReturnsExactSafeShapeForPendingAccount(t *testing.T) {
	s := secureTestServer(t)
	ownerID := auth.UserID("51515151-5151-4515-8515-515151515151")
	foreignID := auth.UserID("52525252-5252-4525-8525-525252525252")
	seedCredential(t, s.journalPath, ownerID, "sessions-owner@example.com", authTestPassword, "pending", false)
	seedCredential(t, s.journalPath, foreignID, "sessions-foreign@example.com", authTestPassword, "active", true)

	current := newAuthClient(t, s)
	other := newAuthClient(t, s)
	foreign := newAuthClient(t, s)
	for _, fixture := range []struct {
		client *authClient
		email  string
	}{
		{current, "sessions-owner@example.com"},
		{other, "sessions-owner@example.com"},
		{foreign, "sessions-foreign@example.com"},
	} {
		if rr := fixture.client.postCSRF("/api/auth/login", loginBody(fixture.email, authTestPassword)); rr.Code != http.StatusOK {
			t.Fatalf("login %s = %d: %s", fixture.email, rr.Code, rr.Body.String())
		}
	}

	rr := current.do(http.MethodGet, "/api/sessions", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/sessions = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	var raw map[string][]map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw session response: %v", err)
	}
	if len(raw) != 1 || raw["sessions"] == nil {
		t.Fatalf("top-level response = %#v, want exactly sessions", raw)
	}
	if len(raw["sessions"]) != 2 {
		t.Fatalf("sessions length = %d, want only the owner's 2 sessions: %#v", len(raw["sessions"]), raw)
	}
	wantKeys := []string{"created_at_ms", "current", "device_id", "expires_at_ms", "id", "kind", "label", "last_seen_at_ms"}
	currentCount := 0
	for _, session := range raw["sessions"] {
		gotKeys := make([]string, 0, len(session))
		for key := range session {
			gotKeys = append(gotKeys, key)
		}
		slices.Sort(gotKeys)
		if !slices.Equal(gotKeys, wantKeys) {
			t.Errorf("session keys = %v, want exactly %v", gotKeys, wantKeys)
		}
		if session["id"] == "" || session["kind"] != "browser" || session["device_id"] != nil || session["label"] != "Browser" {
			t.Errorf("session identity fields = %#v", session)
		}
		for _, key := range []string{"created_at_ms", "last_seen_at_ms", "expires_at_ms"} {
			if _, ok := session[key].(float64); !ok {
				t.Errorf("%s = %#v, want a JSON integer", key, session[key])
			}
		}
		if isCurrent, _ := session["current"].(bool); isCurrent {
			currentCount++
		}
	}
	if currentCount != 1 {
		t.Errorf("current session count = %d, want exactly 1", currentCount)
	}
	if rr.Header().Get("Cache-Control") != "no-store" || rr.Header().Get("Vary") != "Cookie, Authorization" {
		t.Errorf("personal cache headers = Cache-Control %q, Vary %q", rr.Header().Get("Cache-Control"), rr.Header().Get("Vary"))
	}
}

func TestSessionDeleteRevokesOwnedSessionAndHidesForeignAndMissingIDs(t *testing.T) {
	s := secureTestServer(t)
	ownerID := auth.UserID("53535353-5353-4535-8535-535353535353")
	foreignID := auth.UserID("54545454-5454-4545-8545-545454545454")
	seedCredential(t, s.journalPath, ownerID, "delete-owner@example.com", authTestPassword, "active", true)
	seedCredential(t, s.journalPath, foreignID, "delete-foreign@example.com", authTestPassword, "active", true)

	current := newAuthClient(t, s)
	other := newAuthClient(t, s)
	foreign := newAuthClient(t, s)
	for _, fixture := range []struct {
		client *authClient
		email  string
	}{
		{current, "delete-owner@example.com"},
		{other, "delete-owner@example.com"},
		{foreign, "delete-foreign@example.com"},
	} {
		if rr := fixture.client.postCSRF("/api/auth/login", loginBody(fixture.email, authTestPassword)); rr.Code != http.StatusOK {
			t.Fatalf("login %s = %d: %s", fixture.email, rr.Code, rr.Body.String())
		}
	}

	ownerList := decode[sessionsResponse](t, current.do(http.MethodGet, "/api/sessions", nil, nil).Body.Bytes())
	var otherID string
	for _, session := range ownerList.Sessions {
		if !session.Current {
			otherID = session.ID
		}
	}
	if otherID == "" {
		t.Fatalf("owner list has no non-current session: %+v", ownerList)
	}
	if rr := current.deleteCSRF("/api/sessions/" + otherID); rr.Code != http.StatusNoContent {
		t.Fatalf("delete owned session = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	if rr := current.do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusOK {
		t.Errorf("caller after deleting another session = %d, want 200", rr.Code)
	}
	if rr := other.do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("revoked session remained usable: status=%d", rr.Code)
	}

	foreignList := decode[sessionsResponse](t, foreign.do(http.MethodGet, "/api/sessions", nil, nil).Body.Bytes())
	if len(foreignList.Sessions) != 1 {
		t.Fatalf("foreign list = %+v", foreignList)
	}
	var failureBodies []string
	for _, id := range []string{foreignList.Sessions[0].ID, "missing-session-id"} {
		rr := current.deleteCSRF("/api/sessions/" + id)
		if rr.Code != http.StatusNotFound {
			t.Errorf("delete %q = %d, want 404: %s", id, rr.Code, rr.Body.String())
		}
		failureBodies = append(failureBodies, rr.Body.String())
	}
	if failureBodies[0] != failureBodies[1] {
		t.Errorf("foreign and missing responses differ: %q vs %q", failureBodies[0], failureBodies[1])
	}
	if rr := foreign.do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusOK {
		t.Errorf("foreign session was affected: status=%d", rr.Code)
	}
}

func TestSessionDeleteCurrentExpiresCookieAndRejectsItsOldValue(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("55555555-aaaa-4555-8555-555555555555")
	seedCredential(t, s.journalPath, userID, "delete-current@example.com", authTestPassword, "active", true)
	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody("delete-current@example.com", authTestPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login = %d: %s", rr.Code, rr.Body.String())
	}
	oldCookie, _ := c.sessionCookie()
	list := decode[sessionsResponse](t, c.do(http.MethodGet, "/api/sessions", nil, nil).Body.Bytes())
	if len(list.Sessions) != 1 || !list.Sessions[0].Current {
		t.Fatalf("sessions = %+v, want one current", list)
	}

	rr := c.deleteCSRF("/api/sessions/" + list.Sessions[0].ID)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete current = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	var expired bool
	for _, cookie := range rr.Result().Cookies() {
		if cookie.Name == browserSessionCookieName && (cookie.MaxAge < 0 || cookie.Expires.Before(time.Now())) {
			expired = true
		}
	}
	if !expired {
		t.Fatalf("delete current did not expire %s: %v", browserSessionCookieName, rr.Header()["Set-Cookie"])
	}

	req := secureRequest(http.MethodGet, "/api/me")
	req.AddCookie(&http.Cookie{Name: oldCookie.Name, Value: oldCookie.Value})
	rr = httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("old revoked cookie = %d, want 401", rr.Code)
	}
}

func TestSessionEndpointsRejectQueriesBodiesAndAmbiguousCredentials(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("56565656-5656-4565-8565-565656565656")
	seedCredential(t, s.journalPath, userID, "strict-sessions@example.com", authTestPassword, "active", true)
	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody("strict-sessions@example.com", authTestPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login = %d: %s", rr.Code, rr.Body.String())
	}
	list := decode[sessionsResponse](t, c.do(http.MethodGet, "/api/sessions", nil, nil).Body.Bytes())
	id := list.Sessions[0].ID

	if rr := c.do(http.MethodGet, "/api/sessions?user_id=someone-else", nil, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("GET query status = %d, want 422", rr.Code)
	}
	if rr := c.do(http.MethodGet, "/api/sessions", []byte(`{}`), nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("GET body status = %d, want 422", rr.Code)
	}
	token := c.csrfToken()
	if rr := c.do(http.MethodDelete, "/api/sessions/"+id+"?user_id=someone-else", nil, map[string]string{"X-CSRF-Token": token}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("DELETE query status = %d, want 422", rr.Code)
	}
	if rr := c.do(http.MethodDelete, "/api/sessions/"+id, []byte(`{}`), map[string]string{"X-CSRF-Token": token}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("DELETE body status = %d, want 422", rr.Code)
	}
	if rr := c.do(http.MethodGet, "/api/sessions", nil, map[string]string{"Authorization": "Bearer also-present"}); rr.Code != http.StatusBadRequest {
		t.Errorf("simultaneous cookie+bearer status = %d, want 400", rr.Code)
	}
}

func TestSessionListReloadsAccountEligibilityOnEveryRequest(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("57575757-5757-4575-8575-575757575757")
	seedCredential(t, s.journalPath, userID, "eligibility-sessions@example.com", authTestPassword, "active", true)
	c := newAuthClient(t, s)
	c.postCSRF("/api/auth/login", loginBody("eligibility-sessions@example.com", authTestPassword))
	if rr := c.do(http.MethodGet, "/api/sessions", nil, nil); rr.Code != http.StatusOK {
		t.Fatalf("list before disable = %d: %s", rr.Code, rr.Body.String())
	}
	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`UPDATE users SET status = 'disabled' WHERE user_id = ?`, string(userID)); err != nil {
		t.Fatal(err)
	}
	if rr := c.do(http.MethodGet, "/api/sessions", nil, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("list after disable = %d, want 401", rr.Code)
	}
}

func TestSessionDeleteEnforcesCSRFStateAndSameOrigin(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("58585858-5858-4585-8585-585858585858")
	seedCredential(t, s.journalPath, userID, "csrf-sessions@example.com", authTestPassword, "active", true)
	c := newAuthClient(t, s)
	c.postCSRF("/api/auth/login", loginBody("csrf-sessions@example.com", authTestPassword))
	id := decode[sessionsResponse](t, c.do(http.MethodGet, "/api/sessions", nil, nil).Body.Bytes()).Sessions[0].ID

	for name, headers := range map[string]map[string]string{
		"missing token": nil,
		"invalid token": {"X-CSRF-Token": "not-a-token"},
	} {
		rr := c.do(http.MethodDelete, "/api/sessions/"+id, nil, headers)
		if rr.Code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403", name, rr.Code)
			continue
		}
		if body := decode[errorBody](t, rr.Body.Bytes()); body.Code != "csrf_invalid" {
			t.Errorf("%s code = %q, want csrf_invalid", name, body.Code)
		}
	}

	independent := newAuthClient(t, s)
	independentToken := independent.csrfToken()
	if rr := c.do(http.MethodDelete, "/api/sessions/"+id, nil, map[string]string{"X-CSRF-Token": independentToken}); rr.Code != http.StatusForbidden {
		t.Errorf("independent-jar token = %d, want 403", rr.Code)
	}

	goodToken := c.csrfToken()
	independent.csrfToken()
	c.cookies[csrfCookieName] = independent.cookies[csrfCookieName]
	if rr := c.do(http.MethodDelete, "/api/sessions/"+id, nil, map[string]string{"X-CSRF-Token": goodToken}); rr.Code != http.StatusForbidden {
		t.Errorf("replaced CSRF cookie = %d, want 403", rr.Code)
	}

	goodToken = c.csrfToken()
	if rr := c.do(http.MethodDelete, "/api/sessions/"+id, nil, map[string]string{
		"X-CSRF-Token": goodToken,
		"Origin":       "https://hostile.example",
		"Referer":      "https://hostile.example/",
	}); rr.Code != http.StatusForbidden {
		t.Errorf("hostile origin/referer = %d, want 403", rr.Code)
	}
	if rr := c.do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusOK {
		t.Errorf("CSRF denials revoked the session: GET /api/me = %d", rr.Code)
	}
}

func TestBrowserSessionRotationDoesNotRotateCSRFState(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("59595959-5959-4595-8595-595959595959")
	seedCredential(t, s.journalPath, userID, "rotation-csrf@example.com", authTestPassword, "active", true)
	c := newAuthClient(t, s)
	token := c.csrfToken()
	csrfCookieBefore := c.cookies[csrfCookieName].Value
	if rr := c.do(http.MethodPost, "/api/auth/login", loginBody("rotation-csrf@example.com", authTestPassword), map[string]string{"X-CSRF-Token": token}); rr.Code != http.StatusOK {
		t.Fatalf("first login = %d: %s", rr.Code, rr.Body.String())
	}
	firstSession := c.cookies[browserSessionCookieName].Value
	if rr := c.do(http.MethodPost, "/api/auth/login", loginBody("rotation-csrf@example.com", authTestPassword), map[string]string{"X-CSRF-Token": token}); rr.Code != http.StatusOK {
		t.Fatalf("second login with original CSRF state = %d: %s", rr.Code, rr.Body.String())
	}
	if c.cookies[browserSessionCookieName].Value == firstSession {
		t.Fatal("second login did not rotate the Browser session")
	}
	if c.cookies[csrfCookieName].Value != csrfCookieBefore {
		t.Fatal("Browser-session rotation also rotated CSRF cookie state")
	}
	id := decode[sessionsResponse](t, c.do(http.MethodGet, "/api/sessions", nil, nil).Body.Bytes()).Sessions[0].ID
	if rr := c.do(http.MethodDelete, "/api/sessions/"+id, nil, map[string]string{"X-CSRF-Token": token}); rr.Code != http.StatusNoContent {
		t.Fatalf("delete with pre-rotation CSRF token = %d, want 204: %s", rr.Code, rr.Body.String())
	}
}

func TestSessionMutationRateLimitIsSharedAcrossAccountSessions(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("60606060-6060-4606-8606-606060606060")
	seedCredential(t, s.journalPath, userID, "limit-sessions@example.com", authTestPassword, "active", true)
	clients := []*authClient{newAuthClient(t, s), newAuthClient(t, s)}
	for _, c := range clients {
		if rr := c.postCSRF("/api/auth/login", loginBody("limit-sessions@example.com", authTestPassword)); rr.Code != http.StatusOK {
			t.Fatalf("login = %d: %s", rr.Code, rr.Body.String())
		}
	}
	tokens := []string{clients[0].csrfToken(), clients[1].csrfToken()}
	for i := 0; i < 30; i++ {
		clientIndex := i % len(clients)
		rr := clients[clientIndex].do(http.MethodDelete, "/api/sessions/missing", nil,
			map[string]string{"X-CSRF-Token": tokens[clientIndex]})
		if rr.Code != http.StatusNotFound {
			t.Fatalf("mutation %d = %d, want 404 before budget exhaustion: %s", i+1, rr.Code, rr.Body.String())
		}
	}
	rr := clients[0].do(http.MethodDelete, "/api/sessions/missing", nil,
		map[string]string{"X-CSRF-Token": tokens[0]})
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("31st shared mutation = %d Retry-After=%q, want 429 with header: %s", rr.Code, rr.Header().Get("Retry-After"), rr.Body.String())
	}
}

// TestSessionListSurvivesConcurrentRevocationOfItsOwnSession reproduces a
// race: a session revoked (e.g. from another tab) after
// authenticateBrowser has already authorized this request, but before
// the handler's own commitSession idle-timeout refresh runs, makes
// journal.Sessions.Commit return ErrSessionRevoked. handleMe treats that as
// harmless (see its comment); handleSessions must now do the same rather
// than 500 an already-authorized read. The revoke is spliced into the
// pipeline at the exact point a concurrent request would land it, rather
// than raced with goroutines, so the test is deterministic.
func TestSessionListSurvivesConcurrentRevocationOfItsOwnSession(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("62626262-6262-4626-8626-626262626262")
	seedCredential(t, s.journalPath, userID, "race-sessions@example.com", authTestPassword, "active", true)
	c := newAuthClient(t, s)
	c.postCSRF("/api/auth/login", loginBody("race-sessions@example.com", authTestPassword))
	cookie, ok := c.sessionCookie()
	if !ok {
		t.Fatal("no session cookie after login")
	}

	req := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	req.Host = "example.com"
	req.TLS = &tls.ConnectionState{}
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})

	// Mirrors policy.go's PolicyBrowser case (authenticateBrowser +
	// withPrincipal) so the spliced chain matches production, with the
	// revoke landed exactly between authentication and commitSession.
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, err := s.authenticateBrowser(r.Context())
		if err != nil || principal == nil {
			t.Fatalf("authenticateBrowser before revocation = %v, %v", principal, err)
		}
		db := openJournalFile(t, s.journalPath)
		if _, err := db.Exec(`UPDATE browser_sessions SET revoked_at_ms = 1`); err != nil {
			t.Fatal(err)
		}
		if current, err := s.authenticateBrowser(r.Context()); err != nil || current != nil {
			t.Fatalf("authenticateBrowser after revocation = %v, %v", current, err)
		}
		s.handleSessions(w, r.WithContext(withPrincipal(r.Context(), principal)))
	})

	rr := httptest.NewRecorder()
	s.sessionLoadMiddleware(inner).ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/sessions racing its own revocation = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

func TestSessionListRejectsExpiredAndRevokedAuthentication(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("61616161-6161-4616-8616-616161616161")
	seedCredential(t, s.journalPath, userID, "invalid-sessions@example.com", authTestPassword, "active", true)

	for _, tc := range []struct {
		name   string
		mutate func(*sql.DB)
	}{
		{"expired", func(db *sql.DB) { _, _ = db.Exec(`UPDATE browser_sessions SET expires_at_ms = 1`) }},
		{"revoked", func(db *sql.DB) { _, _ = db.Exec(`UPDATE browser_sessions SET revoked_at_ms = 1`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newAuthClient(t, s)
			if rr := c.postCSRF("/api/auth/login", loginBody("invalid-sessions@example.com", authTestPassword)); rr.Code != http.StatusOK {
				t.Fatalf("login = %d: %s", rr.Code, rr.Body.String())
			}
			db := openJournalFile(t, s.journalPath)
			tc.mutate(db)
			if rr := c.do(http.MethodGet, "/api/sessions", nil, nil); rr.Code != http.StatusUnauthorized {
				t.Errorf("GET /api/sessions = %d, want 401", rr.Code)
			}
		})
	}
}
