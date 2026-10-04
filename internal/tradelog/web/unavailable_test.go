package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// TestVerifiedUnavailableRoutesProgress401Then403Then503 pins issue #29's
// "authenticate, then safe 503" contract for the Browser-reachable
// target route still awaiting its owning slice (PolicyVerifiedUnavailable, policy.go): an unauthenticated
// caller gets 401, a pending Account gets 403 email_verification_required,
// and a verified active Account gets a safe 503 -- never the pattern's own
// registered handler (handleQuote would otherwise 422 on
// this deliberately-incomplete request). POST /api/recommendations left
// this policy with issue #158 (recommendations_api_test.go) and POST
// /api/decisions with issue #163 (decisions_api_test.go).
func TestVerifiedUnavailableRoutesProgress401Then403Then503(t *testing.T) {
	s := secureTestServer(t)
	pendingID := auth.UserID("50505050-5050-4505-8505-505050505050")
	verifiedID := auth.UserID("60606060-6060-4606-8606-606060606060")
	seedCredential(t, s.journalPath, pendingID, "unavail-pending@example.com", authTestPassword, "pending", false)
	seedCredential(t, s.journalPath, verifiedID, "unavail-verified@example.com", authTestPassword, "active", true)

	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/api/quote/561"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			anon := newAuthClient(t, s)
			if rr := anon.do(tc.method, tc.path, nil, nil); rr.Code != http.StatusUnauthorized {
				t.Errorf("unauthenticated = %d, want 401: %s", rr.Code, rr.Body.String())
			}

			pending := newAuthClient(t, s)
			if lr := pending.postCSRF("/api/auth/login", loginBody("unavail-pending@example.com", authTestPassword)); lr.Code != http.StatusOK {
				t.Fatalf("pending login = %d: %s", lr.Code, lr.Body.String())
			}
			rr := requestMaybeCSRF(t, pending, tc.method, tc.path)
			if rr.Code != http.StatusForbidden {
				t.Errorf("pending = %d, want 403: %s", rr.Code, rr.Body.String())
			} else if body := decode[errorBody](t, rr.Body.Bytes()); body.Code != "email_verification_required" {
				t.Errorf("pending code = %q, want email_verification_required", body.Code)
			}

			verified := newAuthClient(t, s)
			if lr := verified.postCSRF("/api/auth/login", loginBody("unavail-verified@example.com", authTestPassword)); lr.Code != http.StatusOK {
				t.Fatalf("verified login = %d: %s", lr.Code, lr.Body.String())
			}
			rr = requestMaybeCSRF(t, verified, tc.method, tc.path)
			if rr.Code != http.StatusServiceUnavailable {
				t.Errorf("verified = %d, want 503: %s", rr.Code, rr.Body.String())
			} else if body := decode[errorBody](t, rr.Body.Bytes()); body.Code != "unavailable" {
				t.Errorf("verified code = %q, want unavailable", body.Code)
			}
		})
	}
}

// requestMaybeCSRF issues method/path through c, attaching a fresh CSRF
// token for a state-changing method (matching what a real cookie-mutation
// client would send) and none for a safe one.
func requestMaybeCSRF(t *testing.T, c *authClient, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	if method == http.MethodGet {
		return c.do(method, path, nil, nil)
	}
	token := c.csrfToken()
	return c.do(method, path, nil, map[string]string{"X-CSRF-Token": token})
}

// TestOfferUploadRoutesStayPluginDenied pins that POST /api/offers and
// POST /api/offer-observations are UNCHANGED by issue #29: even a fully
// verified Browser session cannot reach them, because api.md scopes both to
// Plugin bearer credentials only -- a Browser cookie is simply the wrong
// credential kind for PolicyPlugin, regardless of the bearer verifier issue
// #93 added -- see policy.go's PolicyVerifiedUnavailable doc comment.
func TestOfferUploadRoutesStayPluginDenied(t *testing.T) {
	s := secureTestServer(t)
	verifiedID := auth.UserID("70707070-7070-4707-8707-707070707070")
	seedCredential(t, s.journalPath, verifiedID, "still-denied@example.com", authTestPassword, "active", true)

	c := newAuthClient(t, s)
	c.postCSRF("/api/auth/login", loginBody("still-denied@example.com", authTestPassword))

	for _, path := range []string{"/api/offers", "/api/offer-observations"} {
		token := c.csrfToken()
		rr := c.do(http.MethodPost, path, nil, map[string]string{"X-CSRF-Token": token})
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("verified caller on %s = %d, want 401 (still Plugin-only, unimplemented)", path, rr.Code)
		}
	}
}
