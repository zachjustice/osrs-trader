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
// T1 shipped with no session store, bearer-token verifier, or administrator
// check, so every protected policy initially denied unconditionally.
// Issue #29 (T2) supplies the first real Principal check -- authenticateBrowser,
// backed by the Browser session store (sessions.go) -- and switches
// PolicyBrowser and PolicyVerifiedUnavailable over to it below. Issue #30
// uses that Browser policy for session listing and targeted revocation.
// Issue #31 (T4) makes PolicyVerifiedBrowser real for the owned Offer
// ledger (GET /api/offers, GET /api/last-buy/{item_id},
// PUT /api/overrides/{uuid}), whose handlers now read and write through the
// CALLER's Principal (offers_api.go). Issue #33 makes the page policies and
// administrator policy real for the approved page shells and Swagger.
// PolicyVerifiedBrowserDeferred and PolicyPlugin remain unconditional
// denials until their owning slices land.
import (
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// RoutePolicy is who may reach a route. The zero value (policyUnset) is
// deliberately invalid -- every call to register() must name one of the
// named policies below explicitly, matching the acceptance criterion that
// one centralized registry requires an explicit policy for every route.
type RoutePolicy int

const (
	policyUnset RoutePolicy = iota

	// PolicyPublic requires no login. A public handler must not infer
	// account identity from request input (api.md's common rule) -- there
	// is no session to read one from anyway in this build.
	PolicyPublic

	// PolicyBrowser requires a live browser cookie session and admits pending
	// as well as verified active Accounts. Current Account eligibility is
	// reloaded on every request.
	PolicyBrowser

	// PolicyBrowserPage is PolicyBrowser for an HTML navigation shell. A
	// missing or invalid session redirects to login with a validated relative
	// return path; authenticated pending Accounts are admitted.
	PolicyBrowserPage

	// PolicyVerifiedBrowser requires a live browser session AND a verified,
	// active Account: a missing/expired/revoked/ineligible session is 401,
	// and a valid but PENDING session is 403 email_verification_required
	// (api.md step 03: "Personal trading APIs ... require an active verified
	// account"). Both checks reload the current Account row on every request
	// (authenticateBrowser), so a verification or status change takes effect
	// on the caller's next request without touching the session.
	//
	// A caller that clears both reaches the pattern's registered handler with
	// its Principal attached to the request context, and that Principal --
	// never Config.UserID, never anything parsed out of the request -- is the
	// owner every personal repository the handler opens is scoped to (see
	// journalForPrincipal in web.go). Issue #31 (T4) carries the owned Offer
	// ledger: GET /api/offers, GET /api/last-buy/{item_id} and
	// PUT /api/overrides/{uuid}.
	PolicyVerifiedBrowser

	// PolicyVerifiedBrowserPage is the trading-page form of
	// PolicyVerifiedBrowser. Missing authentication redirects to login, while
	// an authenticated pending Account receives the same JSON 403
	// email_verification_required as the API policy (never a login loop).
	PolicyVerifiedBrowserPage

	// PolicyVerifiedBrowserDeferred is PolicyVerifiedBrowser, deferred: the
	// interim policy for personal routes whose TARGET policy is Verified
	// Browser but whose handler still reads through this Server's single
	// configured Config.UserID rather than the caller's Principal --
	// GET /api/flips, GET /api/timeseries and GET /api/top-items, the
	// derived-history reads owned by issue #32 (T5).
	//
	// It exists because issue #31 made PolicyVerifiedBrowser a REAL check,
	// and a real check admits every route carrying that policy. Leaving these
	// three on it would have exposed three handlers this slice does not port
	// -- each of which would answer a verified caller with whatever Account
	// Config.UserID happens to name. Denying them unconditionally, exactly as
	// issue #28 left them, is what keeps "one slice lifts one denial by
	// adding the check it needs" true in both directions. Issue #32 deletes
	// this constant by moving its three routes onto PolicyVerifiedBrowser.
	PolicyVerifiedBrowserDeferred

	// PolicyPlugin requires a bearer access token with the route's scope
	// (RuneLite plugin, step 05). Denied unconditionally: no token verifier
	// exists yet.
	PolicyPlugin

	// PolicyAdmin requires a verified, active Browser session with the current
	// administrator role and returns API-style JSON denials.
	PolicyAdmin

	// PolicyAdminPage applies the same live authorization to HTML navigation.
	// Only missing/invalid authentication redirects to login; pending and
	// non-administrator Accounts receive JSON 403 denials without a loop.
	PolicyAdminPage

	// PolicyVerifiedUnavailable is issue #29 (T2)'s policy for the five
	// target routes api.md names as "authenticate, then safe 503":
	// POST /api/recommendations, GET /api/quote/{item_id},
	// POST /api/decisions, POST /api/offers, POST /api/offer-observations.
	// It requires the same live, verified Browser session as
	// PolicyVerifiedBrowser (missing/invalid/revoked/ineligible session ->
	// 401; a valid but pending session -> 403 email_verification_required),
	// but a caller that clears both checks NEVER reaches next(): the
	// policyMiddleware case for this value dispatches straight to one of
	// Server's precomputed safe-503 responders (see web.go's
	// recommendationsUnavailable/decisionsUnavailable/quoteUnavailable and
	// dispatchUnavailable below) instead of the pattern's registered mux
	// handler.
	//
	// That split matters because GET /api/quote/{item_id} and
	// POST /api/decisions are ALSO registered (same pattern) to this
	// package's existing handleQuote/handleDecisions -- real
	// implementations this package's own httptest suite exercises directly
	// through the raw, policy-free Handler() (see web_test.go/horizon_test.go).
	// Those tests must keep working unchanged, so the mux registration for
	// those two patterns is untouched; only their entry in s.policies moves
	// off PolicyPlugin. A caller that reaches them through SecureHandler,
	// even fully verified, is answered by the 503 responder and the mux's
	// registered handler is never invoked -- "requests never invoke legacy
	// implementations or write journal records" (issue #29's acceptance
	// criteria) holds by construction, not by the handler's own behavior.
	//
	// POST /api/offers and POST /api/offer-observations keep PolicyPlugin
	// unchanged rather than moving here: api.md's target contract scopes
	// both to Plugin bearer credentials only (no Browser alternative), and
	// no bearer verifier exists in this build (see PolicyPlugin above), so
	// "verified caller" can never occur for them until issue #6 (step 05)
	// lands -- there is nothing this slice could newly enforce.
	PolicyVerifiedUnavailable
)

func (p RoutePolicy) String() string {
	switch p {
	case PolicyPublic:
		return "Public"
	case PolicyBrowser:
		return "Browser"
	case PolicyBrowserPage:
		return "BrowserPage"
	case PolicyVerifiedBrowser:
		return "VerifiedBrowser"
	case PolicyVerifiedBrowserPage:
		return "VerifiedBrowserPage"
	case PolicyVerifiedBrowserDeferred:
		return "VerifiedBrowserDeferred"
	case PolicyPlugin:
		return "Plugin"
	case PolicyAdmin:
		return "Admin"
	case PolicyAdminPage:
		return "AdminPage"
	case PolicyVerifiedUnavailable:
		return "VerifiedUnavailable"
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
// The response-header wrapper is outermost so even an origin or session-load
// failure on a personal route cannot accidentally become cacheable.
// cmd/flip/web.go is the only production caller; tests use it directly to
// pin denial without spinning up a TCP listener.
func (s *Server) SecureHandler() http.Handler {
	return s.securityResponseHeadersMiddleware(
		s.canonicalOriginMiddleware(s.sessionLoadMiddleware(s.policyMiddleware(s.Handler()))),
	)
}

// securityResponseHeadersMiddleware classifies the route without dispatching
// it and applies the credential-varying response headers before any inner
// middleware can reject the request. policyMiddleware deliberately repeats
// this at the authorization boundary: keeping that local assertion means a
// future change to the wrapper stack cannot silently weaken its contract.
func (s *Server) securityResponseHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := s.mux.Handler(r)
		policy, known := s.policies[pattern]
		if !known {
			policy = policyUnset
		}
		applySecurityResponseHeaders(w, policy != PolicyPublic || isAuthPath(r.URL.Path))
		next.ServeHTTP(w, r)
	})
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
		case PolicyBrowser:
			principal, err := s.authenticateBrowser(r.Context())
			if err != nil {
				s.logger.Printf("flip web: resolve browser principal: %v", err)
				writeError(w, http.StatusInternalServerError, "could not resolve session")
				return
			}
			if principal == nil {
				writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
					"A valid Browser session is required.")
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyBrowserPage:
			principal, err := s.authenticateBrowser(r.Context())
			if err != nil {
				s.logger.Printf("flip web: resolve browser principal: %v", err)
				writeError(w, http.StatusInternalServerError, "could not resolve session")
				return
			}
			if principal == nil {
				redirectToLogin(w, r)
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyVerifiedBrowser:
			principal, ok := s.authorizeVerified(w, r)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyVerifiedBrowserPage:
			principal, err := s.authenticateBrowser(r.Context())
			if err != nil {
				s.logger.Printf("flip web: resolve browser principal: %v", err)
				writeError(w, http.StatusInternalServerError, "could not resolve session")
				return
			}
			if principal == nil {
				redirectToLogin(w, r)
				return
			}
			if !isVerifiedActive(principal) {
				writeErrorCode(w, http.StatusForbidden, "email_verification_required",
					"This capability requires a verified account.")
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyVerifiedUnavailable:
			if _, ok := s.authorizeVerified(w, r); !ok {
				return
			}
			// Deliberately never next.ServeHTTP: see PolicyVerifiedUnavailable's
			// doc comment for why an authorized caller is answered by a
			// precomputed safe-503 responder instead of this pattern's
			// registered mux handler.
			s.dispatchUnavailable(pattern, w, r)
		case PolicyAdmin:
			principal, ok := s.authorizeAdmin(w, r, false)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyAdminPage:
			principal, ok := s.authorizeAdmin(w, r, true)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyVerifiedBrowserDeferred, PolicyPlugin:
			// Verified-Account authorization for the derived-history reads
			// (PolicyVerifiedBrowserDeferred) and any Plugin bearer token
			// (PolicyPlugin) are each owned by a later slice (issue #32/T5
			// and issue #6/step 05 respectively) that ports or writes the
			// handlers those checks would newly expose. Denying
			// unconditionally here, unchanged from issue #28, is what keeps
			// this slice from exposing a handler that still reads/writes
			// through this Server's single configured Config.UserID instead
			// of the caller's own Principal -- see web.go's Config.UserID
			// doc comment.
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
				"Authentication is not available in this build.")
		default:
			// policyUnset: no registered route matched this request at all.
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
				"Authentication is not available in this build.")
		}
	})
}

func (s *Server) authorizeAdmin(w http.ResponseWriter, r *http.Request, page bool) (*journal.User, bool) {
	principal, err := s.authenticateBrowser(r.Context())
	if err != nil {
		s.logger.Printf("flip web: resolve browser principal: %v", err)
		writeError(w, http.StatusInternalServerError, "could not resolve session")
		return nil, false
	}
	if principal == nil {
		if page {
			redirectToLogin(w, r)
		} else {
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
				"A valid Browser session is required.")
		}
		return nil, false
	}
	if !isVerifiedActive(principal) {
		writeErrorCode(w, http.StatusForbidden, "email_verification_required",
			"This capability requires a verified account.")
		return nil, false
	}
	if principal.Role != auth.RoleAdmin {
		writeErrorCode(w, http.StatusForbidden, "administrator_required",
			"This capability requires an administrator account.")
		return nil, false
	}
	return principal, true
}

func redirectToLogin(w http.ResponseWriter, r *http.Request) {
	target := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	location := "/login"
	if safeReturnDestination(target) {
		location += "?return_to=" + url.QueryEscape(target)
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

// safeReturnDestination accepts only a normalized same-origin absolute path
// ("relative" to this deployment origin). Encoded separators are rejected
// before parsing because different proxy/router decoding orders can otherwise
// turn a checked value into a protocol-relative or traversal target later.
func safeReturnDestination(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, "\r\n") {
		return false
	}
	rawPath := raw
	if query := strings.IndexByte(rawPath, '?'); query >= 0 {
		rawPath = rawPath[:query]
	}
	for range 3 {
		if strings.Contains(rawPath, "\\") {
			return false
		}
		lowerPath := strings.ToLower(rawPath)
		if strings.Contains(lowerPath, "%2f") || strings.Contains(lowerPath, "%5c") {
			return false
		}
		decoded, err := url.PathUnescape(rawPath)
		if err != nil {
			return false
		}
		if decoded == rawPath {
			break
		}
		rawPath = decoded
	}
	u, err := url.Parse(raw)
	if err != nil || u.IsAbs() || u.Host != "" || u.Opaque != "" || u.Fragment != "" {
		return false
	}
	if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return false
	}
	clean := path.Clean(u.Path)
	return clean == u.Path || (u.Path != "/" && clean+"/" == u.Path)
}

// authorizeVerified is the shared "live Browser session belonging to a
// verified active Account" gate PolicyVerifiedBrowser and
// PolicyVerifiedUnavailable both require. It writes the refusal itself and
// reports ok=false, so a caller can neither forget to answer nor accidentally
// continue past a denial.
//
// The three outcomes are exactly api.md step 03's: a missing, expired,
// revoked or Account-ineligible session is an indistinguishable 401 (see
// authenticateBrowser, which collapses all of those to a nil Principal); a
// live session whose Account is still pending is 403
// email_verification_required; and a failure to REACH the Account row is a
// generic 500, never a denial that a caller could mistake for a real
// authorization decision.
func (s *Server) authorizeVerified(w http.ResponseWriter, r *http.Request) (*journal.User, bool) {
	principal, err := s.authenticateBrowser(r.Context())
	if err != nil {
		s.logger.Printf("flip web: resolve browser principal: %v", err)
		writeError(w, http.StatusInternalServerError, "could not resolve session")
		return nil, false
	}
	if principal == nil {
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
			"A valid Browser session is required.")
		return nil, false
	}
	if !isVerifiedActive(principal) {
		writeErrorCode(w, http.StatusForbidden, "email_verification_required",
			"This capability requires a verified account.")
		return nil, false
	}
	return principal, true
}

// isVerifiedActive is api.md step 03's "verified active Account" gate: an
// active, email-verified Account, and nothing else -- pending, disabled and
// deactivated all fail it, exactly like PolicyVerifiedBrowser and
// PolicyVerifiedUnavailable both require.
func isVerifiedActive(u *journal.User) bool {
	return u.Status == auth.StatusActive && u.EmailVerified
}

// dispatchUnavailable answers a verified caller's request to one of the
// five target-but-unimplemented routes with the matching safe 503, by
// pattern -- see PolicyVerifiedUnavailable's doc comment. A pattern with no
// dedicated responder still gets a generic safe 503, never a 500 or a
// fallthrough to next().
func (s *Server) dispatchUnavailable(pattern string, w http.ResponseWriter, r *http.Request) {
	switch pattern {
	case "POST /api/recommendations":
		s.recommendationsUnavailable(w, r)
	case "POST /api/decisions":
		s.decisionsUnavailable(w, r)
	case "GET /api/quote/{item_id}":
		s.quoteUnavailable(w, r)
	default:
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", "Not implemented in this build.")
	}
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

// browserSessionCookieName is the Browser session cookie's name (see
// plans/userlogin/contracts/api.md step 03: "__Host-flip_session").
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
