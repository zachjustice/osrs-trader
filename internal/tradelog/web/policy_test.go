package web

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

// secureTestServer builds a Server with a SecurityConfig whose canonical
// origin matches how the requests below are constructed (Host: example.com,
// TLS non-nil, direct/untrusted peer), so SecureHandler's origin check
// passes and the policy layer is what these tests actually exercise.
func secureTestServer(t *testing.T) *Server {
	t.Helper()
	s := newTestServer(t, nil, nil)
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	return s
}

// secureRequest builds a request that passes canonicalOriginMiddleware for
// secureTestServer: same Host, TLS present, and an untrusted (default
// httptest) remote peer so no forwarded header is ever consulted.
func secureRequest(method, target string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Host = "example.com"
	r.TLS = &tls.ConnectionState{}
	return r
}

func TestRegisterPanicsOnUnsetPolicy(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("register with an unset policy did not panic")
		}
	}()
	s := &Server{mux: http.NewServeMux()}
	s.register("GET /nope", policyUnset, func(w http.ResponseWriter, r *http.Request) {})
}

// TestEveryRegisteredRouteHasAnExplicitPolicy is the completeness check
// issue #28's acceptance criteria require: every pattern routes() adds to
// s.policies must resolve to one of the five named policies, never the
// zero value. Since NewServer calls routes() unconditionally, this would
// already fail loudly (register's panic) the moment any test in this
// package builds a server -- this test additionally pins the SET of
// routes and their policies directly, so a future route added straight to
// routes() without register() (bypassing the panic) is still caught here.
func TestEveryRegisteredRouteHasAnExplicitPolicy(t *testing.T) {
	s := newTestServer(t, nil, nil)
	want := map[string]RoutePolicy{
		"GET /api/tax-config":          PolicyPublic,
		"GET /api/auth/csrf":           PolicyPublic,
		"POST /api/auth/login":         PolicyPublic,
		"POST /api/auth/logout":        PolicyBrowser,
		"GET /api/me":                  PolicyBrowser,
		"GET /api/sessions":            PolicyBrowser,
		"DELETE /api/sessions/{id}":    PolicyBrowser,
		"GET /":                        PolicyBrowser,
		"GET /api/last-buy/{item_id}":  PolicyVerifiedBrowser,
		"GET /api/offers":              PolicyVerifiedBrowser,
		"PUT /api/overrides/{uuid}":    PolicyVerifiedBrowser,
		"GET /api/flips":               PolicyVerifiedBrowserDeferred,
		"GET /api/timeseries":          PolicyVerifiedBrowserDeferred,
		"GET /api/top-items":           PolicyVerifiedBrowserDeferred,
		"GET /api/quote/{item_id}":     PolicyVerifiedUnavailable,
		"POST /api/decisions":          PolicyVerifiedUnavailable,
		"POST /api/recommendations":    PolicyVerifiedUnavailable,
		"POST /api/offers":             PolicyPlugin,
		"POST /api/offer-observations": PolicyPlugin,
		"GET /swagger/":                PolicyAdmin,
	}
	if len(s.policies) != len(want) {
		t.Errorf("registered %d routes, want %d: %v", len(s.policies), len(want), s.policies)
	}
	for pattern, wantPolicy := range want {
		got, ok := s.policies[pattern]
		if !ok {
			t.Errorf("route %q not registered", pattern)
			continue
		}
		if got != wantPolicy {
			t.Errorf("route %q policy = %v, want %v", pattern, got, wantPolicy)
		}
	}
	// Explicitly gone, not merely reclassified: AC7 requires these removed
	// outright, including compatibility registrations.
	for _, removed := range []string{"POST /api/import", "GET /api/recommendations"} {
		if _, ok := s.policies[removed]; ok {
			t.Errorf("route %q is still registered; issue #28 requires it removed", removed)
		}
	}
}

func TestSecureHandlerAllowsPublicRoutes(t *testing.T) {
	s := secureTestServer(t)
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/tax-config"))
	if rr.Code != http.StatusOK {
		t.Errorf("GET /api/tax-config through SecureHandler = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

// TestSecureHandlerDeniesEveryNonPublicPolicy is the acceptance
// criterion's core, kept current as each slice lands: every non-public
// route is unreachable through the real production entry point to a caller
// presenting NO credentials at all. Routes whose policy now has a real
// check (Browser, VerifiedBrowser) reach it and are refused 401 because
// there is no session; routes whose policy still denies unconditionally
// (VerifiedBrowserDeferred, Plugin, Admin) are refused the same way
// without one.
// Both must look identical from outside, which is what this asserts.
func TestSecureHandlerDeniesEveryNonPublicPolicy(t *testing.T) {
	s := secureTestServer(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/"},
		{http.MethodGet, "/api/offers"},
		{http.MethodGet, "/api/flips"},
		{http.MethodGet, "/api/timeseries"},
		{http.MethodGet, "/api/top-items"},
		{http.MethodGet, "/api/last-buy/1"},
		{http.MethodPut, "/api/overrides/some-uuid"},
		{http.MethodGet, "/api/quote/561"},
		{http.MethodPost, "/api/offers"},
		{http.MethodPost, "/api/offer-observations"},
		{http.MethodPost, "/api/decisions"},
		{http.MethodPost, "/api/recommendations"},
		{http.MethodGet, "/api/me"},
		{http.MethodPost, "/api/auth/logout"},
		{http.MethodGet, "/api/sessions"},
		{http.MethodDelete, "/api/sessions/some-id"},
		{http.MethodGet, "/swagger/index.html"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rr := httptest.NewRecorder()
			s.SecureHandler().ServeHTTP(rr, secureRequest(tc.method, tc.path))
			if rr.Code != http.StatusUnauthorized {
				t.Errorf("status = %d, want 401: %s", rr.Code, rr.Body.String())
			}
			body := decode[errorBody](t, rr.Body.Bytes())
			if body.Code != "authentication_required" {
				t.Errorf("code = %q, want %q", body.Code, "authentication_required")
			}
		})
	}
}

// TestSecureHandlerDeniesUnknownRoute pins that a path matching nothing
// registered -- not even the "/" catch-all's own pattern, e.g. a path
// under a never-registered prefix that ServeMux would still route to "/"
// -- is denied the same as a known personal route, never served by an
// unclassified fallback.
func TestSecureHandlerDeniesUnknownRoute(t *testing.T) {
	s := secureTestServer(t)
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/totally-unknown-path"))
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rr.Code)
	}
}

func TestSecureHandlerRejectsSimultaneousCookieAndBearer(t *testing.T) {
	s := secureTestServer(t)
	req := secureRequest(http.MethodGet, "/api/tax-config")
	req.Header.Set("Authorization", "Bearer sometoken")
	req.AddCookie(&http.Cookie{Name: browserSessionCookieName, Value: "sessionvalue"})
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for simultaneous cookie+bearer credentials: %s", rr.Code, rr.Body.String())
	}
	body := decode[errorBody](t, rr.Body.Bytes())
	if body.Code != "ambiguous_credentials" {
		t.Errorf("code = %q, want %q", body.Code, "ambiguous_credentials")
	}
}

func TestSecureHandlerSetsNoStoreAndVaryOnSensitiveResponses(t *testing.T) {
	s := secureTestServer(t)

	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/auth/csrf"))
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET /api/auth/csrf Cache-Control = %q, want %q", got, "no-store")
	}
	if got := rr.Header().Get("Vary"); got != "Cookie, Authorization" {
		t.Errorf("GET /api/auth/csrf Vary = %q, want %q", got, "Cookie, Authorization")
	}

	rr = httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/offers"))
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET /api/offers (denied) Cache-Control = %q, want %q", got, "no-store")
	}

	rr = httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/tax-config"))
	if got := rr.Header().Get("Cache-Control"); got != "" {
		t.Errorf("GET /api/tax-config Cache-Control = %q, want unset (not personal/auth)", got)
	}
}

func TestSecureHandlerSetsSensitiveHeadersBeforeOriginAndSessionLoading(t *testing.T) {
	t.Run("origin rejection", func(t *testing.T) {
		s := secureTestServer(t)
		req := secureRequest(http.MethodGet, "/api/sessions")
		req.Host = "attacker.example.com"
		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400: %s", rr.Code, rr.Body.String())
		}
		assertSensitiveResponseHeaders(t, rr)
	})

	t.Run("session load failure", func(t *testing.T) {
		s := secureTestServer(t)
		s.journalPath = t.TempDir() // a directory cannot be opened as journal.db
		req := secureRequest(http.MethodGet, "/api/sessions")
		req.AddCookie(&http.Cookie{Name: browserSessionCookieName, Value: "presented-token"})
		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, req)
		if rr.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500: %s", rr.Code, rr.Body.String())
		}
		assertSensitiveResponseHeaders(t, rr)
	})
}

func assertSensitiveResponseHeaders(t *testing.T, rr *httptest.ResponseRecorder) {
	t.Helper()
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store")
	}
	if got := rr.Header().Get("Vary"); got != "Cookie, Authorization" {
		t.Errorf("Vary = %q, want %q", got, "Cookie, Authorization")
	}
}
