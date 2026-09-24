package web

// profile_api_test.go covers issue #74's PUT /api/me/profile through
// SecureHandler with real cookie-backed sessions, matching how
// offers_api_test.go covers the owned Offer ledger: the interesting
// failures here (a foreign session, a missing CSRF token, an owner smuggled
// through the body) only exist on that path.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// putProfileCSRF performs a CSRF-protected PUT with an application/json
// Content-Type, fetching a fresh token first. profile_api.go requires the
// header explicitly (the existing putCSRF helper for PUT /api/overrides
// never had to), so this route gets its own.
func (c *authClient) putProfileCSRF(path string, body []byte) *httptest.ResponseRecorder {
	c.t.Helper()
	token := c.csrfToken()
	return c.do(http.MethodPut, path, body, map[string]string{
		"X-CSRF-Token": token,
		"Content-Type": "application/json",
	})
}

func profileBody(displayName string) []byte {
	b, _ := json.Marshal(updateProfileRequest{DisplayName: displayName})
	return b
}

func profileTestServer(t *testing.T) (*Server, auth.UserID, auth.UserID) {
	t.Helper()
	s := secureTestServer(t)
	ownerID := auth.UserID("74747474-7474-4747-8747-747474747474")
	foreignID := auth.UserID("75757575-7575-4757-8757-757575757575")
	seedCredential(t, s.journalPath, ownerID, "profile-owner@example.com", authTestPassword, "pending", false)
	seedCredential(t, s.journalPath, foreignID, "profile-foreign@example.com", authTestPassword, "active", true)
	return s, ownerID, foreignID
}

func loggedIn(t *testing.T, s *Server, email string) *authClient {
	t.Helper()
	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody(email, authTestPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login %s = %d: %s", email, rr.Code, rr.Body.String())
	}
	return c
}

func TestUpdateProfileChangesOnlyDisplayNameAndReturnsFreshUser(t *testing.T) {
	s, _, _ := profileTestServer(t)
	c := loggedIn(t, s, "profile-owner@example.com")

	rr := c.putProfileCSRF("/api/me/profile", profileBody("New Name"))
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /api/me/profile = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	got := decode[updateProfileResponse](t, rr.Body.Bytes())
	if got.User.DisplayName != "New Name" {
		t.Fatalf("display_name = %q, want %q", got.User.DisplayName, "New Name")
	}
	if got.User.Email != "profile-owner@example.com" || got.User.Status != "pending" ||
		got.User.EmailVerified {
		t.Fatalf("mutation changed more than display_name: %+v", got.User)
	}

	// GET /api/me proves the change is durably committed, not just echoed.
	meRR := c.do(http.MethodGet, "/api/me", nil, nil)
	me := decode[meResponse](t, meRR.Body.Bytes())
	if me.User.DisplayName != "New Name" {
		t.Fatalf("GET /api/me display_name = %q after update, want %q", me.User.DisplayName, "New Name")
	}
}

func TestUpdateProfileAllowsPendingAccount(t *testing.T) {
	s, _, _ := profileTestServer(t)
	c := loggedIn(t, s, "profile-owner@example.com") // seeded as pending
	rr := c.putProfileCSRF("/api/me/profile", profileBody("Still Pending"))
	if rr.Code != http.StatusOK {
		t.Fatalf("pending account PUT /api/me/profile = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

func TestUpdateProfileTwoAccountIsolation(t *testing.T) {
	s, _, _ := profileTestServer(t)
	owner := loggedIn(t, s, "profile-owner@example.com")
	foreign := loggedIn(t, s, "profile-foreign@example.com")

	if rr := owner.putProfileCSRF("/api/me/profile", profileBody("Owner Name")); rr.Code != http.StatusOK {
		t.Fatalf("owner update = %d: %s", rr.Code, rr.Body.String())
	}

	foreignMe := decode[meResponse](t, foreign.do(http.MethodGet, "/api/me", nil, nil).Body.Bytes())
	if foreignMe.User.DisplayName == "Owner Name" {
		t.Fatalf("foreign Account's display name changed to the owner's update")
	}
}

// TestUpdateProfileAllowsDuplicateNamesAcrossAccounts pins api.md/issue #74's
// "remain non-unique presentation labels rather than identifiers": two
// distinct Accounts choosing the identical display name is not an error,
// unlike email's UNIQUE constraint.
func TestUpdateProfileAllowsDuplicateNamesAcrossAccounts(t *testing.T) {
	s, _, _ := profileTestServer(t)
	owner := loggedIn(t, s, "profile-owner@example.com")
	foreign := loggedIn(t, s, "profile-foreign@example.com")

	if rr := owner.putProfileCSRF("/api/me/profile", profileBody("Same Name")); rr.Code != http.StatusOK {
		t.Fatalf("owner update = %d: %s", rr.Code, rr.Body.String())
	}
	rr := foreign.putProfileCSRF("/api/me/profile", profileBody("Same Name"))
	if rr.Code != http.StatusOK {
		t.Fatalf("foreign update to the same display name = %d, want 200 (not unique): %s", rr.Code, rr.Body.String())
	}

	ownerMe := decode[meResponse](t, owner.do(http.MethodGet, "/api/me", nil, nil).Body.Bytes())
	foreignMe := decode[meResponse](t, foreign.do(http.MethodGet, "/api/me", nil, nil).Body.Bytes())
	if ownerMe.User.DisplayName != "Same Name" || foreignMe.User.DisplayName != "Same Name" {
		t.Fatalf("both accounts should carry the shared display name: owner=%q foreign=%q",
			ownerMe.User.DisplayName, foreignMe.User.DisplayName)
	}
	if ownerMe.User.UserID == foreignMe.User.UserID {
		t.Fatalf("test fixture bug: owner and foreign resolved to the same account")
	}
}

func TestUpdateProfileBoundaries(t *testing.T) {
	s, _, _ := profileTestServer(t)

	cases := []struct {
		name        string
		displayName string
		wantStatus  int
	}{
		{"one char accepted", "a", http.StatusOK},
		{"eighty chars accepted", strings.Repeat("a", 80), http.StatusOK},
		{"eighty-one chars rejected", strings.Repeat("a", 81), http.StatusUnprocessableEntity},
		{"empty rejected", "", http.StatusUnprocessableEntity},
		{"whitespace only rejected", "   ", http.StatusUnprocessableEntity},
		{"control character rejected", "bad\x00name", http.StatusUnprocessableEntity},
	}
	c := loggedIn(t, s, "profile-owner@example.com")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := c.putProfileCSRF("/api/me/profile", profileBody(tc.displayName))
			if rr.Code != tc.wantStatus {
				t.Fatalf("%s: status = %d, want %d: %s", tc.name, rr.Code, tc.wantStatus, rr.Body.String())
			}
		})
	}
}

func TestUpdateProfileRejectsMissingCSRFToken(t *testing.T) {
	s, _, _ := profileTestServer(t)
	c := loggedIn(t, s, "profile-owner@example.com")
	rr := c.do(http.MethodPut, "/api/me/profile", profileBody("No CSRF"), map[string]string{
		"Content-Type": "application/json",
	})
	if rr.Code == http.StatusOK {
		t.Fatalf("PUT without CSRF token = 200, want a rejection: %s", rr.Body.String())
	}
}

func TestUpdateProfileRequiresAuthentication(t *testing.T) {
	s, _, _ := profileTestServer(t)
	c := newAuthClient(t, s)
	rr := c.do(http.MethodPut, "/api/me/profile", profileBody("Nobody"), map[string]string{
		"Content-Type": "application/json",
	})
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated PUT /api/me/profile = %d, want 401: %s", rr.Code, rr.Body.String())
	}
}

func TestUpdateProfileRejectsQueryParameters(t *testing.T) {
	s, _, _ := profileTestServer(t)
	c := loggedIn(t, s, "profile-owner@example.com")
	token := c.csrfToken()
	rr := c.do(http.MethodPut, "/api/me/profile?user_id=someone-else", profileBody("Name"), map[string]string{
		"X-CSRF-Token": token,
		"Content-Type": "application/json",
	})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PUT with query params = %d, want 422: %s", rr.Code, rr.Body.String())
	}
}

func TestUpdateProfileRejectsUnknownFields(t *testing.T) {
	s, _, _ := profileTestServer(t)
	c := loggedIn(t, s, "profile-owner@example.com")
	body := []byte(`{"display_name":"New Name","user_id":"someone-else"}`)
	rr := c.putProfileCSRF("/api/me/profile", body)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PUT with unknown field = %d, want 422: %s", rr.Code, rr.Body.String())
	}
}

func TestUpdateProfileRejectsTrailingJSONValue(t *testing.T) {
	s, _, _ := profileTestServer(t)
	c := loggedIn(t, s, "profile-owner@example.com")
	body := []byte(`{"display_name":"New Name"}{"display_name":"Second"}`)
	rr := c.putProfileCSRF("/api/me/profile", body)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PUT with trailing JSON value = %d, want 422: %s", rr.Code, rr.Body.String())
	}
}

func TestUpdateProfileRejectsWrongContentType(t *testing.T) {
	s, _, _ := profileTestServer(t)
	c := loggedIn(t, s, "profile-owner@example.com")
	token := c.csrfToken()
	rr := c.do(http.MethodPut, "/api/me/profile", profileBody("New Name"), map[string]string{
		"X-CSRF-Token": token,
		"Content-Type": "text/plain",
	})
	if rr.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("PUT with wrong Content-Type = %d, want 415: %s", rr.Code, rr.Body.String())
	}
}

func TestUpdateProfileRejectsOversizedBody(t *testing.T) {
	s, _, _ := profileTestServer(t)
	c := loggedIn(t, s, "profile-owner@example.com")
	huge := strings.Repeat("a", maxProfileBodyBytes+1024)
	rr := c.putProfileCSRF("/api/me/profile", profileBody(huge))
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d, want 413: %s", rr.Code, rr.Body.String())
	}
}

func TestUpdateProfileResponseHasNoStoreHeader(t *testing.T) {
	s, _, _ := profileTestServer(t)
	c := loggedIn(t, s, "profile-owner@example.com")
	rr := c.putProfileCSRF("/api/me/profile", profileBody("New Name"))
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", rr.Header().Get("Cache-Control"))
	}
}

func TestUpdateProfileDoesNotRevokeSessionsOrChangeOtherFields(t *testing.T) {
	s, _, _ := profileTestServer(t)
	first := loggedIn(t, s, "profile-owner@example.com")
	second := loggedIn(t, s, "profile-owner@example.com")

	if rr := first.putProfileCSRF("/api/me/profile", profileBody("Renamed")); rr.Code != http.StatusOK {
		t.Fatalf("first client update = %d: %s", rr.Code, rr.Body.String())
	}

	// A profile change must not revoke the OTHER live session for the same
	// Account (api.md's rule: no credential family revocation here).
	rr := second.do(http.MethodGet, "/api/me", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("second client GET /api/me after first's profile update = %d, want 200 (no revocation): %s",
			rr.Code, rr.Body.String())
	}
	me := decode[meResponse](t, rr.Body.Bytes())
	if me.User.DisplayName != "Renamed" {
		t.Fatalf("second client sees stale display name %q", me.User.DisplayName)
	}
	if me.User.Status != "pending" || me.User.EmailVerified {
		t.Fatalf("profile update changed status/verification: %+v", me.User)
	}
}
