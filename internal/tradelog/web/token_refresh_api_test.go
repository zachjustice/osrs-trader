package web

// token_refresh_api_test.go covers the refresh_token grant of POST
// /api/auth/token (issue #232, ADR 0012) through SecureHandler: its grammar,
// its closed success shape, rotation inside one Plugin session, and the one
// sanitized invalid_grant for every refusal, reuse included. The journal's
// own tests pin the rotation transaction; e2e/cli_web_plugin_refresh_test.go
// drives restart and expiry against a compiled process.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

func newRefreshRequestID(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func refreshForm(refreshToken, requestID string) url.Values {
	return url.Values{
		"grant_type":         {"refresh_token"},
		"client_id":          {journal.PluginClientID},
		"refresh_token":      {refreshToken},
		"refresh_request_id": {requestID},
	}
}

// connectedPlugin runs authorize, approve and the code exchange, returning
// what a Plugin keeps.
func connectedPlugin(t *testing.T, s *Server, client *authClient) tokenResponse {
	t.Helper()
	code, redirect := approvedCode(t, s, client)
	rr := postToken(t, s, tokenForm(code, redirect, testTokenVerifier).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("exchange = %d: %s", rr.Code, rr.Body.String())
	}
	return decode[tokenResponse](t, rr.Body.Bytes())
}

func meWithBearer(t *testing.T, s *Server, bearer string) *httptest.ResponseRecorder {
	t.Helper()
	req := secureRequest(http.MethodGet, "/api/me")
	req.Header.Set("Authorization", "Bearer "+bearer)
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	return rr
}

func assertOAuthInvalidGrant(t *testing.T, rr *httptest.ResponseRecorder) {
	t.Helper()
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rr.Code, rr.Body.String())
	}
	got := decode[oauthErrorBody](t, rr.Body.Bytes())
	if got.Error != "invalid_grant" || got.ErrorDescription != tokenInvalidGrantDetail {
		t.Fatalf("error = %+v, want the one sanitized invalid_grant", got)
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rr.Header().Get("Cache-Control"))
	}
}

func TestTokenExchangeAlsoIssuesARefreshCredential(t *testing.T) {
	s, client := previewServer(t)
	issued := connectedPlugin(t, s, client)
	if issued.RefreshToken == "" || issued.RefreshToken == issued.AccessToken {
		t.Fatalf("exchange refresh_token = %q, want a credential distinct from the access token", issued.RefreshToken)
	}
	if issued.ExpiresIn != 43200 {
		t.Errorf("expires_in = %d, want the unchanged 12-hour access lifetime", issued.ExpiresIn)
	}
}

func TestRefreshGrantRotatesWithinTheSamePluginIdentity(t *testing.T) {
	s, client := previewServer(t)
	first := connectedPlugin(t, s, client)
	before := decode[meResponse](t, meWithBearer(t, s, first.AccessToken).Body.Bytes())

	rr := postToken(t, s, refreshForm(first.RefreshToken, newRefreshRequestID(t)).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("refresh = %d: %s", rr.Code, rr.Body.String())
	}
	if rr.Header().Get("Cache-Control") != "no-store" || rr.Header().Get("Pragma") != "no-cache" {
		t.Errorf("refresh cache headers = %q/%q, want no-store/no-cache", rr.Header().Get("Cache-Control"), rr.Header().Get("Pragma"))
	}
	if cookies := rr.Result().Cookies(); len(cookies) != 0 {
		t.Errorf("refresh set %d cookies", len(cookies))
	}
	second := decode[tokenResponse](t, rr.Body.Bytes())
	if second.AccessToken == "" || second.AccessToken == first.AccessToken ||
		second.RefreshToken == "" || second.RefreshToken == first.RefreshToken {
		t.Fatal("refresh did not return a fresh access and refresh credential")
	}
	if second.TokenType != "Bearer" || second.ExpiresIn != 43200 || second.Scope != first.Scope {
		t.Errorf("refresh = %s/%d/%q, want Bearer, 12 hours and the session's scope %q",
			second.TokenType, second.ExpiresIn, second.Scope, first.Scope)
	}
	body := rr.Body.String()
	for _, key := range []string{"user_id", "device_id", "session_id", "request_id", string(previewOwner)} {
		if strings.Contains(body, key) {
			t.Errorf("refresh response carries %q", key)
		}
	}

	after := meWithBearer(t, s, second.AccessToken)
	if after.Code != http.StatusOK {
		t.Fatalf("GET /api/me with the refreshed bearer = %d: %s", after.Code, after.Body.String())
	}
	got := decode[meResponse](t, after.Body.Bytes())
	if got.AuthKind != "plugin" || got.User.UserID != before.User.UserID || *got.DeviceID != *before.DeviceID {
		t.Errorf("refreshed identity = %+v, want the same Account and Linked device as before", got)
	}
	if rr := meWithBearer(t, s, first.AccessToken); rr.Code != http.StatusOK {
		t.Errorf("earlier access credential after a refresh = %d, want still usable until its expiry", rr.Code)
	}

	db := openJournalFile(t, s.journalPath)
	var sessions int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_sessions`).Scan(&sessions); err != nil || sessions != 1 {
		t.Errorf("plugin_sessions = %d, %v; a refresh must not create a session", sessions, err)
	}
}

func TestRefreshGrantReuseRevokesTheFamilyBehindOneSanitizedRefusal(t *testing.T) {
	s, client := previewServer(t)
	first := connectedPlugin(t, s, client)
	rr := postToken(t, s, refreshForm(first.RefreshToken, newRefreshRequestID(t)).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("refresh = %d: %s", rr.Code, rr.Body.String())
	}
	second := decode[tokenResponse](t, rr.Body.Bytes())

	unknown := connectedPlugin(t, s, client)
	unknown.RefreshToken = strings.Repeat("A", len(unknown.RefreshToken))
	// An unknown credential is refused exactly like reuse, and revokes nothing.
	assertOAuthInvalidGrant(t, postToken(t, s, refreshForm(unknown.RefreshToken, newRefreshRequestID(t)).Encode(), nil))
	if rr := meWithBearer(t, s, second.AccessToken); rr.Code != http.StatusOK {
		t.Fatalf("an unknown refresh credential affected another family: %d", rr.Code)
	}

	assertOAuthInvalidGrant(t, postToken(t, s, refreshForm(first.RefreshToken, newRefreshRequestID(t)).Encode(), nil))
	for name, bearer := range map[string]string{"original": first.AccessToken, "refreshed": second.AccessToken} {
		if rr := meWithBearer(t, s, bearer); rr.Code != http.StatusUnauthorized {
			t.Errorf("%s access credential after reuse = %d, want 401", name, rr.Code)
		}
	}
	assertOAuthInvalidGrant(t, postToken(t, s, refreshForm(second.RefreshToken, newRefreshRequestID(t)).Encode(), nil))
}

func TestRefreshGrantGrammar(t *testing.T) {
	s, client := previewServer(t)
	issued := connectedPlugin(t, s, client)
	valid := refreshForm(issued.RefreshToken, newRefreshRequestID(t))

	for _, tc := range []struct {
		name      string
		mutate    func(url.Values)
		wantError string
	}{
		{"scope selection", func(f url.Values) { f.Set("scope", "trades:read") }, "invalid_request"},
		{"code of the other grant", func(f url.Values) { f.Set("code", "x") }, "invalid_request"},
		{"verifier of the other grant", func(f url.Values) { f.Set("code_verifier", testTokenVerifier) }, "invalid_request"},
		{"device id", func(f url.Values) { f.Set("device_id", "3fa85f64-5717-4562-b3fc-2c963f66afa6") }, "invalid_request"},
		{"owner id", func(f url.Values) { f.Set("user_id", string(previewOwner)) }, "invalid_request"},
		{"client secret", func(f url.Values) { f.Set("client_secret", "x") }, "invalid_request"},
		{"missing request id", func(f url.Values) { f.Del("refresh_request_id") }, "invalid_request"},
		{"missing refresh token", func(f url.Values) { f.Del("refresh_token") }, "invalid_request"},
		{"other client", func(f url.Values) { f.Set("client_id", "other") }, "invalid_client"},
		{"short request id", func(f url.Values) { f.Set("refresh_request_id", "abc") }, "invalid_grant"},
		{"malformed refresh token", func(f url.Values) { f.Set("refresh_token", "not a credential") }, "invalid_grant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := url.Values{}
			for k, v := range valid {
				form[k] = append([]string(nil), v...)
			}
			tc.mutate(form)
			rr := postToken(t, s, form.Encode(), nil)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rr.Code, rr.Body.String())
			}
			if got := decode[oauthErrorBody](t, rr.Body.Bytes()).Error; got != tc.wantError {
				t.Errorf("error = %q, want %q", got, tc.wantError)
			}
		})
	}
	t.Run("duplicate request id", func(t *testing.T) {
		rr := postToken(t, s, valid.Encode()+"&refresh_request_id="+newRefreshRequestID(t), nil)
		if rr.Code != http.StatusBadRequest || decode[oauthErrorBody](t, rr.Body.Bytes()).Error != "invalid_request" {
			t.Fatalf("duplicate = %d: %s", rr.Code, rr.Body.String())
		}
	})
	t.Run("refresh parameter on the code grant", func(t *testing.T) {
		code, redirect := approvedCode(t, s, client)
		form := tokenForm(code, redirect, testTokenVerifier)
		form.Set("refresh_token", issued.RefreshToken)
		rr := postToken(t, s, form.Encode(), nil)
		if rr.Code != http.StatusBadRequest || decode[oauthErrorBody](t, rr.Body.Bytes()).Error != "invalid_request" {
			t.Fatalf("code grant with a refresh credential = %d: %s", rr.Code, rr.Body.String())
		}
	})
	t.Run("a bearer header is client authentication", func(t *testing.T) {
		rr := postToken(t, s, valid.Encode(), map[string]string{"Authorization": "Bearer " + issued.AccessToken})
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("refresh with a bearer header = %d: %s", rr.Code, rr.Body.String())
		}
	})

	// Nothing above reached the journal's rotation, so the credential still
	// rotates.
	if rr := postToken(t, s, valid.Encode(), nil); rr.Code != http.StatusOK {
		t.Fatalf("refresh after every refused request = %d: %s", rr.Code, rr.Body.String())
	}
}

func TestRefreshGrantHasItsOwnRateLimit(t *testing.T) {
	s, _ := previewServer(t)
	body := refreshForm(strings.Repeat("A", 43), newRefreshRequestID(t)).Encode()
	var limited *httptest.ResponseRecorder
	for i := 0; i < tokenRefreshLimiterConfig.Burst+1; i++ {
		rr := postToken(t, s, body, nil)
		if rr.Code == http.StatusTooManyRequests {
			limited = rr
			break
		}
		assertOAuthInvalidGrant(t, rr)
	}
	if limited == nil {
		t.Fatalf("no refresh was limited within %d tries", tokenRefreshLimiterConfig.Burst+1)
	}
	if limited.Header().Get("Retry-After") == "" || decode[oauthErrorBody](t, limited.Body.Bytes()).Error != "slow_down" {
		t.Errorf("limited refresh = %v %s", limited.Header(), limited.Body.String())
	}
	// The code exchange keeps its own budget.
	rr := postToken(t, s, tokenForm(strings.Repeat("A", 43), "http://127.0.0.1:49152/callback", testTokenVerifier).Encode(), nil)
	if rr.Code == http.StatusTooManyRequests {
		t.Fatal("exhausting the refresh budget limited the code exchange")
	}
}

// setNowMs freezes the server clock (internal/clock's FLIP_NOW seam).
func setNowMs(t *testing.T, ms int64) {
	t.Helper()
	t.Setenv("FLIP_NOW", strconv.FormatFloat(float64(ms)/1000, 'f', 3, 64))
}

func TestRefreshGrantRetryRecoversTheSamePair(t *testing.T) {
	start := time.Now().UnixMilli()
	setNowMs(t, start)
	s, client := previewServer(t)
	first := connectedPlugin(t, s, client)
	id := newRefreshRequestID(t)
	setNowMs(t, start+1_000)
	rr := postToken(t, s, refreshForm(first.RefreshToken, id).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("refresh = %d: %s", rr.Code, rr.Body.String())
	}
	lost := decode[tokenResponse](t, rr.Body.Bytes())

	setNowMs(t, start+2*60*60*1000)
	rr = postToken(t, s, refreshForm(first.RefreshToken, id).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("retry = %d: %s", rr.Code, rr.Body.String())
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Error("recovery response is cacheable")
	}
	recovered := decode[tokenResponse](t, rr.Body.Bytes())
	if recovered.AccessToken != lost.AccessToken || recovered.RefreshToken != lost.RefreshToken || recovered.Scope != lost.Scope {
		t.Fatal("retry did not recover the same pair")
	}
	// The remaining lifetime is recalculated, never extended.
	if want := lost.ExpiresIn - 2*60*60 + 1; recovered.ExpiresIn != want {
		t.Errorf("recovered expires_in = %d, want the remaining %d", recovered.ExpiresIn, want)
	}
	if me := meWithBearer(t, s, recovered.AccessToken); me.Code != http.StatusOK {
		t.Fatalf("GET /api/me with the recovered bearer = %d", me.Code)
	}
}

func TestRefreshGrantRecoveryOfAnExpiredAccessCredentialCarriesOnlyTheRefreshCredential(t *testing.T) {
	start := time.Now().UnixMilli()
	setNowMs(t, start)
	s, client := previewServer(t)
	first := connectedPlugin(t, s, client)
	id := newRefreshRequestID(t)
	rr := postToken(t, s, refreshForm(first.RefreshToken, id).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("refresh = %d: %s", rr.Code, rr.Body.String())
	}
	lost := decode[tokenResponse](t, rr.Body.Bytes())

	setNowMs(t, start+lost.ExpiresIn*1000)
	rr = postToken(t, s, refreshForm(first.RefreshToken, id).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("retry after access expiry = %d: %s", rr.Code, rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if _, has := body["access_token"]; has {
		t.Error("an expired recovered access credential was advertised")
	}
	if _, has := body["expires_in"]; has {
		t.Error("expires_in present without an access credential")
	}
	if body["refresh_token"] != lost.RefreshToken || body["token_type"] != "Bearer" || body["scope"] != lost.Scope || len(body) != 3 {
		t.Fatalf("access-less recovery = %v, want exactly token_type, scope and the same refresh_token", body)
	}
	// The client rotates the recovered refresh credential again.
	rr = postToken(t, s, refreshForm(lost.RefreshToken, newRefreshRequestID(t)).Encode(), nil)
	if rr.Code != http.StatusOK || decode[tokenResponse](t, rr.Body.Bytes()).AccessToken == "" {
		t.Fatalf("rotation after an access-less recovery = %d: %s", rr.Code, rr.Body.String())
	}
}

func TestRefreshGrantStaleRetryRevokesBehindTheSanitizedRefusal(t *testing.T) {
	start := time.Now().UnixMilli()
	setNowMs(t, start)
	s, client := previewServer(t)
	first := connectedPlugin(t, s, client)
	id := newRefreshRequestID(t)
	rr := postToken(t, s, refreshForm(first.RefreshToken, id).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("refresh = %d: %s", rr.Code, rr.Body.String())
	}
	lost := decode[tokenResponse](t, rr.Body.Bytes())

	setNowMs(t, start+24*60*60*1000)
	assertOAuthInvalidGrant(t, postToken(t, s, refreshForm(first.RefreshToken, id).Encode(), nil))
	assertOAuthInvalidGrant(t, postToken(t, s, refreshForm(lost.RefreshToken, newRefreshRequestID(t)).Encode(), nil))
}

func TestRefreshGrantWithAnUnavailableKeyIsRetryable(t *testing.T) {
	s, client := previewServer(t)
	first := connectedPlugin(t, s, client)
	id := newRefreshRequestID(t)
	rr := postToken(t, s, refreshForm(first.RefreshToken, id).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("refresh = %d: %s", rr.Code, rr.Body.String())
	}
	lost := decode[tokenResponse](t, rr.Body.Bytes())

	keys := s.security.RecoveryKeys
	s.security.RecoveryKeys = auth.StaticRecoveryKeys{}
	for name, form := range map[string]url.Values{
		"recovery": refreshForm(first.RefreshToken, id),
		"rotation": refreshForm(lost.RefreshToken, newRefreshRequestID(t)),
	} {
		rr := postToken(t, s, form.Encode(), nil)
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s without its key = %d, want 503: %s", name, rr.Code, rr.Body.String())
		}
		got := decode[oauthErrorBody](t, rr.Body.Bytes())
		if got.Error != "temporarily_unavailable" || rr.Header().Get("Retry-After") == "" || rr.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s without its key = %+v (Retry-After %q), want a retryable temporarily_unavailable", name, got, rr.Header().Get("Retry-After"))
		}
	}
	s.security.RecoveryKeys = keys
	rr = postToken(t, s, refreshForm(first.RefreshToken, id).Encode(), nil)
	if rr.Code != http.StatusOK || decode[tokenResponse](t, rr.Body.Bytes()).RefreshToken != lost.RefreshToken {
		t.Fatalf("recovery once the key is back = %d: %s", rr.Code, rr.Body.String())
	}
}
