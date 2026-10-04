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
// PolicyPlugin authenticates a live bearer credential and checks its required
// scope on every request; only PolicyVerifiedBrowserDeferred remains denied
// until its owning slice lands.
import (
	"errors"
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

	// PolicyPlugin requires a bearer access token whose canonical scope
	// includes the route's own required scope (issue #93, s.pluginScopes).
	// authorizePlugin hashes the presented token and reloads its access row,
	// Plugin session, Linked device, and Account from CURRENT journal state
	// on every request (journal.PluginCredentials.Authenticate) -- nothing
	// about eligibility survives from the moment the token was minted, so a
	// revocation or Account status change between two requests takes effect
	// on the very next one. A malformed, unknown, expired, or revoked
	// credential is 401; a valid one whose scope does not cover the route is
	// 403. A caller that clears both reaches the pattern's registered
	// handler with a Plugin Principal attached to the request context
	// (withPluginAuth) -- never Config.UserID, exactly like
	// PolicyVerifiedBrowser's Browser Principal.
	PolicyPlugin

	// PolicyBrowserOrPlugin is GET /api/me's policy (api.md: "Browser; later
	// Plugin"): a live Browser session OR a bearer access token, whichever
	// credential the request presents -- checkCredentialConflict already
	// refuses a request presenting both before this switch runs, so exactly
	// one of the two branches below ever applies. It requires no particular
	// Plugin scope: identity is not a capability, so any live Plugin session
	// may look up its own. The handler tells the two apart through
	// pluginAuthFromContext and answers auth_kind accordingly.
	PolicyBrowserOrPlugin

	// PolicyBrowserOrPluginScope is issue #141's GET /api/preferences policy
	// (and issue #158's POST /api/recommendations, which adds CSRF on the
	// Browser branch only, through csrfUnlessPlugin):
	// a verified, active Browser session OR a Plugin bearer token whose
	// canonical scope includes the route's own required scope
	// (s.pluginScopes, recorded by registerBrowserOrPluginScope). It is
	// neither PolicyBrowserOrPlugin, which admits a Plugin of any scope, nor
	// PolicyPlugin, which has no Browser alternative; widening either would
	// loosen a route that relies on it. As there, checkCredentialConflict has
	// already refused a request presenting both credentials, and a request
	// carrying any Authorization header takes the bearer branch -- a
	// malformed one is a 401, never a fall-through to the cookie. The Browser
	// branch is authorizeVerified (a pending Account is 403), the Plugin
	// branch authorizePlugin (current-state reload; 401 or 403
	// insufficient_scope), and both attach the Account Principal the handler
	// scopes to.
	PolicyBrowserOrPluginScope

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
	// both to Plugin bearer credentials only (no Browser alternative), so a
	// Browser session -- verified or not -- is never the right check for
	// them regardless of whether a Plugin bearer verifier exists.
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
	case PolicyBrowserOrPlugin:
		return "BrowserOrPlugin"
	case PolicyBrowserOrPluginScope:
		return "BrowserOrPluginScope"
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

// register and registerPluginScope are the ONLY paths by which a pattern
// reaches s.mux. register panics on an unset policy rather than defaulting to
// Public or Browser: a silent default here is exactly the "one flag away from
// being lifted" mistake the old ErrAuthenticationRequired refusal existed to
// avoid (see git history of startup.go), just moved from a doc comment into
// code a test cannot skip.
func (s *Server) register(pattern string, policy RoutePolicy, handler http.HandlerFunc) {
	if policy == policyUnset {
		panic(fmt.Sprintf("web: route %q registered without an explicit RoutePolicy", pattern))
	}
	if policy == PolicyPlugin {
		panic(fmt.Sprintf("web: Plugin route %q must use registerPluginScope", pattern))
	}
	if policy == PolicyBrowserOrPluginScope {
		panic(fmt.Sprintf("web: Browser-or-Plugin-scope route %q must use registerBrowserOrPluginScope", pattern))
	}
	s.registerPolicy(pattern, policy, handler)
}

func (s *Server) registerPolicy(pattern string, policy RoutePolicy, handler http.HandlerFunc) {
	if s.policies == nil {
		s.policies = map[string]RoutePolicy{}
	}
	s.policies[pattern] = policy
	s.mux.HandleFunc(pattern, handler)
}

// registerPluginScope registers pattern under PolicyPlugin AND records the
// one canonical scope (journal.PluginScope*) a bearer request must carry to
// reach it -- authorizePlugin's 403 check reads s.pluginScopes[pattern], so
// a route registered this way can never be reached by register()'s own
// scope-less path and vice versa.
func (s *Server) registerPluginScope(pattern string, scope string, handler http.HandlerFunc) {
	if !validPluginRouteScope(scope) {
		panic(fmt.Sprintf("web: Plugin route %q registered with invalid scope %q", pattern, scope))
	}
	if s.pluginScopes == nil {
		s.pluginScopes = map[string]string{}
	}
	s.pluginScopes[pattern] = scope
	s.registerPolicy(pattern, PolicyPlugin, handler)
}

// registerBrowserOrPluginScope registers pattern under
// PolicyBrowserOrPluginScope AND records the one canonical scope a bearer
// request must carry, exactly like registerPluginScope. A Browser caller is
// unaffected by the scope.
func (s *Server) registerBrowserOrPluginScope(pattern string, scope string, handler http.HandlerFunc) {
	if !validPluginRouteScope(scope) {
		panic(fmt.Sprintf("web: Browser-or-Plugin route %q registered with invalid scope %q", pattern, scope))
	}
	if s.pluginScopes == nil {
		s.pluginScopes = map[string]string{}
	}
	s.pluginScopes[pattern] = scope
	s.registerPolicy(pattern, PolicyBrowserOrPluginScope, handler)
}

// validPluginRouteScope accepts exactly one of the fixed capabilities. An
// empty scope belongs only to PolicyBrowserOrPlugin's identity endpoint; a
// PolicyPlugin route must always name one capability it needs.
func validPluginRouteScope(scope string) bool {
	switch scope {
	case journal.PluginScopeRecommendationsRead,
		journal.PluginScopeTradesRead,
		journal.PluginScopeOffersWrite,
		journal.PluginScopeDecisionsWrite:
		return true
	default:
		return false
	}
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
		s.canonicalOriginMiddleware(s.credentialConflictMiddleware(s.sessionLoadMiddleware(s.policyMiddleware(s.Handler())))),
	)
}

// credentialConflictMiddleware rejects a request presenting both credential
// types before sessionLoadMiddleware reads the Browser cookie or touches its
// store. The token endpoint keeps its OAuth error schema even at this outer
// boundary, exactly as it does for canonical-origin failures.
func (s *Server) credentialConflictMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status, code, detail := checkCredentialConflict(r); status != 0 {
			applySecurityResponseHeaders(w, true)
			if s.writeTokenMiddlewareError(w, r,
				"This endpoint accepts no browser cookie or Authorization header.") {
				return
			}
			writeErrorCode(w, status, code, detail)
			return
		}
		next.ServeHTTP(w, r)
	})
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
			principal, ok := s.authorizeBrowser(w, r, denyWithJSON)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyBrowserPage:
			principal, ok := s.authorizeBrowser(w, r, denyWithLoginRedirect)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyVerifiedBrowser:
			principal, ok := s.authorizeVerified(w, r, denyWithJSON)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyVerifiedBrowserPage:
			principal, ok := s.authorizeVerified(w, r, denyWithLoginRedirect)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyVerifiedUnavailable:
			if _, ok := s.authorizeVerified(w, r, denyWithJSON); !ok {
				return
			}
			// Deliberately never next.ServeHTTP: see PolicyVerifiedUnavailable's
			// doc comment for why an authorized caller is answered by a
			// precomputed safe-503 responder instead of this pattern's
			// registered mux handler.
			s.dispatchUnavailable(pattern, w, r)
		case PolicyAdmin:
			principal, ok := s.authorizeAdmin(w, r, denyWithJSON)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyAdminPage:
			principal, ok := s.authorizeAdmin(w, r, denyWithLoginRedirect)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyPlugin:
			requiredScope, valid := s.pluginScopes[pattern]
			if !valid || !validPluginRouteScope(requiredScope) {
				s.logger.Printf("flip web: Plugin route %q has no valid required scope", pattern)
				writeError(w, http.StatusInternalServerError, "Plugin route is not configured securely")
				return
			}
			principal, info, ok := s.authorizePlugin(w, r, requiredScope)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(withPluginAuth(r.Context(), principal, info)))
		case PolicyBrowserOrPlugin:
			if _, present, _ := authorizationHeader(r); present {
				principal, info, ok := s.authorizePlugin(w, r, "")
				if !ok {
					return
				}
				next.ServeHTTP(w, r.WithContext(withPluginAuth(r.Context(), principal, info)))
				return
			}
			principal, ok := s.authorizeBrowser(w, r, denyWithJSON)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyBrowserOrPluginScope:
			requiredScope, valid := s.pluginScopes[pattern]
			if !valid || !validPluginRouteScope(requiredScope) {
				s.logger.Printf("flip web: Browser-or-Plugin route %q has no valid required scope", pattern)
				writeError(w, http.StatusInternalServerError, "Plugin route is not configured securely")
				return
			}
			if _, present, _ := authorizationHeader(r); present {
				principal, info, ok := s.authorizePlugin(w, r, requiredScope)
				if !ok {
					return
				}
				next.ServeHTTP(w, r.WithContext(withPluginAuth(r.Context(), principal, info)))
				return
			}
			principal, ok := s.authorizeVerified(w, r, denyWithJSON)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
		case PolicyVerifiedBrowserDeferred:
			// Verified-Account authorization for the derived-history reads is
			// owned by a later slice (issue #32/T5) that ports the handlers
			// this check would newly expose. Denying unconditionally here,
			// unchanged from issue #28, is what keeps this slice from
			// exposing a handler that still reads/writes through this
			// Server's single configured Config.UserID instead of the
			// caller's own Principal -- see web.go's Config.UserID doc
			// comment.
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
				"Authentication is not available in this build.")
		default:
			// policyUnset: no registered route matched this request at all.
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
				"Authentication is not available in this build.")
		}
	})
}

// authenticationDenial names how a route answers only the unauthenticated
// case. Authorization failures for an authenticated Principal remain JSON
// 403 responses for both APIs and pages, which prevents redirect loops.
type authenticationDenial int

const (
	denyWithJSON authenticationDenial = iota
	denyWithLoginRedirect
)

func (s *Server) authorizeBrowser(w http.ResponseWriter, r *http.Request, denial authenticationDenial) (*journal.User, bool) {
	principal, err := s.authenticateBrowser(r.Context())
	if err != nil {
		s.logger.Printf("flip web: resolve browser principal: %v", err)
		writeError(w, http.StatusInternalServerError, "could not resolve session")
		return nil, false
	}
	if principal == nil {
		if denial == denyWithLoginRedirect {
			redirectToLogin(w, r)
		} else {
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
				"A valid Browser session is required.")
		}
		return nil, false
	}
	return principal, true
}

// authorizeVerified is the shared "live Browser session belonging to a
// verified active Account" gate. The denial mode changes only a missing
// session's response; authenticated-but-ineligible callers always receive a
// JSON 403 that a page cannot turn into a login loop.
func (s *Server) authorizeVerified(w http.ResponseWriter, r *http.Request, denial authenticationDenial) (*journal.User, bool) {
	principal, ok := s.authorizeBrowser(w, r, denial)
	if !ok {
		return nil, false
	}
	if !isVerifiedActive(principal) {
		writeErrorCode(w, http.StatusForbidden, "email_verification_required",
			"This capability requires a verified account.")
		return nil, false
	}
	return principal, true
}

func (s *Server) authorizeAdmin(w http.ResponseWriter, r *http.Request, denial authenticationDenial) (*journal.User, bool) {
	principal, ok := s.authorizeVerified(w, r, denial)
	if !ok {
		return nil, false
	}
	if principal.Role != auth.RoleAdmin {
		writeErrorCode(w, http.StatusForbidden, "administrator_required",
			"This capability requires an administrator account.")
		return nil, false
	}
	return principal, true
}

// pluginBearerPrefix is the one scheme this build accepts on Authorization
// for a Plugin request. RFC 6750 §2.1 names the header value's shape:
// "Bearer" SP b64token.
const pluginBearerPrefix = "Bearer "

// authorizePlugin is PolicyPlugin's (and PolicyBrowserOrPlugin's Plugin
// branch's) real check: it extracts the presented bearer token, hashes and
// reloads it against CURRENT journal state
// (journal.PluginCredentials.Authenticate -- see that method's doc comment
// for exactly what it rechecks), and -- only once a Principal would be
// constructed -- compares its canonical scope against requiredScope. An
// empty requiredScope (GET /api/me) means "any live Plugin session", not
// "no scope required" -- there is nothing further to check once
// Authenticate itself has succeeded.
//
// Every refusal before a Principal exists is 401 authentication_required,
// collapsing a missing header, a malformed scheme, and every outcome
// journal.ErrInvalidPluginAccessToken already collapses (malformed, unknown,
// expired, revoked) into one response, matching the acceptance criterion
// that those are indistinguishable from outside this package. A valid
// credential whose scope does not cover the route is the one case that
// reaches its own answer, 403 insufficient_scope.
func (s *Server) authorizePlugin(w http.ResponseWriter, r *http.Request, requiredScope string) (*journal.User, pluginAuthInfo, bool) {
	header, _, single := authorizationHeader(r)
	if !single || !strings.HasPrefix(header, pluginBearerPrefix) {
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
			"A valid Plugin bearer token is required.")
		return nil, pluginAuthInfo{}, false
	}
	presented := strings.TrimPrefix(header, pluginBearerPrefix)

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for plugin bearer authentication: %v", err)
		writeError(w, http.StatusInternalServerError, "could not resolve bearer credential")
		return nil, pluginAuthInfo{}, false
	}
	resolved, err := j.PluginCredentials().Authenticate(r.Context(), presented, nowMS())
	if err != nil {
		if errors.Is(err, journal.ErrInvalidPluginAccessToken) {
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
				"A valid Plugin bearer token is required.")
			return nil, pluginAuthInfo{}, false
		}
		s.logger.Printf("flip web: authenticate plugin bearer token: %v", err)
		writeError(w, http.StatusInternalServerError, "could not resolve bearer credential")
		return nil, pluginAuthInfo{}, false
	}
	if requiredScope != "" && !journal.HasPluginScope(resolved.Scope, requiredScope) {
		writeErrorCode(w, http.StatusForbidden, "insufficient_scope",
			"This credential does not carry the scope this capability requires.")
		return nil, pluginAuthInfo{}, false
	}
	// Best-effort and bounded (journal.PluginCredentials.TouchLastSeen
	// throttles the actual write): a failure here must not turn an
	// otherwise-successful authenticated request into a 500, exactly like
	// handleMe's benign handling of a raced Browser session refresh.
	if err := j.PluginCredentials().TouchLastSeen(r.Context(), resolved.User.UserID, resolved.SessionID, resolved.DeviceID, nowMS()); err != nil {
		s.logger.Printf("flip web: touch plugin last seen: %v", err)
	}
	user := resolved.User
	return &user, pluginAuthInfo{DeviceID: resolved.DeviceID, SessionID: resolved.SessionID, Scope: resolved.Scope}, true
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
	u, err := url.Parse(raw)
	if err != nil || u.IsAbs() || u.Host != "" || u.Opaque != "" || u.Fragment != "" {
		return false
	}
	rawPath := raw
	if query := strings.IndexByte(rawPath, '?'); query >= 0 {
		rawPath = rawPath[:query]
	}
	const maxDecodePasses = 16
	stable := false
	for range maxDecodePasses {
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
			stable = true
			break
		}
		rawPath = decoded
	}
	if !stable {
		return false
	}
	if !strings.HasPrefix(rawPath, "/") || strings.HasPrefix(rawPath, "//") {
		return false
	}
	clean := path.Clean(rawPath)
	return clean == rawPath || (rawPath != "/" && clean+"/" == rawPath)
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
	if _, authorizationPresent, _ := authorizationHeader(r); hasCookie && authorizationPresent {
		return http.StatusBadRequest, "ambiguous_credentials",
			"Request must not present both a browser session cookie and a bearer token."
	}
	return 0, "", ""
}

// authorizationHeader reads every Authorization field value. A caller may
// distinguish an absent header from a malformed repeated header: Browser-or-
// Plugin routes must select bearer authentication whenever any Authorization
// field is present, while bearer authentication itself accepts exactly one.
// Header.Get is intentionally not used here because it silently selects only
// the first value and would let a second credential evade either check.
func authorizationHeader(r *http.Request) (header string, present, single bool) {
	values := r.Header.Values("Authorization")
	if len(values) == 0 {
		return "", false, false
	}
	if len(values) != 1 {
		return "", true, false
	}
	return values[0], true, true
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
