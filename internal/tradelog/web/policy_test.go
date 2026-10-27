package web

import (
	"bytes"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/journal/journaltest"
)

// secureTestServer builds a Server with a SecurityConfig whose canonical
// origin matches how the requests below are constructed (Host: example.com,
// TLS non-nil, direct/untrusted peer), so SecureHandler's origin check
// passes and the policy layer is what these tests actually exercise.
func secureTestServer(t *testing.T) *Server {
	t.Helper()
	s := newTestServer(t, nil, nil)
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com",
		RecoveryKeys: testRecoveryKeys}
	return s
}

// testRecoveryKeys is the refresh recovery keyring secureTestServer seals
// with; tests that need an unavailable key replace s.security.RecoveryKeys.
var testRecoveryKeys = func() auth.StaticRecoveryKeys {
	key, err := auth.NewRecoveryKey(1, bytes.Repeat([]byte{0x5a}, auth.RecoveryKeyBytes))
	if err != nil {
		panic(err)
	}
	return auth.StaticRecoveryKeys{key}
}()

// secureRequest builds a request that passes canonicalOriginMiddleware for
// secureTestServer: same Host, TLS present, and an untrusted (default
// httptest) remote peer so no forwarded header is ever consulted.
func secureRequest(method, target string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Host = "example.com"
	r.TLS = &tls.ConnectionState{}
	return r
}

// securePageTestServer gives page-policy tests a deliberately tiny built
// frontend. Production points at web/dist; these tests care about the HTTP
// boundary, not Vite's output formatting.
func securePageTestServer(t *testing.T) *Server {
	t.Helper()
	dist := t.TempDir()
	if err := os.Mkdir(filepath.Join(dist, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "index.html"), []byte(`<!doctype html><title>flip shell</title><div id="root"></div>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "assets", "shell.js"), []byte(`document.title = "flip shell"`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), WebDist: dist})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	return s
}

func TestPagePoliciesServeOnlyApprovedPublicShellsAndRedirectProtectedNavigation(t *testing.T) {
	s := securePageTestServer(t)
	h := s.SecureHandler()

	for _, path := range []string{"/", "/login", "/register", "/verify-email", "/change-email/confirm", "/forgot-password", "/reset-password", "/reactivate", "/billing", "/assets/shell.js"} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, secureRequest(http.MethodGet, path))
		if rr.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200: %s", path, rr.Code, rr.Body.String())
		}
		if path != "/assets/shell.js" && rr.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("GET %s Referrer-Policy = %q, want no-referrer", path, rr.Header().Get("Referrer-Policy"))
		}
	}

	for _, path := range []string{"/history", "/account", "/account/sessions", "/account/profile", "/account/password", "/account/email", "/settings", "/authorize"} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, secureRequest(http.MethodGet, path+"?tab=current"))
		if rr.Code != http.StatusSeeOther {
			t.Errorf("GET %s = %d, want 303: %s", path, rr.Code, rr.Body.String())
			continue
		}
		wantLocation := "/login?return_to=" + strings.NewReplacer("/", "%2F", "?", "%3F", "=", "%3D").Replace(path+"?tab=current")
		if got := rr.Header().Get("Location"); got != wantLocation {
			t.Errorf("GET %s Location = %q, want %q", path, got, wantLocation)
		}
	}

	for _, path := range []string{"/totally-unknown", "/src/main.jsx", "/assets/missing.js"} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, secureRequest(http.MethodGet, path))
		if rr.Code == http.StatusOK {
			t.Errorf("GET %s unexpectedly exposed a frontend file/page: %s", path, rr.Body.String())
		}
	}

	// Registration and recovery carry the sign-in return onward, so they
	// refuse an unsafe one the same way sign-in does.
	for _, page := range []string{"/login", "/register", "/forgot-password"} {
		for _, query := range []string{"return_to=https://attacker.example/steal", "return_to=%2F%2Fattacker.example", "return_to=%2Faccount&return_to=%2Fhistory"} {
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, secureRequest(http.MethodGet, page+"?"+query))
			if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != page {
				t.Errorf("unsafe %s %s = %d Location %q, want 303 to clean %s: %s", page, query, rr.Code, rr.Header().Get("Location"), page, rr.Body.String())
			}
			if strings.Contains(rr.Body.String(), "attacker.example") {
				t.Errorf("%s shell embedded an unsafe return_to", page)
			}
			if got := rr.Header().Get("Referrer-Policy"); got != "no-referrer" {
				t.Errorf("%s Referrer-Policy = %q, want no-referrer", page, got)
			}
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, secureRequest(http.MethodGet, page+"?return_to=%2Fauthorize%3Frequest_id%3Dopaque"))
		if rr.Code != http.StatusOK {
			t.Errorf("safe %s return_to = %d, want 200", page, rr.Code)
		}
	}
}

// TestUnknownPageNavigationGetsTheNotFoundShell pins the not-found
// boundary: a browser navigating to a page path no route registers is served
// the same data-free shell every public page uses, as a 404, so the client
// router renders its not-found view. It is not a catch-all: an API path, a
// non-navigation request, and an unsafe method keep the JSON denial, and a
// registered page keeps its own policy.
func TestUnknownPageNavigationGetsTheNotFoundShell(t *testing.T) {
	s := securePageTestServer(t)
	h := s.SecureHandler()
	navigate := func(method, target, accept string) *httptest.ResponseRecorder {
		t.Helper()
		r := secureRequest(method, target)
		if accept != "" {
			r.Header.Set("Accept", accept)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		return rr
	}
	const browserAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"

	for _, target := range []string{"/totally-unknown", "/account/unknown?tab=1", "/src/main.jsx", "/apiary"} {
		rr := navigate(http.MethodGet, target, browserAccept)
		if rr.Code != http.StatusNotFound || !strings.Contains(rr.Body.String(), `<div id="root">`) {
			t.Errorf("navigate %s = %d %q, want the 404 page shell", target, rr.Code, rr.Body.String())
		}
		if got := rr.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Errorf("navigate %s Content-Type = %q, want HTML", target, got)
		}
		if got := rr.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("navigate %s Cache-Control = %q, want no-store", target, got)
		}
	}
	if rr := navigate(http.MethodHead, "/totally-unknown", browserAccept); rr.Code != http.StatusNotFound {
		t.Errorf("HEAD unknown page = %d, want 404", rr.Code)
	}

	for _, tc := range []struct{ method, target, accept string }{
		{http.MethodGet, "/api/totally-unknown", browserAccept},
		{http.MethodGet, "/api", browserAccept},
		{http.MethodGet, "/totally-unknown", ""},
		{http.MethodGet, "/totally-unknown", "application/json"},
		{http.MethodPost, "/totally-unknown", browserAccept},
		{http.MethodPost, "/login", browserAccept},
	} {
		rr := navigate(tc.method, tc.target, tc.accept)
		if rr.Code != http.StatusUnauthorized || strings.Contains(rr.Body.String(), "root") {
			t.Errorf("%s %s (Accept %q) = %d %q, want the JSON 401 denial", tc.method, tc.target, tc.accept, rr.Code, rr.Body.String())
			continue
		}
		if body := decode[errorBody](t, rr.Body.Bytes()); body.Code != "authentication_required" {
			t.Errorf("%s %s code = %q, want authentication_required", tc.method, tc.target, body.Code)
		}
	}

	if rr := navigate(http.MethodGet, "/account", browserAccept); rr.Code != http.StatusSeeOther {
		t.Errorf("anonymous navigate /account = %d, want its own policy's 303", rr.Code)
	}
}

func TestSafeReturnDestinationRejectsAmbiguousOrCrossOriginTargets(t *testing.T) {
	for _, target := range []string{"/", "/swagger/", "/account", "/account/sessions?tab=current", "/account?note=two%20words", "/account?next=%2Foffers"} {
		if !safeReturnDestination(target) {
			t.Errorf("safeReturnDestination(%q) = false, want true", target)
		}
	}
	for _, target := range []string{
		"", "account", "https://attacker.example/", "https:attacker.example",
		"//attacker.example/path", `%2F%2Fattacker.example`, `/account%2Fsessions`, `/account%252Fsessions`,
		`/account%2525252Fsessions`, `/account%2525255csessions`,
		`/account%5csessions`, `/account\sessions`, "/account/../login",
		"/account/./sessions", "/account//sessions", "/account\r\nSet-Cookie: bad=1",
	} {
		if safeReturnDestination(target) {
			t.Errorf("safeReturnDestination(%q) = true, want false", target)
		}
	}
	overEncoded := "/account%2Fsessions"
	for range 17 {
		overEncoded = strings.ReplaceAll(overEncoded, "%", "%25")
	}
	if safeReturnDestination(overEncoded) {
		t.Errorf("safeReturnDestination(over-encoded path) = true, want bounded rejection")
	}
}

func TestPagePoliciesReloadCurrentAccountEligibility(t *testing.T) {
	s := securePageTestServer(t)
	userID := auth.UserID("34343434-3434-4434-8434-343434343434")
	seedCredential(t, s.journalPath, userID, "page-state@example.com", authTestPassword, "pending", false)
	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody("page-state@example.com", authTestPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login = %d: %s", rr.Code, rr.Body.String())
	}

	for _, page := range []string{"/history", "/account", "/account/sessions", "/settings"} {
		if rr := c.do(http.MethodGet, page, nil, nil); rr.Code != http.StatusOK {
			t.Errorf("pending GET %s = %d, want 200: %s", page, rr.Code, rr.Body.String())
		}
	}
	rr := c.do(http.MethodGet, "/", nil, nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `id="root"`) {
		t.Fatalf("pending GET / = %d %q, want data-free shell", rr.Code, rr.Body.String())
	}

	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`UPDATE users SET status='active', email_verified_at_ms=1700000000001 WHERE user_id=?`, string(userID)); err != nil {
		t.Fatal(err)
	}
	if rr := c.do(http.MethodGet, "/", nil, nil); rr.Code != http.StatusOK {
		t.Fatalf("verified GET / = %d, want 200 on same session: %s", rr.Code, rr.Body.String())
	}

	if _, err := db.Exec(`UPDATE users SET status='disabled' WHERE user_id=?`, string(userID)); err != nil {
		t.Fatal(err)
	}
	rr = c.do(http.MethodGet, "/account", nil, nil)
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/login?return_to=%2Faccount" {
		t.Errorf("disabled GET /account = %d Location %q, want 303 to login", rr.Code, rr.Header().Get("Location"))
	}
}

func TestSwaggerRequiresCurrentVerifiedAdministrator(t *testing.T) {
	s := securePageTestServer(t)

	seed := func(id auth.UserID, email, status string, verified bool, role auth.Role) *authClient {
		t.Helper()
		seedCredential(t, s.journalPath, id, email, authTestPassword, status, verified)
		db := openJournalFile(t, s.journalPath)
		if _, err := db.Exec(`UPDATE users SET role=? WHERE user_id=?`, string(role), string(id)); err != nil {
			t.Fatal(err)
		}
		c := newAuthClient(t, s)
		if rr := c.postCSRF("/api/auth/login", loginBody(email, authTestPassword)); rr.Code != http.StatusOK {
			t.Fatalf("login %s = %d: %s", email, rr.Code, rr.Body.String())
		}
		return c
	}

	anon := newAuthClient(t, s)
	for _, target := range []string{"/swagger/", "/swagger/index.html", "/swagger/swagger-ui.css"} {
		rr := anon.do(http.MethodGet, target, nil, nil)
		if rr.Code != http.StatusSeeOther || !strings.HasPrefix(rr.Header().Get("Location"), "/login?return_to=") {
			t.Errorf("anonymous GET %s = %d Location %q, want protected page redirect", target, rr.Code, rr.Header().Get("Location"))
		}
	}
	rr := anon.do(http.MethodGet, "/swagger/doc.json", nil, map[string]string{"Accept": "text/html"})
	if rr.Code != http.StatusUnauthorized || decode[errorBody](t, rr.Body.Bytes()).Code != "authentication_required" {
		t.Errorf("anonymous Swagger document = %d %s, want JSON 401 even with HTML Accept", rr.Code, rr.Body.String())
	}

	pending := seed(auth.UserID("35353535-3535-4535-8535-353535353535"), "swagger-pending@example.com", "pending", false, auth.RoleAdmin)
	user := seed(auth.UserID("36363636-3636-4636-8636-363636363636"), "swagger-user@example.com", "active", true, auth.RoleUser)
	adminID := auth.UserID("37373737-3737-4737-8737-373737373737")
	admin := seed(adminID, "swagger-admin@example.com", "active", true, auth.RoleAdmin)

	for _, target := range []string{"/swagger/index.html", "/swagger/doc.json"} {
		if rr := pending.do(http.MethodGet, target, nil, nil); rr.Code != http.StatusForbidden || decode[errorBody](t, rr.Body.Bytes()).Code != "email_verification_required" {
			t.Errorf("pending GET %s = %d %s, want email_verification_required", target, rr.Code, rr.Body.String())
		}
		if rr := user.do(http.MethodGet, target, nil, nil); rr.Code != http.StatusForbidden || decode[errorBody](t, rr.Body.Bytes()).Code != "administrator_required" {
			t.Errorf("user GET %s = %d %s, want administrator_required", target, rr.Code, rr.Body.String())
		}
		if rr := admin.do(http.MethodGet, target, nil, nil); rr.Code != http.StatusOK {
			t.Errorf("admin GET %s = %d, want 200: %s", target, rr.Code, rr.Body.String())
		}
	}

	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`UPDATE users SET role='user' WHERE user_id=?`, string(adminID)); err != nil {
		t.Fatal(err)
	}
	rr = admin.do(http.MethodGet, "/swagger/doc.json", nil, nil)
	if rr.Code != http.StatusForbidden || decode[errorBody](t, rr.Body.Bytes()).Code != "administrator_required" {
		t.Errorf("demoted admin document = %d %s, want immediate role denial", rr.Code, rr.Body.String())
	}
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

func TestPluginRoutesRequireOneValidScopeAtRegistration(t *testing.T) {
	for name, register := range map[string]func(*Server){
		"scope-less PolicyPlugin": func(s *Server) {
			s.register("GET /plugin", PolicyPlugin, func(http.ResponseWriter, *http.Request) {})
		},
		"empty scope": func(s *Server) {
			s.registerPluginScope("GET /plugin", "", func(http.ResponseWriter, *http.Request) {})
		},
		"unknown scope": func(s *Server) {
			s.registerPluginScope("GET /plugin", "admin", func(http.ResponseWriter, *http.Request) {})
		},
		"multiple scopes": func(s *Server) {
			s.registerPluginScope("GET /plugin", journal.PluginDefaultScope, func(http.ResponseWriter, *http.Request) {})
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Server{mux: http.NewServeMux()}
			defer func() {
				if recover() == nil {
					t.Fatal("Plugin route registration did not panic")
				}
			}()
			register(s)
		})
	}
}

// TestEveryRegisteredRouteHasAnExplicitPolicy is the completeness check:
// every pattern routes() adds to s.policies must resolve to one of the
// named policies, never the zero value. Since NewServer calls routes()
// unconditionally, this would already fail loudly (register's panic) the
// moment any test in this package builds a server -- this test additionally
// pins the SET of routes and their policies directly, so a future route
// added straight to routes() without register() (bypassing the panic) is
// still caught here.
func TestEveryRegisteredRouteHasAnExplicitPolicy(t *testing.T) {
	s := newTestServer(t, nil, nil)
	want := map[string]RoutePolicy{
		"GET /api/tax-config":                                    PolicyPublic,
		"GET /health":                                            PolicyPublic,
		"GET /api/auth/csrf":                                     PolicyPublic,
		"POST /api/auth/login":                                   PolicyPublic,
		"GET /api/auth/authorize":                                PolicyPublic,
		"GET /api/auth/authorize/preview":                        PolicyVerifiedBrowser,
		"POST /api/auth/authorize/approve":                       PolicyVerifiedBrowser,
		"POST /api/auth/authorize/deny":                          PolicyVerifiedBrowser,
		"POST /api/auth/token":                                   PolicyPublic,
		"POST /api/auth/revoke":                                  PolicyPublic,
		"POST /api/client-errors":                                PolicyPublic,
		"POST /api/auth/register":                                PolicyPublic,
		"POST /api/auth/email/verification":                      PolicyPublic,
		"POST /api/auth/email/verify":                            PolicyPublic,
		"POST /api/auth/logout":                                  PolicyBrowserOrPlugin,
		"GET /api/me":                                            PolicyBrowserOrPlugin,
		"PUT /api/me/profile":                                    PolicyBrowser,
		"POST /api/me/email":                                     PolicyBrowser,
		"POST /api/auth/email/change-confirm":                    PolicyPublic,
		"PUT /api/me/password":                                   PolicyBrowser,
		"POST /api/me/sign-out-everywhere":                       PolicyBrowser,
		"POST /api/auth/password/reset-request":                  PolicyPublic,
		"POST /api/auth/password/reset":                          PolicyPublic,
		"GET /api/sessions":                                      PolicyBrowser,
		"DELETE /api/sessions/{id}":                              PolicyBrowser,
		"GET /api/characters":                                    PolicyVerifiedBrowser,
		"GET /api/billing":                                       PolicyVerifiedBrowser,
		"POST /api/billing/preview":                              PolicyVerifiedBrowser,
		"POST /api/billing/contexts":                             PolicyPublic,
		"GET /api/billing/contexts/{handle}":                     PolicyVerifiedBrowser,
		"GET /api/billing/purchases/{id}":                        PolicyVerifiedBrowser,
		"POST /api/billing/checkout":                             PolicyVerifiedBrowser,
		"POST /api/billing/increases/preview":                    PolicyVerifiedBrowser,
		"POST /api/billing/increases":                            PolicyVerifiedBrowser,
		"POST /api/billing/reductions/preview":                   PolicyVerifiedBrowser,
		"POST /api/billing/reductions":                           PolicyVerifiedBrowser,
		"POST /api/billing/renewal/preview":                      PolicyVerifiedBrowser,
		"POST /api/billing/renewal":                              PolicyVerifiedBrowser,
		"POST /api/billing/purchases/{id}/reconcile":             PolicyVerifiedBrowser,
		"POST /api/billing/portal":                               PolicyVerifiedBrowser,
		"POST /api/billing/stripe-webhook":                       PolicyStripeSignature,
		"GET /api/character-connections/{handle}":                PolicyVerifiedBrowser,
		"POST /api/character-connections/{handle}/confirm":       PolicyVerifiedBrowser,
		"GET /characters/confirm":                                PolicyBrowserPage,
		"PUT /api/characters/{character_id}/assignment":          PolicyVerifiedBrowser,
		"DELETE /api/characters/{character_id}/assignment":       PolicyVerifiedBrowser,
		"PUT /api/me/primary-character":                          PolicyVerifiedBrowser,
		"GET /api/devices":                                       PolicyBrowser,
		"DELETE /api/devices/{id}":                               PolicyBrowser,
		"GET /login":                                             PolicyPublic,
		"GET /register":                                          PolicyPublic,
		"GET /verify-email":                                      PolicyPublic,
		"GET /change-email/confirm":                              PolicyPublic,
		"GET /forgot-password":                                   PolicyPublic,
		"GET /reset-password":                                    PolicyPublic,
		"GET /reactivate":                                        PolicyPublic,
		"GET /authorize":                                         PolicyBrowserPage,
		"GET /assets/{path...}":                                  PolicyPublic,
		"GET /favicon.svg":                                       PolicyPublic,
		"GET /{$}":                                               PolicyPublic,
		"GET /account":                                           PolicyBrowserPage,
		"GET /account/identity":                                  PolicyBrowserPage,
		"GET /account/sessions":                                  PolicyBrowserPage,
		"GET /account/devices":                                   PolicyBrowserPage,
		"GET /account/profile":                                   PolicyBrowserPage,
		"GET /account/password":                                  PolicyBrowserPage,
		"GET /account/email":                                     PolicyBrowserPage,
		"GET /history":                                           PolicyBrowserPage,
		"GET /settings":                                          PolicyBrowserPage,
		"GET /billing":                                           PolicyPublic,
		"GET /api/last-buy/{item_id}":                            PolicyPublic,
		"GET /api/offers":                                        PolicyPublic,
		"PUT /api/overrides/{uuid}":                              PolicyPublic,
		"GET /api/preferences":                                   PolicyBrowserOrPluginScope,
		"PUT /api/preferences":                                   PolicyVerifiedBrowser,
		"GET /api/flips":                                         PolicyPublic,
		"GET /api/history":                                       PolicyPublic,
		"GET /api/timeseries":                                    PolicyPublic,
		"GET /api/top-items":                                     PolicyPublic,
		"GET /api/quote/{item_id}":                               PolicyPublic,
		"POST /api/decisions":                                    PolicyPublic,
		"POST /api/recommendations":                              PolicyPublic,
		"POST /api/offers":                                       PolicyPublic,
		"POST /api/offer-observations":                           PolicyPublic,
		"GET /api/slots":                                         PolicyPublic,
		"POST /api/character-detections":                         PolicyPluginSession,
		"GET /api/characters/{character_id}/last-buy/{item_id}":  PolicyBrowserOrPluginScope,
		"GET /api/characters/{character_id}/offers":              PolicyVerifiedBrowser,
		"PUT /api/characters/{character_id}/overrides/{uuid}":    PolicyVerifiedBrowser,
		"GET /api/characters/{character_id}/flips":               PolicyBrowserOrPluginScope,
		"GET /api/characters/{character_id}/history":             PolicyVerifiedBrowser,
		"GET /api/characters/{character_id}/timeseries":          PolicyVerifiedBrowser,
		"GET /api/characters/{character_id}/top-items":           PolicyVerifiedBrowser,
		"GET /api/characters/{character_id}/quote/{item_id}":     PolicyBrowserOrPluginScope,
		"POST /api/characters/{character_id}/decisions":          PolicyBrowserOrPluginScope,
		"POST /api/characters/{character_id}/recommendations":    PolicyBrowserOrPluginScope,
		"POST /api/characters/{character_id}/offers":             PolicyPlugin,
		"POST /api/characters/{character_id}/offer-observations": PolicyPlugin,
		"GET /api/characters/{character_id}/slots":               PolicyPlugin,
		"POST /api/characters/{character_id}/billing-contexts":   PolicyPlugin,
		"GET /swagger/doc.json":                                  PolicyAdmin,
		"GET /swagger/index.html":                                PolicyAdminPage,
		"GET /swagger/":                                          PolicyAdminPage,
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
	// A Character route needs exactly the Plugin scope its unscoped route
	// does: reaching a Character is never a capability.
	for pattern, scope := range map[string]string{
		"GET /api/characters/{character_id}/last-buy/{item_id}":  journal.PluginScopeTradesRead,
		"GET /api/characters/{character_id}/flips":               journal.PluginScopeTradesRead,
		"GET /api/characters/{character_id}/slots":               journal.PluginScopeTradesRead,
		"POST /api/characters/{character_id}/billing-contexts":   journal.PluginScopeRecommendationsRead,
		"GET /api/characters/{character_id}/quote/{item_id}":     journal.PluginScopeRecommendationsRead,
		"POST /api/characters/{character_id}/recommendations":    journal.PluginScopeRecommendationsRead,
		"POST /api/characters/{character_id}/decisions":          journal.PluginScopeDecisionsWrite,
		"POST /api/characters/{character_id}/offers":             journal.PluginScopeOffersWrite,
		"POST /api/characters/{character_id}/offer-observations": journal.PluginScopeOffersWrite,
	} {
		if got := s.pluginScopes[pattern]; got != scope {
			t.Errorf("route %q Plugin scope = %q, want %q", pattern, got, scope)
		}
	}
	// Explicitly gone, not merely reclassified: AC7 requires these removed
	// outright, including compatibility registrations.
	for _, removed := range []string{"POST /api/import", "GET /api/recommendations"} {
		if _, ok := s.policies[removed]; ok {
			t.Errorf("route %q is still registered; it must be removed outright", removed)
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

// TestCredentialConflictAndPluginBearerRejectDuplicateAuthorizationHeaders
// pins the two places Header.Get used to discard a second credential: a
// Browser cookie must conflict with any Authorization field, including an
// empty first value, and Plugin routes accept exactly one bearer field.
func TestCredentialConflictAndPluginBearerRejectDuplicateAuthorizationHeaders(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("50505050-5050-4050-8050-505050505050")
	seedCredential(t, s.journalPath, owner, "duplicate-header@example.com", authTestPassword, "active", true)
	client := loginAs(t, s, "duplicate-header@example.com")
	token := issuePluginBearer(t, s, client, "")

	t.Run("browser cookie plus empty and bearer values", func(t *testing.T) {
		req := secureRequest(http.MethodGet, "/api/me")
		cookie, ok := client.sessionCookie()
		if !ok {
			t.Fatal("login did not establish a Browser session cookie")
		}
		req.AddCookie(cookie)
		req.Header.Add("Authorization", "")
		req.Header.Add("Authorization", "Bearer "+token)

		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("GET /api/me = %d, want 400: %s", rr.Code, rr.Body.String())
		}
		if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "ambiguous_credentials" {
			t.Errorf("error code = %q, want ambiguous_credentials", got)
		}
	})

	t.Run("plugin route has two bearer values", func(t *testing.T) {
		req := pluginRequest(http.MethodPost, bearerChar(token, "/offers"), []byte(`[]`), token)
		req.Header.Add("Authorization", "Bearer invalid-second-value")

		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("POST /api/offers = %d, want 401: %s", rr.Code, rr.Body.String())
		}
		if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "authentication_required" {
			t.Errorf("error code = %q, want authentication_required", got)
		}
	})
}

// TestSecureHandlerDeniesEveryNonPublicPolicy pins that every non-public route
// is unreachable through the real production entry point to a caller
// presenting NO credentials at all. Routes whose policy has a real check
// (Browser, VerifiedBrowser, Admin) reach it and are refused 401 because there
// is no session; Plugin routes, which check a bearer token instead, are
// refused the same way without one. Both must look identical from outside,
// which is what this asserts.
func TestSecureHandlerDeniesEveryNonPublicPolicy(t *testing.T) {
	s := secureTestServer(t)
	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/auth/authorize/preview?request_id=11111111-1111-4111-8111-111111111111"},
		{http.MethodPost, "/api/auth/authorize/approve"},
		{http.MethodPost, "/api/auth/authorize/deny"},
		{http.MethodPost, "/api/character-detections"},
		{http.MethodGet, "/api/character-connections/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
		{http.MethodPost, "/api/character-connections/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA/confirm"},
		{http.MethodPut, "/api/me/primary-character"},
		{http.MethodGet, "/api/preferences"},
		{http.MethodPut, "/api/preferences"},
		{http.MethodGet, "/api/me"},
		{http.MethodPost, "/api/auth/logout"},
		{http.MethodGet, "/api/sessions"},
		{http.MethodDelete, "/api/sessions/some-id"},
		{http.MethodPost, "/api/me/sign-out-everywhere"},
		{http.MethodGet, "/swagger/doc.json"},
	}
	// Every Character Portfolio route checks credentials before resolving the Character.
	for _, route := range []struct{ method, suffix string }{
		{http.MethodGet, "/offers"},
		{http.MethodGet, "/flips"},
		{http.MethodGet, "/timeseries"},
		{http.MethodGet, "/top-items"},
		{http.MethodGet, "/history"},
		{http.MethodGet, "/last-buy/1"},
		{http.MethodPut, "/overrides/some-uuid"},
		{http.MethodGet, "/quote/561"},
		{http.MethodPost, "/offers"},
		{http.MethodPost, "/offer-observations"},
		{http.MethodGet, "/slots"},
		{http.MethodPost, "/decisions"},
		{http.MethodPost, "/recommendations"},
		{http.MethodPut, "/assignment"},
		{http.MethodDelete, "/assignment"},
	} {
		routes = append(routes, struct{ method, path string }{route.method, charPath(testOwnerID, route.suffix)})
	}
	for _, tc := range routes {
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
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, charPath(testOwnerID, "/offers")))
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET offers (denied) Cache-Control = %q, want %q", got, "no-store")
	}

	rr = httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/tax-config"))
	if got := rr.Header().Get("Cache-Control"); got != "" {
		t.Errorf("GET /api/tax-config Cache-Control = %q, want unset (not personal/auth)", got)
	}
}

// TestSecureHandlerHardensEveryResponse covers each kind of response
// SecureHandler writes, including the /authorize shell a signed-in visitor
// would otherwise approve from inside a hostile frame and a rejection written
// before any route is resolved.
func TestSecureHandlerHardensEveryResponse(t *testing.T) {
	s := securePageTestServer(t)
	shell := `<!doctype html><meta name="referrer" content="no-referrer" /><div id="root"></div>`
	if err := os.WriteFile(filepath.Join(s.webDist, "index.html"), []byte(shell), 0o644); err != nil {
		t.Fatal(err)
	}
	seedCredential(t, s.journalPath, "45454545-4545-4545-8545-454545454545", "framing@example.com", authTestPassword, "active", true)
	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody("framing@example.com", authTestPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login = %d: %s", rr.Code, rr.Body.String())
	}
	serve := func(r *http.Request) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, r)
		return rr
	}
	foreign := secureRequest(http.MethodGet, "/api/tax-config")
	foreign.Host = "attacker.example.com"

	for _, tc := range []struct {
		name   string
		rr     *httptest.ResponseRecorder
		status int
	}{
		{"page shell", serve(secureRequest(http.MethodGet, "/login")), http.StatusOK},
		{"/authorize shell", c.do(http.MethodGet, "/authorize?request_id=x", nil, nil), http.StatusOK},
		{"API JSON", serve(secureRequest(http.MethodGet, "/api/tax-config")), http.StatusOK},
		{"static asset", serve(secureRequest(http.MethodGet, "/assets/shell.js")), http.StatusOK},
		{"unknown route", serve(secureRequest(http.MethodGet, "/api/totally-unknown-path")), http.StatusUnauthorized},
		{"origin mismatch", serve(foreign), http.StatusBadRequest},
	} {
		if tc.rr.Code != tc.status {
			t.Errorf("%s = %d, want %d: %s", tc.name, tc.rr.Code, tc.status, tc.rr.Body.String())
		}
		for header, want := range map[string]string{
			"Content-Security-Policy":   "frame-ancestors 'none'",
			"X-Frame-Options":           "DENY",
			"X-Content-Type-Options":    "nosniff",
			"Strict-Transport-Security": "max-age=31536000",
		} {
			if got := tc.rr.Header().Values(header); len(got) != 1 || got[0] != want {
				t.Errorf("%s %s = %q, want %q", tc.name, header, got, want)
			}
		}
	}
}

// TestSecureHandlerSendsHSTSOnlyForANonLoopbackOrigin: HSTS pins a host on
// every port, so a loopback origin must never send it.
func TestSecureHandlerSendsHSTSOnlyForANonLoopbackOrigin(t *testing.T) {
	s := secureTestServer(t)
	for origin, want := range map[string]string{
		"https://flip.example.com":    "max-age=31536000",
		"https://127.0.0.1.example":   "max-age=31536000",
		"https://localhost:8443":      "",
		"https://LOCALHOST.:8443":     "",
		"https://flip.localhost:8443": "",
		"https://127.0.0.1:8443":      "",
		"https://127.8.9.10":          "",
		"https://[::1]:8443":          "",
		"https://[::ffff:127.0.0.1]":  "",
	} {
		host := strings.TrimPrefix(origin, "https://")
		s.security = SecurityConfig{Origin: origin, scheme: "https", host: host, RecoveryKeys: testRecoveryKeys}
		req := secureRequest(http.MethodGet, "/api/tax-config")
		req.Host = host
		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Errorf("%s GET /api/tax-config = %d, want 200: %s", origin, rr.Code, rr.Body.String())
		}
		if got := rr.Header().Get("Strict-Transport-Security"); got != want {
			t.Errorf("%s Strict-Transport-Security = %q, want %q", origin, got, want)
		}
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

	t.Run("mixed credentials bypass failing session load", func(t *testing.T) {
		s := secureTestServer(t)
		s.journalPath = t.TempDir() // a directory makes session loading fail
		req := secureRequest(http.MethodGet, "/api/sessions")
		req.Header.Set("Authorization", "Bearer presented-token")
		req.AddCookie(&http.Cookie{Name: browserSessionCookieName, Value: "presented-token"})
		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 before session load: %s", rr.Code, rr.Body.String())
		}
		if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "ambiguous_credentials" {
			t.Errorf("code = %q, want ambiguous_credentials", got)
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

// TestAuthorizeShellKeepsSameOriginReferrer pins the /authorize page's
// referrer policy. Its Approve and Deny buttons are plain form POSTs; under
// no-referrer a browser sends them with "Origin: null" and no Referer, and
// gorilla/csrf rejects every decision as csrf_invalid. The header and the
// shell's meta tag (which overrides the header) must both say same-origin.
func TestAuthorizeShellKeepsSameOriginReferrer(t *testing.T) {
	s := securePageTestServer(t)
	shell := `<!doctype html><head><meta charset="UTF-8" /><meta name="referrer" content="no-referrer" /><script type="module" src="/assets/shell.js"></script></head><div id="root"></div>`
	if err := os.WriteFile(filepath.Join(s.webDist, "index.html"), []byte(shell), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rr := httptest.NewRecorder()
		s.handlePageShell(rr, secureRequest(method, "/authorize?request_id=x"))
		if rr.Code != http.StatusOK {
			t.Fatalf("%s /authorize = %d: %s", method, rr.Code, rr.Body.String())
		}
		if got := rr.Header().Get("Referrer-Policy"); got != "same-origin" {
			t.Errorf("%s /authorize Referrer-Policy = %q, want same-origin", method, got)
		}
		if method == http.MethodHead {
			if rr.Body.Len() != 0 {
				t.Errorf("HEAD /authorize wrote a body: %s", rr.Body.String())
			}
			continue
		}
		want := strings.Replace(shell, `content="no-referrer"`, `content="same-origin"`, 1)
		if got := rr.Body.String(); got != want {
			t.Errorf("/authorize shell = %s, want %s", got, want)
		}
	}
}

// TestOrdinaryPageShellsKeepNoReferrer: every page but /authorize states
// no-referrer in its header as well as its unchanged meta tag.
func TestOrdinaryPageShellsKeepNoReferrer(t *testing.T) {
	s := securePageTestServer(t)
	shell := `<!doctype html><meta name="referrer" content="no-referrer" /><div id="root"></div>`
	if err := os.WriteFile(filepath.Join(s.webDist, "index.html"), []byte(shell), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/history", "/settings", "/billing", "/account", "/account/sessions", "/account/devices",
		"/account/profile", "/account/password", "/account/email", "/login", "/register", "/verify-email",
		"/change-email/confirm", "/forgot-password", "/reset-password", "/reactivate"} {
		rr := httptest.NewRecorder()
		s.handlePageShell(rr, secureRequest(http.MethodGet, path))
		if rr.Code != http.StatusOK || rr.Body.String() != shell {
			t.Errorf("GET %s = %d %s, want the shell unchanged", path, rr.Code, rr.Body.String())
		}
		if got := rr.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("GET %s Referrer-Policy = %q, want no-referrer", path, got)
		}
	}
}

// TestAuthorizeShellFailsClosedOnAnUnusablePolicy: a shell whose policy the
// server cannot replace exactly once, ahead of every resource it loads, is
// never served to /authorize -- not with the header contradicting the meta,
// and not with a resource fetched before the policy applies.
func TestAuthorizeShellFailsClosedOnAnUnusablePolicy(t *testing.T) {
	for name, shell := range map[string]string{
		"missing":        `<!doctype html><div id="root"></div>`,
		"other policy":   `<!doctype html><meta name="referrer" content="origin" /><div id="root"></div>`,
		"duplicated":     `<!doctype html><meta name="referrer" content="no-referrer" /><meta name="referrer" content="no-referrer" /><div id="root"></div>`,
		"second policy":  `<!doctype html><meta name="referrer" content="no-referrer" /><meta name="Referrer" content="unsafe-url" /><div id="root"></div>`,
		"after a script": `<!doctype html><script src="/assets/shell.js"></script><meta name="referrer" content="no-referrer" /><div id="root"></div>`,
		"after a link":   `<!doctype html><LINK rel="icon" href="/favicon.svg"><meta name="referrer" content="no-referrer" /><div id="root"></div>`,
	} {
		t.Run(name, func(t *testing.T) {
			s := securePageTestServer(t)
			if err := os.WriteFile(filepath.Join(s.webDist, "index.html"), []byte(shell), 0o644); err != nil {
				t.Fatal(err)
			}
			rr := httptest.NewRecorder()
			s.handlePageShell(rr, secureRequest(http.MethodGet, "/authorize?request_id=x"))
			if rr.Code != http.StatusInternalServerError {
				t.Fatalf("/authorize = %d, want 500: %s", rr.Code, rr.Body.String())
			}
			if strings.Contains(rr.Body.String(), "root") || rr.Header().Get("Referrer-Policy") == "same-origin" {
				t.Errorf("/authorize served a shell or same-origin policy: %v %s", rr.Header(), rr.Body.String())
			}
		})
	}
}

// TestSourceShellStatesItsPolicyBeforeAnythingItLoads holds web/index.html,
// the shell Vite builds from, to what serveAuthorizeShell rewrites.
func TestSourceShellStatesItsPolicyBeforeAnythingItLoads(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "web", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	rewritten, err := authorizeShell(source)
	if err != nil {
		t.Fatalf("web/index.html: %v", err)
	}
	if !strings.Contains(string(rewritten), `<meta name="referrer" content="same-origin" />`) {
		t.Errorf("rewritten shell = %s", rewritten)
	}
}
