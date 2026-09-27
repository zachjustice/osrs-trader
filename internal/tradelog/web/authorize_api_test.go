package web

// authorize_api_test.go covers issue #89's GET /api/auth/authorize: the
// loopback PKCE authorization entry point the RuneLite Plugin's external
// browser navigates to. It only ever creates an unowned, 30-minute pending
// request (internal/journal's PluginAuthorizations.Create) -- Browser
// preview/consent (#90), approval/denial (#91) and the code exchange (#92)
// are separate, later slices this ticket does not implement or gate on.

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// validAuthorizeQuery returns a fresh, fully valid query string every case
// below starts from and mutates one field of.
func validAuthorizeQuery() string {
	return "response_type=code&client_id=" + journal.PluginClientID +
		"&redirect_uri=" + urlEscape("http://127.0.0.1:49152/callback") +
		"&code_challenge=" + testAuthorizeChallenge +
		"&code_challenge_method=S256" +
		"&state=xyz-state-value" +
		"&device_name=" + urlEscape("RuneLite desktop")
}

// testAuthorizeChallenge is a fixed, validly-shaped S256 challenge (43-char
// base64url of a 32-byte digest). Its preimage is irrelevant here: this
// package never exchanges a code, only creates the pending request.
const testAuthorizeChallenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"

func urlEscape(s string) string { return url.QueryEscape(s) }

func authorizeRequest(query string) *http.Request {
	return httptest.NewRequest(http.MethodGet, "/api/auth/authorize?"+query, nil)
}

func doAuthorize(t *testing.T, s *Server, query string) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, authorizeRequest(query))
	return rr
}

type authorizeSuccess struct {
	RequestID   string `json:"request_id"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
}

func mustAuthorizeSucceed(t *testing.T, s *Server, query string) authorizeSuccess {
	t.Helper()
	rr := doAuthorize(t, s, query)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize?%s = %d, want 200: %s", query, rr.Code, rr.Body.String())
	}
	return decode[authorizeSuccess](t, rr.Body.Bytes())
}

func pendingAuthorizationRow(t *testing.T, s *Server, requestID string) struct {
	ClientID, RedirectURI, CodeChallenge, Scope, State, DeviceName, Status string
	RequestedDeviceID                                                      sql.NullString
	UserID, DeviceID                                                       sql.NullString
	CreatedAtMs, RequestExpiresAtMs                                        int64
} {
	t.Helper()
	db := openJournalFile(t, s.journalPath)
	var row struct {
		ClientID, RedirectURI, CodeChallenge, Scope, State, DeviceName, Status string
		RequestedDeviceID                                                      sql.NullString
		UserID, DeviceID                                                       sql.NullString
		CreatedAtMs, RequestExpiresAtMs                                        int64
	}
	err := db.QueryRow(`SELECT client_id, redirect_uri, code_challenge, scope, state, device_name,
		requested_device_id, user_id, device_id, status, created_at_ms, request_expires_at_ms
		FROM plugin_authorizations WHERE request_id = ?`, requestID).Scan(
		&row.ClientID, &row.RedirectURI, &row.CodeChallenge, &row.Scope, &row.State, &row.DeviceName,
		&row.RequestedDeviceID, &row.UserID, &row.DeviceID, &row.Status, &row.CreatedAtMs, &row.RequestExpiresAtMs)
	if err != nil {
		t.Fatalf("read plugin_authorizations row %s: %v", requestID, err)
	}
	return row
}

// -- success --------------------------------------------------------------

func TestAuthorizeCreatesAnUnownedPendingRequest(t *testing.T) {
	s := newTestServer(t, nil, nil)
	got := mustAuthorizeSucceed(t, s, validAuthorizeQuery())
	if got.RequestID == "" {
		t.Fatal("response carries no request_id")
	}

	row := pendingAuthorizationRow(t, s, got.RequestID)
	if row.ClientID != journal.PluginClientID {
		t.Errorf("client_id = %q", row.ClientID)
	}
	if row.RedirectURI != "http://127.0.0.1:49152/callback" {
		t.Errorf("redirect_uri = %q", row.RedirectURI)
	}
	if row.CodeChallenge != testAuthorizeChallenge {
		t.Errorf("code_challenge = %q", row.CodeChallenge)
	}
	if row.Scope != journal.PluginDefaultScope {
		t.Errorf("scope = %q, want the default canonical scope for an omitted scope param", row.Scope)
	}
	if row.State != "xyz-state-value" {
		t.Errorf("state = %q", row.State)
	}
	if row.DeviceName != "RuneLite desktop" {
		t.Errorf("device_name = %q", row.DeviceName)
	}
	if row.RequestedDeviceID.Valid {
		t.Errorf("requested_device_id = %v, want NULL for an omitted hint", row.RequestedDeviceID)
	}
	if row.UserID.Valid || row.DeviceID.Valid {
		t.Errorf("a fresh request already has an owner: user_id=%v device_id=%v", row.UserID, row.DeviceID)
	}
	if row.Status != "pending" {
		t.Errorf("status = %q, want pending", row.Status)
	}
	const thirtyMinutesMs = int64(30 * 60 * 1000)
	if row.RequestExpiresAtMs-row.CreatedAtMs != thirtyMinutesMs {
		t.Errorf("request_expires_at_ms - created_at_ms = %d, want %d", row.RequestExpiresAtMs-row.CreatedAtMs, thirtyMinutesMs)
	}
	if got.ExpiresAtMs != row.RequestExpiresAtMs {
		t.Errorf("response expires_at_ms = %d, want the stored %d", got.ExpiresAtMs, row.RequestExpiresAtMs)
	}
}

func TestAuthorizeAcceptsAnExplicitCanonicalScopeSubset(t *testing.T) {
	s := newTestServer(t, nil, nil)
	query := strings.Replace(validAuthorizeQuery(), "&state=", "&scope=recommendations%3Aread+offers%3Awrite&state=", 1)
	got := mustAuthorizeSucceed(t, s, query)
	row := pendingAuthorizationRow(t, s, got.RequestID)
	if row.Scope != "recommendations:read offers:write" {
		t.Errorf("scope = %q", row.Scope)
	}
}

func TestAuthorizeAcceptsACanonicalRequestedDeviceIDHint(t *testing.T) {
	s := newTestServer(t, nil, nil)
	const hint = "3fa85f64-5717-4562-b3fc-2c963f66afa6"
	query := validAuthorizeQuery() + "&requested_device_id=" + hint
	got := mustAuthorizeSucceed(t, s, query)
	row := pendingAuthorizationRow(t, s, got.RequestID)
	if !row.RequestedDeviceID.Valid || row.RequestedDeviceID.String != hint {
		t.Errorf("requested_device_id = %v, want %q", row.RequestedDeviceID, hint)
	}
}

func TestAuthorizeCanonicalizesAnUppercaseRequestedDeviceIDHint(t *testing.T) {
	s := newTestServer(t, nil, nil)
	const upper = "3FA85F64-5717-4562-B3FC-2C963F66AFA6"
	const lower = "3fa85f64-5717-4562-b3fc-2c963f66afa6"
	query := validAuthorizeQuery() + "&requested_device_id=" + upper
	got := mustAuthorizeSucceed(t, s, query)
	row := pendingAuthorizationRow(t, s, got.RequestID)
	if !row.RequestedDeviceID.Valid || row.RequestedDeviceID.String != lower {
		t.Errorf("requested_device_id = %v, want canonical lowercase %q", row.RequestedDeviceID, lower)
	}
}

// TestAuthorizeEachRequestIsIndependentAndRepeatable pins the acceptance
// criterion that opening or repeating the authorization GET performs no
// approval, device creation, restoration, session creation, or code
// issuance -- each hit creates its own independent pending row, and nothing
// else in the journal changes.
func TestAuthorizeEachRequestIsIndependentAndRepeatable(t *testing.T) {
	s := newTestServer(t, nil, nil)
	first := mustAuthorizeSucceed(t, s, validAuthorizeQuery())
	second := mustAuthorizeSucceed(t, s, validAuthorizeQuery())
	if first.RequestID == second.RequestID {
		t.Fatal("two independent authorize calls returned the same request_id")
	}
	pendingAuthorizationRow(t, s, first.RequestID)
	pendingAuthorizationRow(t, s, second.RequestID)

	db := openJournalFile(t, s.journalPath)
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_authorizations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Errorf("plugin_authorizations rows = %d, want 2", count)
	}
	for _, table := range []string{"plugin_devices", "plugin_sessions", "plugin_access_tokens", "plugin_refresh_tokens"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s rows = %d, want 0: opening the authorization GET must create nothing else", table, n)
		}
	}
}

// -- redirect_uri validation ------------------------------------------------

func TestAuthorizeAcceptsIPv4AndIPv6LoopbackAtAnyValidPort(t *testing.T) {
	for _, redirect := range []string{
		"http://127.0.0.1:1/callback",
		"http://127.0.0.1:49152/callback",
		"http://127.0.0.1:65535/callback",
		"http://[::1]:1/callback",
		"http://[::1]:54321/callback",
	} {
		t.Run(redirect, func(t *testing.T) {
			s := newTestServer(t, nil, nil)
			query := strings.Replace(validAuthorizeQuery(), urlEscape("http://127.0.0.1:49152/callback"), urlEscape(redirect), 1)
			got := mustAuthorizeSucceed(t, s, query)
			row := pendingAuthorizationRow(t, s, got.RequestID)
			if row.RedirectURI != redirect {
				t.Errorf("redirect_uri = %q, want %q", row.RedirectURI, redirect)
			}
		})
	}
}

func TestAuthorizeRejectsMalformedRedirectURIs(t *testing.T) {
	for name, redirect := range map[string]string{
		"userinfo":               "http://user:pass@127.0.0.1:8080/callback",
		"fragment":               "http://127.0.0.1:8080/callback#frag",
		"alternate host":         "http://localhost:8080/callback",
		"wrong loopback host":    "http://127.0.0.2:8080/callback",
		"private network host":   "http://192.168.1.1:8080/callback",
		"wildcard host":          "http://0.0.0.0:8080/callback",
		"remote http":            "http://93.184.216.34:8080/callback",
		"https scheme":           "https://127.0.0.1:8080/callback",
		"port zero":              "http://127.0.0.1:0/callback",
		"port too large":         "http://127.0.0.1:65536/callback",
		"non numeric port":       "http://127.0.0.1:abc/callback",
		"missing port":           "http://127.0.0.1/callback",
		"wrong path":             "http://127.0.0.1:8080/other",
		"path missing leading /": "http://127.0.0.1:8080callback",
		"trailing slash path":    "http://127.0.0.1:8080/callback/",
		"extra path segment":     "http://127.0.0.1:8080/callback/extra",
		"double slash path":      "http://127.0.0.1:8080//callback",
		"query string in target": "http://127.0.0.1:8080/callback?x=1",
		"percent-encoded path":   "http://127.0.0.1:8080/%63allback",
		"empty":                  "",
		"not a URL at all":       "not a url",
		"opaque (no authority)":  "http:127.0.0.1:8080/callback",
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t, nil, nil)
			query := strings.Replace(validAuthorizeQuery(), urlEscape("http://127.0.0.1:49152/callback"), urlEscape(redirect), 1)
			rr := doAuthorize(t, s, query)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("redirect_uri=%q => %d, want 422: %s", redirect, rr.Code, rr.Body.String())
			}
			assertNoRowCreated(t, s)
		})
	}
}

func assertNoRowCreated(t *testing.T, s *Server) {
	t.Helper()
	db := openJournalFile(t, s.journalPath)
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_authorizations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("plugin_authorizations rows = %d, want 0: a rejected request must persist nothing", count)
	}
}

// -- protocol field validation ----------------------------------------------

func TestAuthorizeRejectsWrongOrMissingResponseType(t *testing.T) {
	for _, bad := range []string{"token", "", "CODE"} {
		s := newTestServer(t, nil, nil)
		query := strings.Replace(validAuthorizeQuery(), "response_type=code", "response_type="+bad, 1)
		rr := doAuthorize(t, s, query)
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("response_type=%q => %d, want 422: %s", bad, rr.Code, rr.Body.String())
		}
		assertNoRowCreated(t, s)
	}
}

func TestAuthorizeRejectsWrongOrMissingClientID(t *testing.T) {
	for _, bad := range []string{"other-client", "", "flip-runelite-evil"} {
		s := newTestServer(t, nil, nil)
		query := strings.Replace(validAuthorizeQuery(), "client_id="+journal.PluginClientID, "client_id="+bad, 1)
		rr := doAuthorize(t, s, query)
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("client_id=%q => %d, want 422: %s", bad, rr.Code, rr.Body.String())
		}
		assertNoRowCreated(t, s)
	}
}

func TestAuthorizeRejectsNonS256ChallengeMethods(t *testing.T) {
	for _, bad := range []string{"plain", "", "s256", "S256 "} {
		s := newTestServer(t, nil, nil)
		query := strings.Replace(validAuthorizeQuery(), "code_challenge_method=S256", "code_challenge_method="+urlEscape(bad), 1)
		rr := doAuthorize(t, s, query)
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("code_challenge_method=%q => %d, want 422: %s", bad, rr.Code, rr.Body.String())
		}
		assertNoRowCreated(t, s)
	}
}

func TestAuthorizeRejectsMalformedOrPlainCodeChallenge(t *testing.T) {
	for name, bad := range map[string]string{
		"too short":      "abc",
		"not base64url":  strings.Repeat("!", 43),
		"plain verifier": "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~",
		"empty":          "",
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t, nil, nil)
			query := strings.Replace(validAuthorizeQuery(), "code_challenge="+testAuthorizeChallenge, "code_challenge="+urlEscape(bad), 1)
			rr := doAuthorize(t, s, query)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Errorf("code_challenge=%q => %d, want 422: %s", bad, rr.Code, rr.Body.String())
			}
			assertNoRowCreated(t, s)
		})
	}
}

func TestAuthorizeRequiresStateAndDeviceName(t *testing.T) {
	for name, query := range map[string]string{
		"missing state":          strings.Replace(validAuthorizeQuery(), "&state=xyz-state-value", "", 1),
		"blank state":            strings.Replace(validAuthorizeQuery(), "state=xyz-state-value", "state=", 1),
		"missing device_name":    strings.Replace(validAuthorizeQuery(), "&device_name="+urlEscape("RuneLite desktop"), "", 1),
		"blank device_name":      strings.Replace(validAuthorizeQuery(), "device_name="+urlEscape("RuneLite desktop"), "device_name=", 1),
		"whitespace device_name": strings.Replace(validAuthorizeQuery(), "device_name="+urlEscape("RuneLite desktop"), "device_name=%20%20", 1),
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t, nil, nil)
			rr := doAuthorize(t, s, query)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s => %d, want 422: %s", name, rr.Code, rr.Body.String())
			}
			assertNoRowCreated(t, s)
		})
	}
}

func TestAuthorizeRejectsInvalidScopeCombinations(t *testing.T) {
	for name, scope := range map[string]string{
		"unknown scope":    "admin",
		"duplicate scope":  "offers%3Awrite+offers%3Awrite",
		"reordered scopes": "offers%3Awrite+trades%3Aread",
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t, nil, nil)
			query := strings.Replace(validAuthorizeQuery(), "&state=", "&scope="+scope+"&state=", 1)
			rr := doAuthorize(t, s, query)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Errorf("scope=%q => %d, want 422: %s", scope, rr.Code, rr.Body.String())
			}
			assertNoRowCreated(t, s)
		})
	}
}

func TestAuthorizeRejectsMalformedRequestedDeviceID(t *testing.T) {
	for name, bad := range map[string]string{
		"not a uuid":       "not-a-uuid",
		"urn form":         "urn%3Auuid%3A3fa85f64-5717-4562-b3fc-2c963f66afa6",
		"missing hyphens":  "3fa85f6457174562b3fc2c963f66afa6",
		"too short":        "3fa85f64-5717-4562-b3fc-2c963f66af",
		"trailing garbage": "3fa85f64-5717-4562-b3fc-2c963f66afa6x",
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t, nil, nil)
			query := validAuthorizeQuery() + "&requested_device_id=" + bad
			rr := doAuthorize(t, s, query)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Errorf("requested_device_id=%q => %d, want 422: %s", bad, rr.Code, rr.Body.String())
			}
			assertNoRowCreated(t, s)
		})
	}
}

// -- duplicate and unrecognized parameters -----------------------------------

func TestAuthorizeRejectsDuplicateProtocolParameters(t *testing.T) {
	for _, dup := range []string{
		"&response_type=code", "&client_id=" + journal.PluginClientID,
		"&redirect_uri=" + urlEscape("http://127.0.0.1:1/callback"),
		"&code_challenge=" + testAuthorizeChallenge, "&code_challenge_method=S256",
		"&state=another-state", "&device_name=Other",
	} {
		s := newTestServer(t, nil, nil)
		rr := doAuthorize(t, s, validAuthorizeQuery()+dup)
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("duplicate %q => %d, want 422: %s", dup, rr.Code, rr.Body.String())
		}
		assertNoRowCreated(t, s)
	}
}

func TestAuthorizeIgnoresUnrecognizedParameters(t *testing.T) {
	s := newTestServer(t, nil, nil)
	query := validAuthorizeQuery() + "&foo=bar&foo=baz&access_token=should-be-ignored"
	mustAuthorizeSucceed(t, s, query)
}

func TestAuthorizeRejectsMalformedQueryString(t *testing.T) {
	s := newTestServer(t, nil, nil)
	rr := doAuthorize(t, s, "state=%zz")
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("malformed query = %d, want 422: %s", rr.Code, rr.Body.String())
	}
}

// -- credentials the Plugin must never be able to submit here ---------------

func TestAuthorizeRejectsForbiddenPluginSuppliedFields(t *testing.T) {
	for name, extra := range map[string]string{
		"user_id":       "&user_id=11111111-1111-4111-8111-111111111111",
		"code_verifier": "&code_verifier=abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789",
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t, nil, nil)
			// These are simply unrecognized parameters this route ignores --
			// the point of this test is that they have NO EFFECT: no owner is
			// ever attached and the pending row still has none.
			got := mustAuthorizeSucceed(t, s, validAuthorizeQuery()+extra)
			row := pendingAuthorizationRow(t, s, got.RequestID)
			if row.UserID.Valid {
				t.Errorf("%s smuggled an owner onto a pending request: %v", name, row.UserID)
			}
		})
	}
}

// -- response headers and Browser-session independence ----------------------

func TestAuthorizeResponseIsNoStoreThroughSecureHandler(t *testing.T) {
	s := secureTestServer(t)
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/auth/authorize?"+validAuthorizeQuery()))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := rr.Header().Get("Vary"); got != "Cookie, Authorization" {
		t.Errorf("Vary = %q, want Cookie, Authorization", got)
	}
}

// TestAuthorizeBehavesIdenticallyForAnonymousAndSignedInCallers pins that
// this entry point never consults Browser session state at all: an
// anonymous caller and a fully verified, signed-in caller both simply
// create the same shape of unowned pending request. Deciding what an
// authenticated caller sees next belongs to #90's preview route.
func TestAuthorizeBehavesIdenticallyForAnonymousAndSignedInCallers(t *testing.T) {
	s := secureTestServer(t)
	const authorizeSignedInOwner = "89898989-8989-4989-8989-898989898989"
	seedCredential(t, s.journalPath, authorizeSignedInOwner, "authorize-signedin@example.com", authTestPassword, "active", true)
	client := loginAs(t, s, "authorize-signedin@example.com")

	anonRR := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(anonRR, secureRequest(http.MethodGet, "/api/auth/authorize?"+validAuthorizeQuery()))
	if anonRR.Code != http.StatusOK {
		t.Fatalf("anonymous entry = %d, want 200: %s", anonRR.Code, anonRR.Body.String())
	}

	signedInRR := client.do(http.MethodGet, "/api/auth/authorize?"+validAuthorizeQuery(), nil, nil)
	if signedInRR.Code != http.StatusOK {
		t.Fatalf("signed-in entry = %d, want 200: %s", signedInRR.Code, signedInRR.Body.String())
	}

	anon := decode[authorizeSuccess](t, anonRR.Body.Bytes())
	signedIn := decode[authorizeSuccess](t, signedInRR.Body.Bytes())
	if anon.RequestID == signedIn.RequestID {
		t.Fatal("anonymous and signed-in entries produced the same request_id")
	}
	for _, id := range []string{anon.RequestID, signedIn.RequestID} {
		row := pendingAuthorizationRow(t, s, id)
		if row.UserID.Valid || row.Status != "pending" {
			t.Errorf("request %s = %+v, want an unowned pending row regardless of caller session state", id, row)
		}
	}
}
