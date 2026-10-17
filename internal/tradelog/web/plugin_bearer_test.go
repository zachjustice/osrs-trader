package web

// plugin_bearer_test.go covers issue #93's Plugin bearer middleware through
// SecureHandler -- the real production entry point, exactly like
// offers_api_test.go's own reasoning for Browser sessions: PolicyPlugin is
// now a REAL check, so the interesting failures (a foreign Account's token,
// a scope the session was never granted, a revoked session) only exist on
// this path. Every bearer credential here is minted through the real
// authorize -> approve -> exchange chain (token_api_test.go's helpers), never
// hand-seeded, so what is under test is the same credential a RuneLite
// Plugin would actually present.

import (
	"bytes"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// approvedCodeWithScope is approvedCode (token_api_test.go) parameterized by
// the requested scope, so a test can mint a credential deliberately missing
// offers:write.
func approvedCodeWithScope(t *testing.T, s *Server, client *authClient, scope string) (code, redirectURI string) {
	t.Helper()
	values := url.Values{
		"response_type":         {"code"},
		"client_id":             {journal.PluginClientID},
		"redirect_uri":          {"http://127.0.0.1:49152/callback"},
		"code_challenge":        {testAuthorizeChallenge},
		"code_challenge_method": {"S256"},
		"state":                 {"xyz-state-value"},
		"device_name":           {"RuneLite"},
	}
	if scope != "" {
		values.Set("scope", scope)
	}
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/auth/authorize?"+values.Encode()))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	created := decode[authorizeSuccess](t, rr.Body.Bytes())
	approval := decisionPOST(client, "/api/auth/authorize/approve", created.RequestID)
	if approval.Code != http.StatusSeeOther {
		t.Fatalf("approval = %d: %s", approval.Code, approval.Body.String())
	}
	location, err := url.Parse(approval.Header().Get("Location"))
	if err != nil {
		t.Fatalf("approval Location %q: %v", approval.Header().Get("Location"), err)
	}
	code = location.Query().Get("code")
	if code == "" {
		t.Fatalf("approval Location carried no code: %q", approval.Header().Get("Location"))
	}
	location.RawQuery = ""
	return code, location.String()
}

// issuePluginBearer drives the whole PKCE chain for one verified Browser
// client and returns a real, usable Plugin access token carrying scope (the
// canonical default -- every fixed scope -- when scope is "").
func issuePluginBearer(t *testing.T, s *Server, client *authClient, scope string) string {
	t.Helper()
	code, redirect := approvedCodeWithScope(t, s, client, scope)
	rr := postToken(t, s, tokenForm(code, redirect, testTokenVerifier).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("token exchange = %d: %s", rr.Code, rr.Body.String())
	}
	token := decode[tokenResponse](t, rr.Body.Bytes()).AccessToken
	bearerOwners.Store(token, client.owner)
	return token
}

// bearerOwners maps every token issuePluginBearer minted to the Account
// that approved it.
var bearerOwners sync.Map

// bearerChar is a Portfolio route under the seeded Character (seedCharacter)
// of the Account that approved token. Any other token, an empty one included,
// is refused before a Character is resolved, so it gets the test Account's.
func bearerChar(token, suffix string) string {
	if owner, ok := bearerOwners.Load(token); ok && owner.(auth.UserID) != "" {
		return charPath(owner.(auth.UserID), suffix)
	}
	return charPath(testOwnerID, suffix)
}

// pluginRequest builds a bearer-authenticated request against SecureHandler,
// carrying no Browser cookie -- exactly like the Plugin's own HTTP client.
func pluginRequest(method, path string, body []byte, token string) *http.Request {
	var req *http.Request
	if body == nil {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, bytes.NewReader(body))
	}
	req.Host = "example.com"
	req.TLS = &tls.ConnectionState{}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func pushOffersAsPlugin(t *testing.T, s *Server, token string, uuid string) *httptest.ResponseRecorder {
	t.Helper()
	payload := parentUploadBody(parentJSON(uuid, "BOUGHT", 100))
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodPost, bearerChar(token, "/offers"), []byte(payload), token))
	return rr
}

// TestPluginBearerScopesOfferUploadsToTheIssuingAccount is issue #93's central
// proof: two Accounts, each with their own Plugin bearer credential, push
// offers through the SAME server -- a third Account (testOwnerID, which
// mustNewServer seeds) never receives either push, and each Account's own
// Browser session sees only its own uuid, never the other's.
func TestPluginBearerScopesOfferUploadsToTheIssuingAccount(t *testing.T) {
	s := secureTestServer(t)
	const (
		bearerOwnerA = auth.UserID("c1c1c1c1-c1c1-4c1c-8c1c-c1c1c1c1c1c1")
		bearerOwnerB = auth.UserID("d2d2d2d2-d2d2-4d2d-8d2d-d2d2d2d2d2d2")
	)
	seedCredential(t, s.journalPath, bearerOwnerA, "bearer-a@example.com", authTestPassword, "active", true)
	seedCharacter(t, s.journalPath, bearerOwnerA)
	seedCredential(t, s.journalPath, bearerOwnerB, "bearer-b@example.com", authTestPassword, "active", true)
	seedCharacter(t, s.journalPath, bearerOwnerB)
	clientA := loginAs(t, s, "bearer-a@example.com")
	clientB := loginAs(t, s, "bearer-b@example.com")
	tokenA := issuePluginBearer(t, s, clientA, "")
	tokenB := issuePluginBearer(t, s, clientB, "")

	if rr := pushOffersAsPlugin(t, s, tokenA, "alice-offer"); rr.Code != http.StatusOK {
		t.Fatalf("A push = %d: %s", rr.Code, rr.Body.String())
	}
	if rr := pushOffersAsPlugin(t, s, tokenB, "bob-offer"); rr.Code != http.StatusOK {
		t.Fatalf("B push = %d: %s", rr.Code, rr.Body.String())
	}

	rowsA := decode[characterOffersBody](t, clientA.do(http.MethodGet, clientA.char("/offers"), nil, nil).Body.Bytes()).Offers
	if len(rowsA) != 1 || rowsA[0]["uuid"] != "alice-offer" {
		t.Errorf("A's ledger = %+v, want exactly one row uuid=alice-offer", rowsA)
	}
	rowsB := decode[characterOffersBody](t, clientB.do(http.MethodGet, clientB.char("/offers"), nil, nil).Body.Bytes()).Offers
	if len(rowsB) != 1 || rowsB[0]["uuid"] != "bob-offer" {
		t.Errorf("B's ledger = %+v, want exactly one row uuid=bob-offer", rowsB)
	}

	// The third Account (testOwnerID) received NEITHER push: a handler that
	// picked an owner of its own instead of the caller's Principal would have
	// written both pushes here instead.
	configOwner, err := openJournal(t, s.journalPath).ForUser(testOwnerID)
	if err != nil {
		t.Fatalf("ForUser(testOwnerID): %v", err)
	}
	offers, err := mustTestPortfolio(t, configOwner).Offers().AllOffers()
	if err != nil {
		t.Fatalf("AllOffers: %v", err)
	}
	if len(offers) != 0 {
		t.Errorf("the third Account's ledger = %+v, want empty -- offer uploads must never fall back to it", offers)
	}
}

// TestPluginBearerRefusesMalformedUnknownAndMissingCredentialsUniformly pins
// the acceptance criterion that a missing header, a malformed scheme, and an
// unknown (well-formed but never-issued) token all collapse into the same
// 401 authentication_required -- indistinguishable from outside this
// package, exactly like journal.ErrInvalidPluginAccessToken's own contract.
func TestPluginBearerRefusesMalformedUnknownAndMissingCredentialsUniformly(t *testing.T) {
	s := secureTestServer(t)
	for name, authorization := range map[string]string{
		"missing header":            "",
		"wrong scheme":              "Basic dXNlcjpwYXNz",
		"bearer with empty token":   "Bearer ",
		"bearer with short token":   "Bearer short",
		"bearer with unknown token": "Bearer " + strings.Repeat("A", 43),
	} {
		t.Run(name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := pluginRequest(http.MethodPost, charPath(testOwnerID, "/offers"), []byte(`[]`), "")
			if authorization != "" {
				req.Header.Set("Authorization", authorization)
			}
			s.SecureHandler().ServeHTTP(rr, req)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("%s: status = %d, want 401: %s", name, rr.Code, rr.Body.String())
			}
			if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "authentication_required" {
				t.Errorf("%s: code = %q, want authentication_required", name, got)
			}
		})
	}
}

// TestPluginBearerRefusesInsufficientScope pins the 403 half of the
// acceptance criterion: a token that authenticates successfully but was
// never granted offers:write must not reach the write handler.
func TestPluginBearerRefusesInsufficientScope(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("e3e3e3e3-e3e3-4e3e-8e3e-e3e3e3e3e3e3")
	seedCredential(t, s.journalPath, owner, "scoped@example.com", authTestPassword, "active", true)
	seedCharacter(t, s.journalPath, owner)
	client := loginAs(t, s, "scoped@example.com")
	// Canonical subset preserving protocol order, deliberately omitting
	// offers:write.
	token := issuePluginBearer(t, s, client, "recommendations:read trades:read decisions:write")

	rr := pushOffersAsPlugin(t, s, token, "should-not-land")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403: %s", rr.Code, rr.Body.String())
	}
	if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "insufficient_scope" {
		t.Errorf("code = %q, want insufficient_scope", got)
	}

	scoped, err := openJournal(t, s.journalPath).ForUser(owner)
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	offers, err := mustTestPortfolio(t, scoped).Offers().AllOffers()
	if err != nil {
		t.Fatalf("AllOffers: %v", err)
	}
	if len(offers) != 0 {
		t.Errorf("offers = %+v, want none written for a scope-refused push", offers)
	}
}

// TestPluginBearerRejectsMalformedStoredScopeOnTheNextRequest proves a token
// does not retain the scope it had when issued. A malformed CURRENT session
// scope containing offers:write is an invalid credential, not an expanded
// capability, while TestPluginBearerRefusesInsufficientScope above covers a
// valid narrowed scope's distinct 403 response.
func TestPluginBearerRejectsMalformedStoredScopeOnTheNextRequest(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("e5e5e5e5-e5e5-4e5e-8e5e-e5e5e5e5e5e5")
	seedCredential(t, s.journalPath, owner, "malformed-scope@example.com", authTestPassword, "active", true)
	seedCharacter(t, s.journalPath, owner)
	token := issuePluginBearer(t, s, loginAs(t, s, "malformed-scope@example.com"), "")

	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`UPDATE plugin_sessions SET scope = 'offers:write bogus' WHERE user_id = ?`, string(owner)); err != nil {
		t.Fatalf("corrupt plugin session scope: %v", err)
	}

	rr := pushOffersAsPlugin(t, s, token, "must-not-land")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("push with malformed stored scope = %d, want 401: %s", rr.Code, rr.Body.String())
	}
	if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "authentication_required" {
		t.Errorf("error code = %q, want authentication_required", got)
	}
}

// TestPluginRouteWithoutRecordedScopeFailsClosed protects the request path as
// well as registration: even an accidentally corrupted registry entry must
// never turn a fixed-scope capability into the any-live-session semantics of
// GET /api/me.
func TestPluginRouteWithoutRecordedScopeFailsClosed(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("e4e4e4e4-e4e4-4e4e-8e4e-e4e4e4e4e4e4")
	seedCredential(t, s.journalPath, owner, "missing-scope@example.com", authTestPassword, "active", true)
	seedCharacter(t, s.journalPath, owner)
	token := issuePluginBearer(t, s, loginAs(t, s, "missing-scope@example.com"), "")

	delete(s.pluginScopes, "POST /api/characters/{character_id}/offers")
	rr := pushOffersAsPlugin(t, s, token, "must-not-land")
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("scope-less Plugin route = %d, want 500 fail-closed response: %s", rr.Code, rr.Body.String())
	}

	scoped, err := openJournal(t, s.journalPath).ForUser(owner)
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	offers, err := mustTestPortfolio(t, scoped).Offers().AllOffers()
	if err != nil {
		t.Fatalf("AllOffers: %v", err)
	}
	if len(offers) != 0 {
		t.Errorf("offers = %+v, want none written through a scope-less Plugin route", offers)
	}
}

// TestPluginBearerRevocationTakesEffectOnTheVeryNextRequest is the "no
// caching" acceptance criterion: a one-hour token never becomes
// self-authorizing merely because its expiry has not arrived -- revoking the
// Plugin session it belongs to must deny the very next request, well before
// that expiry.
func TestPluginBearerRevocationTakesEffectOnTheVeryNextRequest(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("f4f4f4f4-f4f4-4f4f-8f4f-f4f4f4f4f4f4")
	seedCredential(t, s.journalPath, owner, "revoked@example.com", authTestPassword, "active", true)
	seedCharacter(t, s.journalPath, owner)
	client := loginAs(t, s, "revoked@example.com")
	token := issuePluginBearer(t, s, client, "")

	if rr := pushOffersAsPlugin(t, s, token, "before-revoke"); rr.Code != http.StatusOK {
		t.Fatalf("push before revocation = %d: %s", rr.Code, rr.Body.String())
	}

	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`UPDATE plugin_sessions SET revoked_at_ms = 1 WHERE user_id = ?`, string(owner)); err != nil {
		t.Fatalf("revoke session: %v", err)
	}

	rr := pushOffersAsPlugin(t, s, token, "after-revoke")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("push after revocation = %d, want 401: %s", rr.Code, rr.Body.String())
	}

	scoped, err := openJournal(t, s.journalPath).ForUser(owner)
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	offers, err := mustTestPortfolio(t, scoped).Offers().AllOffers()
	if err != nil {
		t.Fatalf("AllOffers: %v", err)
	}
	if len(offers) != 1 || offers[0].UUID != "before-revoke" {
		t.Errorf("offers = %+v, want exactly the pre-revocation push", offers)
	}
}

// TestPluginBearerRefusesCredentialFromADeactivatedAccountOnTheNextRequest
// pins the same "reload current state" contract from the Account side: a
// still-unexpired, unrevoked token stops authenticating the moment the
// Account it names is deactivated.
func TestPluginBearerRefusesCredentialFromADeactivatedAccountOnTheNextRequest(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("a5a5a5a5-a5a5-4a5a-8a5a-a5a5a5a5a5a5")
	seedCredential(t, s.journalPath, owner, "deactivated@example.com", authTestPassword, "active", true)
	seedCharacter(t, s.journalPath, owner)
	client := loginAs(t, s, "deactivated@example.com")
	token := issuePluginBearer(t, s, client, "")

	if rr := pushOffersAsPlugin(t, s, token, "still-active"); rr.Code != http.StatusOK {
		t.Fatalf("push while active = %d: %s", rr.Code, rr.Body.String())
	}

	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`UPDATE users SET status = 'deactivated' WHERE user_id = ?`, string(owner)); err != nil {
		t.Fatalf("deactivate account: %v", err)
	}

	rr := pushOffersAsPlugin(t, s, token, "after-deactivation")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("push after deactivation = %d, want 401: %s", rr.Code, rr.Body.String())
	}
}

// TestPluginBearerCombinedWithCookieIsAmbiguous pins that a request carrying
// both a bearer header and a Browser cookie is refused before Principal
// selection, uniformly across the whole surface -- checkCredentialConflict
// runs ahead of the policy switch, so this holds for a Plugin route exactly
// as TestSecureHandlerRejectsSimultaneousCookieAndBearer already pins it for
// a Public one.
func TestPluginBearerCombinedWithCookieIsAmbiguous(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("b6b6b6b6-b6b6-4b6b-8b6b-b6b6b6b6b6b6")
	seedCredential(t, s.journalPath, owner, "ambiguous@example.com", authTestPassword, "active", true)
	seedCharacter(t, s.journalPath, owner)
	client := loginAs(t, s, "ambiguous@example.com")
	token := issuePluginBearer(t, s, client, "")

	req := pluginRequest(http.MethodPost, bearerChar(token, "/offers"), []byte(`[]`), token)
	cookie, ok := client.sessionCookie()
	if !ok {
		t.Fatal("no Browser session cookie after login")
	}
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rr.Code, rr.Body.String())
	}
	if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "ambiguous_credentials" {
		t.Errorf("code = %q, want ambiguous_credentials", got)
	}
}
