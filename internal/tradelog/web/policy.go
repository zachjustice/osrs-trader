package web

// This file is the route-policy registry issue #28 (T1: Secure server entry
// points and deny unclassified routes) builds. Every route this package
// serves is registered through register(), which requires an explicit
// RoutePolicy -- there is no bare s.mux.HandleFunc anywhere else in this
// package, and register() panics on the zero value, so a route added
// without a policy fails the moment any test builds a Server (every test
// does, via NewServer/mustNewServer), not silently in production.
//
// s.Handler() (see web.go) is unchanged: the raw mux, no policy
// enforcement, exactly what this package's own httptest-based regression
// suite has always exercised -- that suite pins handler CORRECTNESS
// (Account scoping, FIFO matching, tier semantics, ...), a different
// concern from whether a caller is allowed to reach the handler at all.
// SecureHandler() is the new, second entry point: it wraps the same mux
// with the policy check, the canonical-origin/forwarded-header guard, and
// the shared response headers, and is what cmd/flip/web.go binds to a real
// listener. Nothing in this package's own test suite needs to change
// because of it; new tests here and in e2e exercise SecureHandler()
// directly to pin denial.
//
// T1 has no session store, no bearer-token verifier and no administrator
// check -- those are later steps (see plans/userlogin/README.md). So the
// policy check below is intentionally simple: PolicyPublic passes,
// everything else is unconditionally denied. That is not a placeholder to
// special-case later; it is the correct behavior for "no authentication
// mechanism exists yet", and later steps change it by supplying a real
// Principal to check against, not by rewriting this file.
import (
	"fmt"
	"net/http"
)

// RoutePolicy is who may reach a route. The zero value (policyUnset) is
// deliberately invalid -- every call to register() must name one of the
// five below explicitly, matching the acceptance criterion that one
// centralized registry requires an explicit policy for every route.
type RoutePolicy int

const (
	policyUnset RoutePolicy = iota

	// PolicyPublic requires no login. A public handler must not infer
	// account identity from request input (api.md's common rule) -- there
	// is no session to read one from anyway in this build.
	PolicyPublic

	// PolicyBrowser requires a live browser cookie session. No session
	// mechanism exists yet (that is step 03's T2, plans/userlogin/README.md),
	// so every PolicyBrowser route is denied unconditionally until one does.
	PolicyBrowser

	// PolicyVerifiedBrowser requires a live browser session AND a verified,
	// active account. Denied unconditionally for the same reason as
	// PolicyBrowser.
	PolicyVerifiedBrowser

	// PolicyPlugin requires a bearer access token with the route's scope
	// (RuneLite plugin, step 05). Denied unconditionally: no token verifier
	// exists yet.
	PolicyPlugin

	// PolicyAdmin requires a verified session with the administrator role
	// (step 06/T6 of this epic, issue #33). Denied unconditionally.
	PolicyAdmin
)

func (p RoutePolicy) String() string {
	switch p {
	case PolicyPublic:
		return "Public"
	case PolicyBrowser:
		return "Browser"
	case PolicyVerifiedBrowser:
		return "VerifiedBrowser"
	case PolicyPlugin:
		return "Plugin"
	case PolicyAdmin:
		return "Admin"
	default:
		return "Unset"
	}
}

// register is the ONLY path by which a pattern reaches s.mux. It panics on
// an unset policy rather than defaulting to Public or Browser: a silent
// default here is exactly the "one flag away from being lifted" mistake
// the old ErrAuthenticationRequired refusal existed to avoid (see git
// history of startup.go), just moved from a doc comment into code a test
// cannot skip.
func (s *Server) register(pattern string, policy RoutePolicy, handler http.HandlerFunc) {
	if policy == policyUnset {
		panic(fmt.Sprintf("web: route %q registered without an explicit RoutePolicy", pattern))
	}
	if s.policies == nil {
		s.policies = map[string]RoutePolicy{}
	}
	s.policies[pattern] = policy
	s.mux.HandleFunc(pattern, handler)
}

// SecureHandler returns the http.Handler a real deployment binds to a
// listener: s.Handler() (the raw mux) wrapped with the policy check, the
// canonical-origin/forwarded-header guard, and the shared response headers.
// cmd/flip/web.go is the only production caller; tests use it directly to
// pin denial without spinning up a TCP listener.
func (s *Server) SecureHandler() http.Handler {
	return s.canonicalOriginMiddleware(s.policyMiddleware(s.Handler()))
}

// policyMiddleware looks up which pattern s.mux would have dispatched to
// (http.ServeMux.Handler reports this WITHOUT invoking the handler -- see
// https://pkg.go.dev/net/http#ServeMux.Handler) and enforces that pattern's
// policy before the real handler ever runs. A path that matched nothing
// registered gets pattern == "", which is absent from s.policies and so
// denied by the same default as every other unclassified route: this is
// what keeps an unknown route or an unsupported method from reaching a
// personal handler through a static-file fallback, an alias, or an
// unclassified catch-all -- there is no fallback branch here that calls a
// handler without first resolving its policy.
func (s *Server) policyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status, code, detail := checkCredentialConflict(r); status != 0 {
			applySecurityResponseHeaders(w, true)
			writeErrorCode(w, status, code, detail)
			return
		}

		_, pattern := s.mux.Handler(r)
		policy, known := s.policies[pattern]
		if !known {
			policy = policyUnset
		}

		personal := policy != PolicyPublic
		applySecurityResponseHeaders(w, personal || isAuthPath(r.URL.Path))

		switch policy {
		case PolicyPublic:
			next.ServeHTTP(w, r)
		case PolicyBrowser, PolicyVerifiedBrowser, PolicyPlugin, PolicyAdmin:
			// No session store, bearer verifier or administrator check
			// exists in this build (see the package doc comment above), so
			// every protected policy denies unconditionally: there is no
			// credential this build could ever accept.
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
				"Authentication is not available in this build.")
		default:
			// policyUnset: no registered route matched this request at all.
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
				"Authentication is not available in this build.")
		}
	})
}

// isAuthPath marks the explicit authentication entry points (currently
// just /api/auth/csrf) so their responses get no-store/Vary treatment even
// though they are Public -- api.md's common rule calls these out
// specifically ("Set Cache-Control: no-store on personal/auth responses").
func isAuthPath(path string) bool {
	return len(path) >= len("/api/auth/") && path[:len("/api/auth/")] == "/api/auth/"
}

// checkCredentialConflict implements the one credential rule this build can
// already enforce without a session store: a request MUST NOT carry both a
// browser session cookie and a bearer token, even for what would be the
// same account once both exist. Checked ahead of the policy switch so it
// applies uniformly regardless of which policy the route carries.
func checkCredentialConflict(r *http.Request) (status int, code, detail string) {
	_, cookieErr := r.Cookie(browserSessionCookieName)
	hasCookie := cookieErr == nil
	hasBearer := r.Header.Get("Authorization") != ""
	if hasCookie && hasBearer {
		return http.StatusBadRequest, "ambiguous_credentials",
			"Request must not present both a browser session cookie and a bearer token."
	}
	return 0, "", ""
}

// browserSessionCookieName is the future session cookie's name (see
// plans/userlogin/contracts/api.md step 03: "__Host-flip_session"). No code
// in this build sets it yet -- checkCredentialConflict only needs to
// recognize it on an incoming request.
const browserSessionCookieName = "__Host-flip_session"

// applySecurityResponseHeaders sets Cache-Control: no-store and
// Vary: Cookie, Authorization on any response that could vary by
// credentials (every non-Public route, and the Public auth entry points).
// It must run before the inner handler writes a status code, since HTTP
// headers cannot follow one.
func applySecurityResponseHeaders(w http.ResponseWriter, sensitive bool) {
	if !sensitive {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Cookie, Authorization")
}
