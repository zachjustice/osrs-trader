package web

// token_revoke_api_test.go covers POST /api/auth/revoke through
// SecureHandler: a refresh credential, current or a consumed predecessor,
// ends its own family with no access credential; every well-formed request is
// answered alike; the grammar refuses anything that could select an owner;
// and the route has its own budget. The journal's tests pin the transaction;
// e2e/cli_web_plugin_logout_test.go drives a compiled process.

import (
	"bytes"
	"crypto/tls"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

func revokeForm(token string) url.Values {
	return url.Values{"client_id": {journal.PluginClientID}, "token": {token}}
}

func postRevoke(t *testing.T, s *Server, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/revoke", strings.NewReader(body))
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

// assertRevokeAnswered is the one answer every well-formed revocation gets,
// whether or not it named a live family.
func assertRevokeAnswered(t *testing.T, rr *httptest.ResponseRecorder) {
	t.Helper()
	if rr.Code != http.StatusOK || rr.Body.Len() != 0 {
		t.Fatalf("revoke = %d %q, want 200 with no body", rr.Code, rr.Body.String())
	}
	if rr.Header().Get("Cache-Control") != "no-store" || rr.Header().Get("Pragma") != "no-cache" {
		t.Errorf("revoke cache headers = %q/%q, want no-store/no-cache", rr.Header().Get("Cache-Control"), rr.Header().Get("Pragma"))
	}
	if cookies := rr.Result().Cookies(); len(cookies) != 0 {
		t.Errorf("revoke set %d cookies", len(cookies))
	}
}

func TestRevokeEndsTheFamilyOfACurrentRefreshCredentialWithoutAccess(t *testing.T) {
	s, client := previewServer(t)
	first := connectedPlugin(t, s, client)
	rr := postToken(t, s, refreshForm(first.RefreshToken, newRefreshRequestID(t)).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("refresh = %d: %s", rr.Code, rr.Body.String())
	}
	second := decode[tokenResponse](t, rr.Body.Bytes())

	assertRevokeAnswered(t, postRevoke(t, s, revokeForm(second.RefreshToken).Encode(), nil))

	for name, bearer := range map[string]string{"original": first.AccessToken, "refreshed": second.AccessToken} {
		if rr := meWithBearer(t, s, bearer); rr.Code != http.StatusUnauthorized {
			t.Errorf("%s access credential after logout = %d, want 401", name, rr.Code)
		}
	}
	assertOAuthInvalidGrant(t, postToken(t, s, refreshForm(second.RefreshToken, newRefreshRequestID(t)).Encode(), nil))
	// The Linked device stays, so the next Connect may restore it.
	db := openJournalFile(t, s.journalPath)
	var live int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_devices WHERE revoked_at_ms IS NULL`).Scan(&live); err != nil || live != 1 {
		t.Errorf("live Linked devices after logout = %d, %v; want 1", live, err)
	}
}

func TestRevokeAcceptsTheConsumedPredecessorOfALostRefresh(t *testing.T) {
	s, client := previewServer(t)
	first := connectedPlugin(t, s, client)
	id := newRefreshRequestID(t)
	rr := postToken(t, s, refreshForm(first.RefreshToken, id).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("refresh = %d: %s", rr.Code, rr.Body.String())
	}
	// The Plugin never received this answer.
	lost := decode[tokenResponse](t, rr.Body.Bytes())

	assertRevokeAnswered(t, postRevoke(t, s, revokeForm(first.RefreshToken).Encode(), nil))

	if rr := meWithBearer(t, s, lost.AccessToken); rr.Code != http.StatusUnauthorized {
		t.Errorf("the lost successor's access after logout = %d, want 401", rr.Code)
	}
	assertOAuthInvalidGrant(t, postToken(t, s, refreshForm(lost.RefreshToken, newRefreshRequestID(t)).Encode(), nil))
	assertOAuthInvalidGrant(t, postToken(t, s, refreshForm(first.RefreshToken, id).Encode(), nil))
}

func TestRevokeAnswersEveryCredentialAlikeAndReachesNoOtherFamily(t *testing.T) {
	s, client := previewServer(t)
	mine := connectedPlugin(t, s, client)
	other := connectedPlugin(t, s, client)

	for name, token := range map[string]string{
		"unknown":           strings.Repeat("A", len(mine.RefreshToken)),
		"malformed":         "not a credential",
		"access credential": other.AccessToken,
	} {
		t.Run(name, func(t *testing.T) {
			assertRevokeAnswered(t, postRevoke(t, s, revokeForm(token).Encode(), nil))
		})
	}
	if rr := meWithBearer(t, s, other.AccessToken); rr.Code != http.StatusOK {
		t.Fatalf("an unrecognized credential revoked a family: %d", rr.Code)
	}

	assertRevokeAnswered(t, postRevoke(t, s, revokeForm(mine.RefreshToken).Encode(), nil))
	if rr := meWithBearer(t, s, other.AccessToken); rr.Code != http.StatusOK {
		t.Errorf("another family after logout = %d, want still usable", rr.Code)
	}
	// Repeating a logout is answered the same.
	assertRevokeAnswered(t, postRevoke(t, s, revokeForm(mine.RefreshToken).Encode(), nil))
}

func TestRevokeGrammar(t *testing.T) {
	s, client := previewServer(t)
	issued := connectedPlugin(t, s, client)
	valid := revokeForm(issued.RefreshToken)

	for _, tc := range []struct {
		name       string
		mutate     func(url.Values)
		wantStatus int
		wantError  string
	}{
		{"missing token", func(f url.Values) { f.Del("token") }, http.StatusBadRequest, "invalid_request"},
		{"empty token", func(f url.Values) { f.Set("token", "") }, http.StatusBadRequest, "invalid_request"},
		{"missing client", func(f url.Values) { f.Del("client_id") }, http.StatusBadRequest, "invalid_client"},
		{"other client", func(f url.Values) { f.Set("client_id", "other") }, http.StatusBadRequest, "invalid_client"},
		{"access token hint", func(f url.Values) { f.Set("token_type_hint", "access_token") }, http.StatusBadRequest, "unsupported_token_type"},
		{"owner id", func(f url.Values) { f.Set("user_id", string(previewOwner)) }, http.StatusBadRequest, "invalid_request"},
		{"device id", func(f url.Values) { f.Set("device_id", "3fa85f64-5717-4562-b3fc-2c963f66afa6") }, http.StatusBadRequest, "invalid_request"},
		{"scope", func(f url.Values) { f.Set("scope", "trades:read") }, http.StatusBadRequest, "invalid_request"},
		{"client secret", func(f url.Values) { f.Set("client_secret", "x") }, http.StatusBadRequest, "invalid_request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := url.Values{}
			for k, v := range valid {
				form[k] = append([]string(nil), v...)
			}
			tc.mutate(form)
			rr := postRevoke(t, s, form.Encode(), nil)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if got := decode[oauthErrorBody](t, rr.Body.Bytes()).Error; got != tc.wantError {
				t.Errorf("error = %q, want %q", got, tc.wantError)
			}
		})
	}
	for _, tc := range []struct {
		name       string
		body       string
		headers    map[string]string
		wantStatus int
	}{
		{"duplicate token", valid.Encode() + "&token=" + issued.RefreshToken, nil, http.StatusBadRequest},
		{"cookie", valid.Encode(), map[string]string{"Cookie": "flip_session=x"}, http.StatusBadRequest},
		{"bearer header", valid.Encode(), map[string]string{"Authorization": "Bearer " + issued.AccessToken}, http.StatusUnauthorized},
		{"json body", `{"token":"` + issued.RefreshToken + `"}`, map[string]string{"Content-Type": "application/json"}, http.StatusUnsupportedMediaType},
		{"oversized body", valid.Encode() + "&pad=" + strings.Repeat("x", int(maxTokenRequestBodyBytes)), nil, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := postRevoke(t, s, tc.body, tc.headers)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if decode[oauthErrorBody](t, rr.Body.Bytes()).Error == "" {
				t.Errorf("refusal %s is not in the OAuth error schema", rr.Body.String())
			}
		})
	}
	t.Run("query", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/revoke?token="+issued.RefreshToken, strings.NewReader(valid.Encode()))
		req.Host = "example.com"
		req.TLS = &tls.ConnectionState{}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("revoke with a query = %d: %s", rr.Code, rr.Body.String())
		}
	})

	// Nothing above revoked anything; the refresh hint is accepted.
	if rr := meWithBearer(t, s, issued.AccessToken); rr.Code != http.StatusOK {
		t.Fatalf("a refused revocation ended the family: %d", rr.Code)
	}
	hinted := revokeForm(issued.RefreshToken)
	hinted.Set("token_type_hint", "refresh_token")
	assertRevokeAnswered(t, postRevoke(t, s, hinted.Encode(), nil))
	if rr := meWithBearer(t, s, issued.AccessToken); rr.Code != http.StatusUnauthorized {
		t.Fatalf("access after a hinted logout = %d, want 401", rr.Code)
	}
}

func TestRevokeHasItsOwnRateLimit(t *testing.T) {
	s, client := previewServer(t)
	issued := connectedPlugin(t, s, client)
	body := revokeForm(strings.Repeat("A", 43)).Encode()
	var limited *httptest.ResponseRecorder
	for i := 0; i < tokenRevokeLimiterConfig.Burst+1; i++ {
		rr := postRevoke(t, s, body, nil)
		if rr.Code == http.StatusTooManyRequests {
			limited = rr
			break
		}
		assertRevokeAnswered(t, rr)
	}
	if limited == nil {
		t.Fatalf("no revocation was limited within %d tries", tokenRevokeLimiterConfig.Burst+1)
	}
	if limited.Header().Get("Retry-After") == "" || decode[oauthErrorBody](t, limited.Body.Bytes()).Error != "slow_down" {
		t.Errorf("limited revocation = %v %s", limited.Header(), limited.Body.String())
	}
	// Refresh keeps its own budget.
	if rr := postToken(t, s, refreshForm(issued.RefreshToken, newRefreshRequestID(t)).Encode(), nil); rr.Code != http.StatusOK {
		t.Fatalf("exhausting the revocation budget limited refresh: %d", rr.Code)
	}
}

func TestRevokeLogsNoCredential(t *testing.T) {
	s, client := previewServer(t)
	var logs bytes.Buffer
	s.logger = log.New(&logs, "", 0)
	issued := connectedPlugin(t, s, client)
	assertRevokeAnswered(t, postRevoke(t, s, revokeForm(issued.RefreshToken).Encode(), nil))
	postRevoke(t, s, revokeForm(issued.RefreshToken).Encode()+"&user_id=x", nil)
	if strings.Contains(logs.String(), issued.RefreshToken) {
		t.Fatal("a refresh credential reached the log")
	}
}
