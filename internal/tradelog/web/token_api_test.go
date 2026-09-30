package web

// token_api_test.go covers issue #92's POST /api/auth/token through
// SecureHandler -- the real production entry point, since several of this
// route's own rules (a refused cookie, a refused bearer header, the
// no-store headers) only mean something on the path a deployment serves.
// The full request -> consent -> redirect -> exchange chain against a
// compiled HTTPS process is e2e/cli_web_token_test.go's job; what lives here
// is the handler's grammar, its single sanitized invalid_grant outcome, and
// the exact closed success shape.

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// testTokenVerifier and testAuthorizeChallenge are RFC 7636 Appendix B's own
// worked example: the challenge authorize_api_test.go already uses is
// base64url(SHA-256(this verifier)). Reusing the published vector means the
// S256 arithmetic under test is checkable against the standard rather than
// against this suite's own output.
const testTokenVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"

// tokenForm returns a fully valid form body every case below mutates one
// field of.
func tokenForm(code, redirectURI, verifier string) url.Values {
	return url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {journal.PluginClientID},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
}

// postToken submits body as a form-encoded token request from an
// unauthenticated client, exactly as the Plugin's own HTTP client would: no
// cookie jar, no CSRF token, no Authorization header.
func postToken(t *testing.T, s *Server, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/token", strings.NewReader(body))
	req.Host = "example.com"
	req.TLS = &tls.ConnectionState{}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		if v == "" {
			req.Header.Del(k)
			continue
		}
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	return rr
}

// approvedCode drives the real chain -- GET /api/auth/authorize, then the
// verified Browser Principal's POST /api/auth/authorize/approve -- and
// returns the code and redirect URI the Plugin's loopback listener would have
// received, so nothing below fabricates a code the server never issued.
func approvedCode(t *testing.T, s *Server, client *authClient) (code, redirectURI string) {
	t.Helper()
	created := previewCreateAuthorization(t, s, "RuneLite desktop", "")
	rr := decisionPOST(client, "/api/auth/authorize/approve", created.RequestID)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("approval = %d: %s", rr.Code, rr.Body.String())
	}
	location, err := url.Parse(rr.Header().Get("Location"))
	if err != nil {
		t.Fatalf("approval Location %q: %v", rr.Header().Get("Location"), err)
	}
	code = location.Query().Get("code")
	if code == "" {
		t.Fatalf("approval Location carried no code: %q", rr.Header().Get("Location"))
	}
	location.RawQuery = ""
	return code, location.String()
}

func TestTokenExchangeReturnsTheExactClosedCredentialShape(t *testing.T) {
	s, client := previewServer(t)
	code, redirect := approvedCode(t, s, client)

	rr := postToken(t, s, tokenForm(code, redirect, testTokenVerifier).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("exchange = %d: %s", rr.Code, rr.Body.String())
	}
	got := decode[tokenResponse](t, rr.Body.Bytes())
	if got.AccessToken == "" || got.AccessToken == code {
		t.Errorf("access_token = %q, want a fresh credential distinct from the code", got.AccessToken)
	}
	if got.TokenType != "Bearer" {
		t.Errorf("token_type = %q, want Bearer", got.TokenType)
	}
	if got.ExpiresIn != 43200 {
		t.Errorf("expires_in = %d, want 43200 (12 hours)", got.ExpiresIn)
	}
	if got.Scope != journal.PluginDefaultScope {
		t.Errorf("scope = %q, want the granted scope %q", got.Scope, journal.PluginDefaultScope)
	}
	if h := rr.Header().Get("Cache-Control"); h != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", h)
	}
	if h := rr.Header().Get("Pragma"); h != "no-cache" {
		t.Errorf("Pragma = %q, want no-cache", h)
	}

	// The wire shape is closed: no refresh token, Account id, device id,
	// session id, request id, code, or verifier may appear anywhere in it,
	// and no Set-Cookie may accompany it.
	body := rr.Body.String()
	for _, key := range []string{"refresh_token", "user_id", "device_id", "session_id", "request_id", "code_verifier"} {
		if strings.Contains(body, key) {
			t.Errorf("response carries %q: %s", key, body)
		}
	}
	for _, secret := range []string{string(previewOwner), code, testTokenVerifier} {
		if strings.Contains(body, secret) {
			t.Errorf("response leaks %q: %s", secret, body)
		}
	}
	if cookies := rr.Result().Cookies(); len(cookies) != 0 {
		t.Errorf("response set %d cookies, want none", len(cookies))
	}

	// Exactly one Plugin session and access digest, and no refresh row at all.
	db := openJournalFile(t, s.journalPath)
	for table, want := range map[string]int{"plugin_sessions": 1, "plugin_access_tokens": 1, "plugin_refresh_tokens": 0} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != want {
			t.Errorf("%s rows = %d (want %d), %v", table, n, want, err)
		}
	}
	var owner, scope string
	if err := db.QueryRow(`SELECT user_id, scope FROM plugin_sessions`).Scan(&owner, &scope); err != nil {
		t.Fatal(err)
	}
	if owner != string(previewOwner) || scope != journal.PluginDefaultScope {
		t.Errorf("session bound to %q/%q, want the approving Principal's own grant", owner, scope)
	}
}

// TestTokenExchangeSanitizesEveryGrantFailureIdentically is the acceptance
// criterion's core: replay, an unknown code, a malformed code, the wrong
// verifier, a redirect mismatch, an expired code, a revoked device, and an
// ineligible Account produce ONE response -- same status, same code, same
// description -- so a caller holding part of a binding cannot learn which
// part is missing. Each case also creates no credential family.
func TestTokenExchangeSanitizesEveryGrantFailureIdentically(t *testing.T) {
	type failure struct {
		name string
		// setup mutates the server state for this case and returns the form to
		// submit. code/redirect are a freshly approved, unused pair.
		setup func(t *testing.T, s *Server, code, redirect string) url.Values
	}
	cases := []failure{
		{"unknown code", func(t *testing.T, s *Server, _, redirect string) url.Values {
			return tokenForm("EhYaXbRcSdTeUfVgWhXiYjZk0l1m2n3o4p5q6r7s8t9", redirect, testTokenVerifier)
		}},
		{"malformed code", func(t *testing.T, s *Server, _, redirect string) url.Values {
			return tokenForm("not-a-code", redirect, testTokenVerifier)
		}},
		{"wrong verifier", func(t *testing.T, s *Server, code, redirect string) url.Values {
			return tokenForm(code, redirect, strings.Repeat("z", len(testTokenVerifier)))
		}},
		{"redirect mismatch", func(t *testing.T, s *Server, code, redirect string) url.Values {
			return tokenForm(code, redirect+"/", testTokenVerifier)
		}},
		{"replay", func(t *testing.T, s *Server, code, redirect string) url.Values {
			form := tokenForm(code, redirect, testTokenVerifier)
			if rr := postToken(t, s, form.Encode(), nil); rr.Code != http.StatusOK {
				t.Fatalf("first exchange = %d: %s", rr.Code, rr.Body.String())
			}
			return form
		}},
		{"expired code", func(t *testing.T, s *Server, code, redirect string) url.Values {
			// One millisecond past the decision is the earliest expiry the
			// schema's own CHECK permits, and it is already in the past.
			db := openJournalFile(t, s.journalPath)
			if _, err := db.Exec(`UPDATE plugin_authorizations
				SET code_expires_at_ms = decided_at_ms + 1 WHERE status = 'approved'`); err != nil {
				t.Fatal(err)
			}
			return tokenForm(code, redirect, testTokenVerifier)
		}},
		{"revoked device", func(t *testing.T, s *Server, code, redirect string) url.Values {
			db := openJournalFile(t, s.journalPath)
			if _, err := db.Exec(`UPDATE plugin_devices SET revoked_at_ms = 1 WHERE user_id = ?`, string(previewOwner)); err != nil {
				t.Fatal(err)
			}
			return tokenForm(code, redirect, testTokenVerifier)
		}},
		{"ineligible account", func(t *testing.T, s *Server, code, redirect string) url.Values {
			db := openJournalFile(t, s.journalPath)
			if _, err := db.Exec(`UPDATE users SET status = 'disabled' WHERE user_id = ?`, string(previewOwner)); err != nil {
				t.Fatal(err)
			}
			return tokenForm(code, redirect, testTokenVerifier)
		}},
	}
	var reference string
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, client := previewServer(t)
			code, redirect := approvedCode(t, s, client)
			form := tc.setup(t, s, code, redirect)
			// The replay case's own first exchange legitimately created one
			// family; every other case must create none.
			db := openJournalFile(t, s.journalPath)
			var before int
			if err := db.QueryRow(`SELECT count(*) FROM plugin_sessions`).Scan(&before); err != nil {
				t.Fatal(err)
			}

			rr := postToken(t, s, form.Encode(), nil)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rr.Code, rr.Body.String())
			}
			got := decode[oauthErrorBody](t, rr.Body.Bytes())
			if got.Error != "invalid_grant" {
				t.Errorf("error = %q, want invalid_grant", got.Error)
			}
			body := strings.TrimSpace(rr.Body.String())
			if reference == "" {
				reference = body
			} else if body != reference {
				t.Errorf("response body = %s, want byte-identical to every other grant failure (%s)", body, reference)
			}
			for table, want := range map[string]int{"plugin_sessions": before, "plugin_access_tokens": before, "plugin_refresh_tokens": 0} {
				var n int
				if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != want {
					t.Errorf("%s rows = %d (want %d), %v", table, n, want, err)
				}
			}
		})
	}
}

// TestTokenExchangeRefusesEveryOtherKindOfCredentialAndBody walks the
// acceptance criterion's refusal list. Each case must be answered before the
// grant is looked at, so a live code is submitted with each one and must
// survive: a refused request consumes nothing.
func TestTokenExchangeRefusesEveryOtherKindOfCredentialAndBody(t *testing.T) {
	for _, tc := range []struct {
		name          string
		body          string
		headers       map[string]string
		target        string
		wantStatus    int
		wantError     string
		wantChallenge string
	}{
		{name: "browser cookie", headers: map[string]string{"Cookie": browserSessionCookieName + "=whatever"},
			wantStatus: http.StatusBadRequest, wantError: "invalid_request"},
		{name: "bearer header", headers: map[string]string{"Authorization": "Bearer something"},
			wantStatus: http.StatusUnauthorized, wantError: "invalid_client", wantChallenge: "Bearer"},
		{name: "basic client authentication", headers: map[string]string{"Authorization": "Basic ZmxpcC1ydW5lbGl0ZTpzZWNyZXQ="},
			wantStatus: http.StatusUnauthorized, wantError: "invalid_client", wantChallenge: `Basic realm="flip"`},
		{name: "query credentials", target: "/api/auth/token?code=leaked",
			wantStatus: http.StatusBadRequest, wantError: "invalid_request"},
		{name: "json body", headers: map[string]string{"Content-Type": "application/json"},
			body:       `{"grant_type":"authorization_code"}`,
			wantStatus: http.StatusUnsupportedMediaType, wantError: "invalid_request"},
		{name: "no content type", headers: map[string]string{"Content-Type": ""},
			wantStatus: http.StatusUnsupportedMediaType, wantError: "invalid_request"},
		{name: "oversized body", body: "padding=" + strings.Repeat("x", int(maxTokenRequestBodyBytes)+1),
			wantStatus: http.StatusRequestEntityTooLarge, wantError: "invalid_request"},
		{name: "empty body", body: "",
			wantStatus: http.StatusBadRequest, wantError: "invalid_request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, client := previewServer(t)
			code, redirect := approvedCode(t, s, client)
			body := tc.body
			if body == "" && tc.name != "empty body" {
				body = tokenForm(code, redirect, testTokenVerifier).Encode()
			}
			var rr *httptest.ResponseRecorder
			if tc.target != "" {
				req := httptest.NewRequest(http.MethodPost, tc.target, strings.NewReader(body))
				req.Host = "example.com"
				req.TLS = &tls.ConnectionState{}
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				rr = httptest.NewRecorder()
				s.SecureHandler().ServeHTTP(rr, req)
			} else {
				rr = postToken(t, s, body, tc.headers)
			}
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if got := decode[oauthErrorBody](t, rr.Body.Bytes()).Error; got != tc.wantError {
				t.Errorf("error = %q, want %q", got, tc.wantError)
			}
			if got := rr.Header().Get("WWW-Authenticate"); got != tc.wantChallenge {
				t.Errorf("WWW-Authenticate = %q, want %q", got, tc.wantChallenge)
			}
			if h := rr.Header().Get("Cache-Control"); h != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store even on a refusal", h)
			}
			// Nothing was consumed: the code still works.
			if rr := postToken(t, s, tokenForm(code, redirect, testTokenVerifier).Encode(), nil); rr.Code != http.StatusOK {
				t.Errorf("code after a refused request = %d, want it untouched: %s", rr.Code, rr.Body.String())
			}
		})
	}
}

// TestTokenExchangeMiddlewareDenialsUseOAuthErrors covers the two denials
// that SecureHandler can issue before handleTokenExchange: the shared
// credential-conflict rule and the canonical-origin transport check. The
// endpoint's documented error schema still applies at either boundary.
func TestTokenExchangeMiddlewareDenialsUseOAuthErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*http.Request)
	}{
		{
			name: "cookie and authorization header conflict",
			mutate: func(req *http.Request) {
				req.AddCookie(&http.Cookie{Name: browserSessionCookieName, Value: "browser-session"})
				req.Header.Set("Authorization", "Bearer plugin-credential")
			},
		},
		{
			name: "canonical origin mismatch",
			mutate: func(req *http.Request) {
				req.Host = "attacker.example.com"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := previewServer(t)
			req := httptest.NewRequest(http.MethodPost, "/api/auth/token", nil)
			req.Host = "example.com"
			req.TLS = &tls.ConnectionState{}
			tc.mutate(req)
			rr := httptest.NewRecorder()
			s.SecureHandler().ServeHTTP(rr, req)

			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rr.Code, rr.Body.String())
			}
			if got := decode[oauthErrorBody](t, rr.Body.Bytes()).Error; got != "invalid_request" {
				t.Errorf("OAuth error = %q, want invalid_request: %s", got, rr.Body.String())
			}
			if got := rr.Header().Get("Pragma"); got != "no-cache" {
				t.Errorf("Pragma = %q, want no-cache", got)
			}
		})
	}
}

// TestTokenExchangeRefusesRecognizedParametersItDoesNotHonor pins the
// difference between the parameters this route refuses and the ones it must
// ignore. A recognized OAuth parameter this endpoint does not honor is an
// error (silently dropping it would leave the caller's wrong belief about
// scope, client authentication, polling, or owner selection standing);
// anything genuinely unrecognized is ignored, which RFC 6749 §3.2 requires.
func TestTokenExchangeRefusesRecognizedParametersItDoesNotHonor(t *testing.T) {
	for _, param := range []struct{ key, value string }{
		{"client_secret", "not-a-real-secret"},
		{"client_assertion", "x"},
		{"client_assertion_type", "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		{"scope", journal.PluginDefaultScope},
		{"device_code", "x"},
		{"refresh_token", "x"},
		{"device_id", "3fa85f64-5717-4562-b3fc-2c963f66afa6"},
		{"requested_device_id", "3fa85f64-5717-4562-b3fc-2c963f66afa6"},
		{"user_id", "90909090-9090-4909-8909-909090909090"},
		{"owner_id", "90909090-9090-4909-8909-909090909090"},
		{"account_id", "90909090-9090-4909-8909-909090909090"},
	} {
		t.Run("refuses "+param.key, func(t *testing.T) {
			s, client := previewServer(t)
			code, redirect := approvedCode(t, s, client)
			form := tokenForm(code, redirect, testTokenVerifier)
			form.Set(param.key, param.value)
			rr := postToken(t, s, form.Encode(), nil)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rr.Code, rr.Body.String())
			}
			if got := decode[oauthErrorBody](t, rr.Body.Bytes()).Error; got != "invalid_request" {
				t.Errorf("error = %q, want invalid_request", got)
			}
			if rr := postToken(t, s, tokenForm(code, redirect, testTokenVerifier).Encode(), nil); rr.Code != http.StatusOK {
				t.Errorf("code after a refused parameter = %d, want it untouched: %s", rr.Code, rr.Body.String())
			}
		})
	}

	t.Run("ignores an unrecognized parameter", func(t *testing.T) {
		s, client := previewServer(t)
		code, redirect := approvedCode(t, s, client)
		form := tokenForm(code, redirect, testTokenVerifier)
		form.Set("some_future_extension", "value")
		if rr := postToken(t, s, form.Encode(), nil); rr.Code != http.StatusOK {
			t.Fatalf("exchange with an unrecognized parameter = %d, want 200: %s", rr.Code, rr.Body.String())
		}
	})
}

// TestTokenExchangeRejectsRepeatedAndWrongProtocolParameters covers the
// remaining grammar: a duplicate of ANY key (RFC 6749 §3.2 forbids a repeated
// parameter, and resolving one would make the exchange depend on which parser
// read it), a grant this build does not implement, and a client id that is
// not the one fixed public client.
func TestTokenExchangeRejectsRepeatedAndWrongProtocolParameters(t *testing.T) {
	s, client := previewServer(t)
	code, redirect := approvedCode(t, s, client)
	valid := tokenForm(code, redirect, testTokenVerifier)

	for _, key := range []string{"grant_type", "client_id", "code", "redirect_uri", "code_verifier", "unrecognized"} {
		t.Run("duplicate "+key, func(t *testing.T) {
			// An unrecognized key would otherwise be IGNORED, so repeat it
			// twice with real values: the duplicate rule covers every key, not
			// only the five this handler reads.
			body := valid.Encode() + "&" + url.QueryEscape(key) + "=" + url.QueryEscape(valid.Get(key))
			if key == "unrecognized" {
				body = valid.Encode() + "&unrecognized=first&unrecognized=second"
			}
			rr := postToken(t, s, body, nil)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rr.Code, rr.Body.String())
			}
			if got := decode[oauthErrorBody](t, rr.Body.Bytes()).Error; got != "invalid_request" {
				t.Errorf("error = %q, want invalid_request", got)
			}
		})
	}

	for _, tc := range []struct {
		name, key, value, wantError string
	}{
		{"device code grant", "grant_type", "urn:ietf:params:oauth:grant-type:device_code", "unsupported_grant_type"},
		{"refresh grant", "grant_type", "refresh_token", "unsupported_grant_type"},
		{"password grant", "grant_type", "password", "unsupported_grant_type"},
		{"missing grant type", "grant_type", "", "invalid_request"},
		{"unknown client", "client_id", "some-other-client", "invalid_client"},
		{"missing client", "client_id", "", "invalid_client"},
		{"missing code", "code", "", "invalid_request"},
		{"missing redirect", "redirect_uri", "", "invalid_request"},
		{"missing verifier", "code_verifier", "", "invalid_request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := url.Values{}
			for k, v := range valid {
				form[k] = append([]string(nil), v...)
			}
			if tc.value == "" {
				form.Del(tc.key)
			} else {
				form.Set(tc.key, tc.value)
			}
			rr := postToken(t, s, form.Encode(), nil)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rr.Code, rr.Body.String())
			}
			if got := decode[oauthErrorBody](t, rr.Body.Bytes()).Error; got != tc.wantError {
				t.Errorf("error = %q, want %q", got, tc.wantError)
			}
		})
	}

	// Every case above was refused before the grant was examined, so the code
	// is still live.
	if rr := postToken(t, s, valid.Encode(), nil); rr.Code != http.StatusOK {
		t.Fatalf("code after every refused request = %d, want it untouched: %s", rr.Code, rr.Body.String())
	}
}

// TestTokenExchangeRejectsAVerifierOfTheWrongSyntax pins that verifier SYNTAX
// failures are indistinguishable from a wrong-but-well-formed verifier: RFC
// 7636 §4.1 fixes the 43-128 unreserved-character grammar, and a caller must
// not learn from the response whether its verifier was rejected for shape or
// for value.
func TestTokenExchangeRejectsAVerifierOfTheWrongSyntax(t *testing.T) {
	for _, verifier := range []string{
		strings.Repeat("a", 42),       // one character too short
		strings.Repeat("a", 129),      // one character too long
		strings.Repeat("a", 42) + "+", // outside the unreserved set
		strings.Repeat("a", 42) + "/", // ditto
		strings.Repeat("a", 42) + "=", // base64 padding is not unreserved
		strings.Repeat("a", 42) + " ", // whitespace
	} {
		t.Run(strconv.Itoa(len(verifier))+" characters", func(t *testing.T) {
			s, client := previewServer(t)
			code, redirect := approvedCode(t, s, client)
			rr := postToken(t, s, tokenForm(code, redirect, verifier).Encode(), nil)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rr.Code, rr.Body.String())
			}
			if got := decode[oauthErrorBody](t, rr.Body.Bytes()); got.Error != "invalid_grant" || got.ErrorDescription != tokenInvalidGrantDetail {
				t.Errorf("error = %+v, want the same sanitized invalid_grant as a wrong verifier", got)
			}
		})
	}
}

// TestTokenExchangeConcurrentRedemptionsHaveExactlyOneWinner drives the same
// code from several goroutines at once against real SQLite. One caller gets a
// credential; every other gets the ordinary sanitized invalid_grant, and the
// journal holds exactly one session and one access digest.
func TestTokenExchangeConcurrentRedemptionsHaveExactlyOneWinner(t *testing.T) {
	s, client := previewServer(t)
	code, redirect := approvedCode(t, s, client)
	const attempts = 4
	body := tokenForm(code, redirect, testTokenVerifier).Encode()

	var wg sync.WaitGroup
	statuses := make([]int, attempts)
	bodies := make([]string, attempts)
	for i := range statuses {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rr := postToken(t, s, body, nil)
			statuses[i], bodies[i] = rr.Code, rr.Body.String()
		}(i)
	}
	wg.Wait()

	winners := 0
	for i, status := range statuses {
		switch status {
		case http.StatusOK:
			winners++
		case http.StatusBadRequest:
			if got := decode[oauthErrorBody](t, []byte(bodies[i])).Error; got != "invalid_grant" {
				t.Errorf("loser %d error = %q, want invalid_grant", i, got)
			}
		default:
			t.Fatalf("attempt %d = %d: %s", i, status, bodies[i])
		}
	}
	if winners != 1 {
		t.Fatalf("winners = %d, want exactly 1: %v", winners, statuses)
	}
	db := openJournalFile(t, s.journalPath)
	for table := range map[string]struct{}{"plugin_sessions": {}, "plugin_access_tokens": {}} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s rows = %d, %v, want exactly 1", table, n, err)
		}
	}
}

// TestTokenExchangeIsRateLimitedPerClientAddress pins the budget: one address
// exhausts its own, and the refusal carries Retry-After in this route's OAuth
// error schema rather than the package-wide {detail, code} one.
func TestTokenExchangeIsRateLimitedPerClientAddress(t *testing.T) {
	s, _ := previewServer(t)
	body := tokenForm("EhYaXbRcSdTeUfVgWhXiYjZk0l1m2n3o4p5q6r7s8t9",
		"http://127.0.0.1:49152/callback", testTokenVerifier).Encode()
	var limited *httptest.ResponseRecorder
	for i := 0; i < tokenExchangeLimiterConfig.Burst+1; i++ {
		rr := postToken(t, s, body, nil)
		if rr.Code == http.StatusTooManyRequests {
			limited = rr
			break
		}
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("attempt %d = %d: %s", i, rr.Code, rr.Body.String())
		}
	}
	if limited == nil {
		t.Fatalf("no attempt was limited within %d tries", tokenExchangeLimiterConfig.Burst+1)
	}
	if limited.Header().Get("Retry-After") == "" {
		t.Error("rate-limited response carried no Retry-After")
	}
	if got := decode[oauthErrorBody](t, limited.Body.Bytes()).Error; got != "slow_down" {
		t.Errorf("error = %q, want slow_down", got)
	}
}

// TestTokenExchangeCredentialAuthenticatesAsPluginNeverAsBrowserIdentity pins
// both halves of "no Browser identity" for the credential this route mints.
// Issue #93 wires up the bearer verifier GET /api/me accepts, so the token
// now DOES authenticate -- but only as a Plugin Principal on the routes that
// explicitly accept one (PolicyBrowserOrPlugin), never as a substitute
// Browser session: a strictly-Browser route (PolicyBrowser) consults only the
// cookie, never Authorization, so the identical bearer credential is refused
// there exactly as no credential at all would be.
func TestTokenExchangeCredentialAuthenticatesAsPluginNeverAsBrowserIdentity(t *testing.T) {
	s, client := previewServer(t)
	code, redirect := approvedCode(t, s, client)
	rr := postToken(t, s, tokenForm(code, redirect, testTokenVerifier).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("exchange = %d: %s", rr.Code, rr.Body.String())
	}
	accessToken := decode[tokenResponse](t, rr.Body.Bytes()).AccessToken

	meReq := secureRequest(http.MethodGet, "/api/me")
	meReq.Header.Set("Authorization", "Bearer "+accessToken)
	me := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(me, meReq)
	if me.Code != http.StatusOK {
		t.Fatalf("GET /api/me with the issued bearer = %d, want 200: %s", me.Code, me.Body.String())
	}
	got := decode[meResponse](t, me.Body.Bytes())
	if got.AuthKind != "plugin" || got.DeviceID == nil || *got.DeviceID == "" {
		t.Errorf("GET /api/me = %+v, want auth_kind plugin with a non-empty device_id", got)
	}

	sessionsReq := secureRequest(http.MethodGet, "/api/sessions")
	sessionsReq.Header.Set("Authorization", "Bearer "+accessToken)
	sessions := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(sessions, sessionsReq)
	if sessions.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/sessions (Browser-only) with a Plugin bearer = %d, want 401: %s", sessions.Code, sessions.Body.String())
	}
}

// TestTokenExchangeRollsBackEveryWriteOnAFailedAuditInsert is the HTTP-level
// half of the failure-injection criterion (internal/journal's own
// pluginAuthorizationWriteHook covers each earlier stage). The audit event is
// the LAST intended write, so failing it proves the whole set rolls back
// together: the code is still unconsumed, no session or access digest exists,
// and the response carries no credential at all.
func TestTokenExchangeRollsBackEveryWriteOnAFailedAuditInsert(t *testing.T) {
	s, client := previewServer(t)
	code, redirect := approvedCode(t, s, client)
	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`CREATE TRIGGER fail_plugin_token_exchange BEFORE INSERT ON security_events
		WHEN NEW.event_type = 'plugin.token_exchange' BEGIN SELECT RAISE(FAIL, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	rr := postToken(t, s, tokenForm(code, redirect, testTokenVerifier).Encode(), nil)
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rr.Code, rr.Body.String())
	}
	if got := decode[oauthErrorBody](t, rr.Body.Bytes()); got.Error != "server_error" || strings.Contains(got.ErrorDescription, "injected") {
		t.Errorf("error = %+v, want a sanitized server_error", got)
	}
	if strings.Contains(rr.Body.String(), "access_token") {
		t.Errorf("failed exchange returned a credential: %s", rr.Body.String())
	}
	for table := range map[string]struct{}{"plugin_sessions": {}, "plugin_access_tokens": {}} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s rows = %d, %v, want nothing created", table, n, err)
		}
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM plugin_authorizations`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "approved" {
		t.Errorf("code status after rollback = %q, want it left approved", status)
	}

	if _, err := db.Exec(`DROP TRIGGER fail_plugin_token_exchange`); err != nil {
		t.Fatal(err)
	}
	if rr := postToken(t, s, tokenForm(code, redirect, testTokenVerifier).Encode(), nil); rr.Code != http.StatusOK {
		t.Fatalf("retry after the injected failure = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

// TestTokenExchangeRefusesAtTheSharedSessionCap pins the capacity recheck's
// HTTP face. An approved code reserves one slot, so the cap can only be
// genuinely exceeded by state created outside this exchange -- and when it is,
// the exchange is refused without consuming the code, in this route's own
// error schema.
func TestTokenExchangeRefusesAtTheSharedSessionCap(t *testing.T) {
	s, client := previewServer(t)
	code, redirect := approvedCode(t, s, client)
	db := openJournalFile(t, s.journalPath)
	// One short of the cap: the Principal's own login session fills the last
	// slot, so the Account sits exactly AT the cap with the code's reservation
	// on top of it.
	for i := 0; i < journal.MaxActiveSessionsPerAccount-1; i++ {
		if _, err := db.Exec(`INSERT INTO browser_sessions
			(token_hash, session_id, user_id, data, created_at_ms, last_seen_at_ms, expires_at_ms, authenticated_at_ms, user_agent_label)
			VALUES (?, ?, ?, X'00', 1, 1, 99999999999999, 1, 'seeded')`,
			"cap-hash"+strconv.Itoa(i), "cap-session"+strconv.Itoa(i), string(previewOwner)); err != nil {
			t.Fatal(err)
		}
	}
	rr := postToken(t, s, tokenForm(code, redirect, testTokenVerifier).Encode(), nil)
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", rr.Code, rr.Body.String())
	}
	if got := decode[oauthErrorBody](t, rr.Body.Bytes()).Error; got != "access_denied" {
		t.Errorf("error = %q, want access_denied", got)
	}
	if strings.Contains(rr.Body.String(), "access_token") {
		t.Errorf("refused exchange returned a credential: %s", rr.Body.String())
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_sessions`).Scan(&n); err != nil || n != 0 {
		t.Errorf("plugin_sessions = %d, %v, want nothing created", n, err)
	}

	// Freeing one slot lets the same, still-unconsumed code through.
	if _, err := db.Exec(`DELETE FROM browser_sessions WHERE session_id = 'cap-session0'`); err != nil {
		t.Fatal(err)
	}
	if rr := postToken(t, s, tokenForm(code, redirect, testTokenVerifier).Encode(), nil); rr.Code != http.StatusOK {
		t.Fatalf("exchange after freeing a slot = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}
