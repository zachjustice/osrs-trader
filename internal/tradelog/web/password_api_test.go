package web

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

func (c *authClient) putPasswordCSRF(path string, body []byte) *httptest.ResponseRecorder {
	c.t.Helper()
	return c.do(http.MethodPut, path, body, map[string]string{
		"X-CSRF-Token": c.csrfToken(),
		"Content-Type": "application/json",
	})
}

func TestChangePasswordEnforcesNewPasswordBoundariesAndPreservesUnicodeBytes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		password   string
		wantStatus int
		// wantDetail is a substring of the 422 body. The bounds it names come
		// from auth.MinPasswordChars/MaxPasswordChars through
		// newPasswordErrorDetail, so a rule that moved in internal/auth
		// without the message following it fails here.
		wantDetail string
	}{
		{"fourteen characters", strings.Repeat("a", 14), http.StatusUnprocessableEntity, "at least 15 Unicode characters"},
		{"fifteen characters", strings.Repeat("a", 15), http.StatusNoContent, ""},
		{"one hundred twenty-eight characters", strings.Repeat("a", 128), http.StatusNoContent, ""},
		{"one hundred twenty-nine characters", strings.Repeat("a", 129), http.StatusUnprocessableEntity, "at most 128 Unicode characters"},
		{"spaces and unicode preserved", "  fifteen chars 😀  ", http.StatusNoContent, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := secureTestServer(t)
			userID := auth.UserID("76543210-4321-4765-8765-432143214322")
			const oldPassword = "old password is long enough"
			seedCredential(t, s.journalPath, userID, "password-boundary@example.com", oldPassword, "active", true)
			c := newAuthClient(t, s)
			if rr := c.postCSRF("/api/auth/login", loginBody("password-boundary@example.com", oldPassword)); rr.Code != http.StatusOK {
				t.Fatalf("login = %d: %s", rr.Code, rr.Body.String())
			}
			body, _ := json.Marshal(changePasswordRequest{CurrentPassword: oldPassword, NewPassword: tc.password})
			rr := c.putPasswordCSRF("/api/me/password", body)
			if rr.Code != tc.wantStatus {
				t.Fatalf("change password = %d, want %d: %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if tc.wantDetail != "" {
				var body errorBody
				if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(body.Detail, tc.wantDetail) {
					t.Errorf("detail = %q, want it to contain %q", body.Detail, tc.wantDetail)
				}
			}
			if tc.wantStatus == http.StatusNoContent {
				fresh := newAuthClient(t, s)
				if lr := fresh.postCSRF("/api/auth/login", loginBody("password-boundary@example.com", tc.password)); lr.Code != http.StatusOK {
					t.Fatalf("replacement password login = %d: %s", lr.Code, lr.Body.String())
				}
			}
		})
	}
}

func TestChangePasswordWrongCurrentPasswordLeavesEveryRecordUntouched(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("76543210-4321-4765-8765-432143214323")
	const oldPassword = "old password is long enough"
	seedCredential(t, s.journalPath, userID, "password-wrong@example.com", oldPassword, "pending", false)
	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody("password-wrong@example.com", oldPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login = %d: %s", rr.Code, rr.Body.String())
	}
	db := openJournalFile(t, s.journalPath)
	defer db.Close()
	var before string
	if err := db.QueryRow(`SELECT password_hash FROM password_credentials WHERE user_id = ?`, userID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if rr := c.putPasswordCSRF("/api/me/password", []byte(`{"current_password":"definitely wrong password","new_password":"new password is long enough"}`)); rr.Code != http.StatusUnauthorized {
		t.Fatalf("wrong current password = %d, want 401: %s", rr.Code, rr.Body.String())
	} else if strings.Contains(rr.Body.String(), "definitely wrong") {
		t.Error("credential failure echoed a submitted secret")
	}
	var after string
	if err := db.QueryRow(`SELECT password_hash FROM password_credentials WHERE user_id = ?`, userID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Error("wrong current password changed the stored credential")
	}
	var revoked sql.NullInt64
	if err := db.QueryRow(`SELECT revoked_at_ms FROM browser_sessions WHERE user_id = ?`, userID).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	if revoked.Valid {
		t.Errorf("wrong current password revoked the caller session at %d", revoked.Int64)
	}
	var events int
	if err := db.QueryRow(`SELECT count(*) FROM security_events WHERE event_type = 'account.password_changed'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 0 {
		t.Errorf("wrong current password wrote %d success events", events)
	}
}

// TestChangePasswordAnswers401WhenTheCredentialRowIsGone pins the one state the
// handler cannot reach through its own API: an authenticated session whose
// Account has no password_credentials row at all. It must answer the same
// generic 401 as a wrong password -- never a panic, and never a distinguishable
// status that reveals the credential is absent.
func TestChangePasswordAnswers401WhenTheCredentialRowIsGone(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("76543210-4321-4765-8765-432143214325")
	const oldPassword = "old password is long enough"
	seedCredential(t, s.journalPath, userID, "password-gone@example.com", oldPassword, "active", true)
	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody("password-gone@example.com", oldPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login = %d: %s", rr.Code, rr.Body.String())
	}
	db := openJournalFile(t, s.journalPath)
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM password_credentials WHERE user_id = ?`, userID); err != nil {
		t.Fatal(err)
	}
	rr := c.putPasswordCSRF("/api/me/password", []byte(`{"current_password":"old password is long enough","new_password":"new password is long enough"}`))
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("change password without a credential row = %d, want 401: %s", rr.Code, rr.Body.String())
	}
	var body errorBody
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != "invalid_credentials" {
		t.Errorf("code = %q, want invalid_credentials -- an absent credential must not be distinguishable", body.Code)
	}
}

func TestChangePasswordRejectsInvalidTransportAndBodyShapes(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("76543210-4321-4765-8765-432143214324")
	const oldPassword = "old password is long enough"
	seedCredential(t, s.journalPath, userID, "password-shape@example.com", oldPassword, "active", true)
	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody("password-shape@example.com", oldPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login = %d: %s", rr.Code, rr.Body.String())
	}
	valid := []byte(`{"current_password":"old password is long enough","new_password":"new password is long enough"}`)
	for _, tc := range []struct {
		name        string
		path        string
		body        []byte
		contentType string
		want        int
	}{
		{"query owner selector", "/api/me/password?user_id=someone-else", valid, "application/json", http.StatusUnprocessableEntity},
		{"unknown field", "/api/me/password", []byte(`{"current_password":"old password is long enough","new_password":"new password is long enough","user_id":"someone-else"}`), "application/json", http.StatusUnprocessableEntity},
		{"duplicate current password", "/api/me/password", []byte(`{"current_password":"wrong password enough","current_password":"old password is long enough","new_password":"new password is long enough"}`), "application/json", http.StatusUnprocessableEntity},
		{"duplicate new password", "/api/me/password", []byte(`{"current_password":"old password is long enough","new_password":"wrong password enough","new_password":"new password is long enough"}`), "application/json", http.StatusUnprocessableEntity},
		{"trailing object", "/api/me/password", append(valid, []byte(`{}`)...), "application/json", http.StatusUnprocessableEntity},
		{"wrong content type", "/api/me/password", valid, "text/plain", http.StatusUnsupportedMediaType},
		{"malformed utf8", "/api/me/password", []byte("{\"current_password\":\"old password is long enough\",\"new_password\":\"bad\xffpassword\"}"), "application/json", http.StatusUnprocessableEntity},
		{"oversized", "/api/me/password", []byte(`{"current_password":"` + strings.Repeat("a", maxChangePasswordBodyBytes) + `","new_password":"new password is long enough"}`), "application/json", http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := c.do(http.MethodPut, tc.path, tc.body, map[string]string{
				"X-CSRF-Token": c.csrfToken(), "Content-Type": tc.contentType,
			})
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
		})
	}
	if rr := c.do(http.MethodPut, "/api/me/password", valid, map[string]string{"Content-Type": "application/json"}); rr.Code != http.StatusForbidden {
		t.Errorf("missing CSRF token = %d, want 403: %s", rr.Code, rr.Body.String())
	}
}

func TestChangePasswordReplacesTheCredentialAndRevokesEveryBrowserSession(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("76543210-4321-4765-8765-432143214321")
	const oldPassword = "old password is long enough"
	const newPassword = "new password is long enough"
	seedCredential(t, s.journalPath, userID, "change-password@example.com", oldPassword, "active", true)

	caller := newAuthClient(t, s)
	other := newAuthClient(t, s)
	for _, client := range []*authClient{caller, other} {
		if rr := client.postCSRF("/api/auth/login", loginBody("change-password@example.com", oldPassword)); rr.Code != http.StatusOK {
			t.Fatalf("login = %d: %s", rr.Code, rr.Body.String())
		}
	}

	rr := caller.putPasswordCSRF("/api/me/password", []byte(`{"current_password":"old password is long enough","new_password":"new password is long enough"}`))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("change password = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	if _, ok := caller.sessionCookie(); ok {
		t.Error("caller retained its Browser-session cookie after changing the password")
	}
	if rr := other.do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("other session after password change = %d, want 401: %s", rr.Code, rr.Body.String())
	}

	oldLogin := newAuthClient(t, s)
	if rr := oldLogin.postCSRF("/api/auth/login", loginBody("change-password@example.com", oldPassword)); rr.Code != http.StatusUnauthorized {
		t.Errorf("old password login = %d, want 401: %s", rr.Code, rr.Body.String())
	}
	newLogin := newAuthClient(t, s)
	if rr := newLogin.postCSRF("/api/auth/login", loginBody("change-password@example.com", newPassword)); rr.Code != http.StatusOK {
		t.Errorf("new password login = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}
