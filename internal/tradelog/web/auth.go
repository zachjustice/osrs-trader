package web

// auth.go is issue #29 (T2)'s Browser login/logout/identity surface: the
// three step-03 endpoints POST /api/auth/login, GET /api/me and
// POST /api/auth/logout (GET /api/auth/csrf already exists, see csrf.go),
// plus the Principal-resolution helper policy.go's PolicyBrowser and
// PolicyVerifiedUnavailable cases call on every request.
import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

type sessionLoadedContextKey struct{}

// sessionLoadMiddleware loads the presented Browser session (if any) into
// the request context before the policy check runs, so
// authenticateBrowser -- called both by policy.go's switch and by the
// handlers below -- reads it from ctx rather than re-parsing the cookie
// itself. It never writes anything: SCS's Load only decodes an existing
// store row into request-scoped memory. A missing, malformed, expired,
// revoked, or otherwise unmatched token all collapse to the SAME outcome
// here (an empty, brand-new session), by SCS's own Load contract -- which
// is exactly right, because every one of those cases must be
// indistinguishable to a caller (issue #29 acceptance criteria: "Missing, malformed, expired,
// revoked, or Account-ineligible session cookies return 401").
func (s *Server) sessionLoadMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := ""
		if c, err := r.Cookie(browserSessionCookieName); err == nil {
			token = c.Value
		}
		ctx, err := s.sessions.Load(r.Context(), token)
		if err != nil {
			s.logger.Printf("flip web: load session: %v", err)
			writeError(w, http.StatusInternalServerError, "could not load session")
			return
		}
		ctx = context.WithValue(ctx, sessionLoadedContextKey{}, true)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func sessionLoaded(ctx context.Context) bool {
	loaded, _ := ctx.Value(sessionLoadedContextKey{}).(bool)
	return loaded
}

// authenticateBrowser resolves ctx's loaded session (see
// sessionLoadMiddleware) to its CURRENT Account row, reloaded from the
// journal on every call rather than trusted from session-cached claims
// (issue #29 acceptance criteria: "Authentication middleware reloads the current Account
// status, role, and verification state on every request"). It returns
// (nil, nil) -- not an error -- for every case that must answer 401
// indistinguishably: no session, a session with no attached owner (a
// pre-auth CSRF/login session), an owner the journal no longer has, or an
// owner whose status is disabled/deactivated (issue #29 acceptance criteria: "Account-ineligible
// session cookies return 401"). A PENDING account is eligible here; the
// distinct pending-vs-verified gate is isVerifiedActive, checked separately
// by callers that need it.
func (s *Server) authenticateBrowser(ctx context.Context) (*journal.User, error) {
	userID := s.sessions.GetString(ctx, sessionValueUserID)
	if userID == "" {
		return nil, nil
	}
	j, err := s.rawJournalCtx(ctx)
	if err != nil {
		return nil, err
	}
	u, err := j.Accounts().LookupUser(auth.UserID(userID))
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, nil
	}
	if u.Status == auth.StatusDisabled || u.Status == auth.StatusDeactivated {
		return nil, nil
	}
	return u, nil
}

// principalContextKey is unexported and unique to this package, so no other
// package's context.WithValue call can collide with or read it.
type principalContextKey struct{}

// withPrincipal attaches the Principal policy.go's PolicyBrowser case
// already resolved, so handleMe/handleLogout don't repeat the same journal
// lookup authenticateBrowser just made.
func withPrincipal(ctx context.Context, u *journal.User) context.Context {
	return context.WithValue(ctx, principalContextKey{}, u)
}

func principalFromContext(ctx context.Context) *journal.User {
	u, _ := ctx.Value(principalContextKey{}).(*journal.User)
	return u
}

// pluginAuthContextKey is unexported and unique to this package, exactly
// like principalContextKey. It carries the Plugin-specific facts a Browser
// request has none of -- which Linked device and Plugin session authorized
// this request, and the scope its session was granted -- alongside the
// Account withPrincipal already attaches, so a handler that needs a
// user_id/role only ever reads principalFromContext regardless of which
// credential kind authorized the request.
type pluginAuthContextKey struct{}

// pluginAuthInfo is issue #93's Plugin Principal, minus the Account itself
// (withPrincipal already carries that): the Linked device, the Plugin
// session, and the canonical scope that session was granted. It carries no
// digest or family internals -- nothing here is a secret.
type pluginAuthInfo struct {
	DeviceID  string
	SessionID string
	Scope     string
}

// withPluginAuth attaches BOTH the Account Principal and the Plugin-specific
// facts authorizePlugin resolved, so journalForPrincipal (which only ever
// reads principalFromContext) scopes exactly like it does for a Browser
// caller, while a handler that cares which kind of credential this is (only
// handleMe does, today) can also read pluginAuthFromContext.
func withPluginAuth(ctx context.Context, u *journal.User, info pluginAuthInfo) context.Context {
	ctx = withPrincipal(ctx, u)
	return context.WithValue(ctx, pluginAuthContextKey{}, info)
}

func pluginAuthFromContext(ctx context.Context) (pluginAuthInfo, bool) {
	info, ok := ctx.Value(pluginAuthContextKey{}).(pluginAuthInfo)
	return info, ok
}

// commitSession persists ctx's current session data and writes the resulting
// Set-Cookie. scs.SessionManager.Commit always encodes the values and calls
// the store, including for sessions loaded with an idle timeout, so every
// handler that changes session state (login, logout) or wants to extend the
// idle window on a successful read (handleMe) calls this exactly once before
// writing its own response body.
func (s *Server) commitSession(ctx context.Context, w http.ResponseWriter) error {
	token, expiry, err := s.sessions.Commit(ctx)
	if err != nil {
		return err
	}
	s.sessions.WriteSessionCookie(ctx, w, token, expiry)
	return nil
}

// -- wire types ---------------------------------------------------------

// userJSON is api.md's shared User type.
type userJSON struct {
	UserID        string `json:"user_id"`
	Email         string `json:"email"`
	DisplayName   string `json:"display_name"`
	EmailVerified bool   `json:"email_verified"`
	Status        string `json:"status"`
	Role          string `json:"role"`
}

func toUserJSON(u journal.User) userJSON {
	return userJSON{
		UserID:        string(u.UserID),
		Email:         u.Email,
		DisplayName:   u.DisplayName,
		EmailVerified: u.EmailVerified,
		Status:        string(u.Status),
		Role:          string(u.Role),
	}
}

// -- POST /api/auth/login -----------------------------------------------

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type loginResponse struct {
	User userJSON `json:"user"`
}

// maxLoginBodyBytes is independent of and much smaller than maxRequestBody:
// a login body is two short strings, so a generous-but-small cap keeps an
// oversized body from reaching decode/credential work at all.
const maxLoginBodyBytes = 4 << 10

// @Summary      Log in with email and password
// @Description  Public, requires X-CSRF-Token. No query parameters. Accepts pending Accounts; disabled/deactivated/unknown/wrong-password all answer the same generic 401.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Param        body  body      loginRequest  true  "email and password"
// @Success      200   {object}  loginResponse
// @Failure      400   {object}  errorBody
// @Failure      401   {object}  errorBody
// @Failure      403   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Router       /api/auth/login [post]
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/auth/login accepts no query parameters")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBodyBytes)
	var req loginRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		status, detail := decodeErrorResponse(err, `Body must be {"email":string,"password":string}.`)
		writeError(w, status, detail)
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusUnprocessableEntity, "Body must contain exactly one JSON object.")
		return
	}

	clientAddr, ok := s.security.resolveClientAddr(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !ok {
		writeErrorCode(w, http.StatusBadRequest, "invalid_forwarding", "Request forwarding information is malformed.")
		return
	}
	now := time.Now()
	if res := s.limits.loginIP.Take(clientAddr.String(), now); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	normalized, emailErr := auth.NormalizeEmail(req.Email)
	if emailErr != nil || req.Password == "" {
		writeError(w, http.StatusUnprocessableEntity, "email and password are required")
		return
	}

	emailKey := hashedEmailKey(s.limits.emailHashKey, normalized.Key)
	if res := s.limits.loginEmail.Take(emailKey, now); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	j, err := s.rawJournalCtx(r.Context())
	if err != nil {
		s.logger.Printf("flip web: open journal for login: %v", err)
		writeError(w, http.StatusInternalServerError, "could not process login")
		return
	}
	cred, err := j.Accounts().LookupCredentialByEmail(normalized.Key)
	if err != nil {
		s.logger.Printf("flip web: lookup credential: %v", err)
		writeError(w, http.StatusInternalServerError, "could not process login")
		return
	}

	var hashPtr *auth.EncodedHash
	if cred != nil && cred.Hash != "" {
		hashPtr = &cred.Hash
	}
	// VerifyPassword runs its full fixed work schedule even when hashPtr is
	// nil (an absent Account or one with no credential row yet), so a
	// caller cannot distinguish "no such Account" from "wrong password" by
	// timing or by any other observable here.
	_, verifyErr := auth.VerifyPassword([]byte(req.Password), hashPtr)
	if verifyErr != nil {
		if errors.Is(verifyErr, auth.ErrPasswordHashBusy) {
			writeRetryAfter(w, time.Second)
			return
		}
		writeErrorCode(w, http.StatusUnauthorized, "invalid_credentials", "Incorrect email or password.")
		return
	}
	// cred is non-nil here: VerifyPassword only succeeds against a real
	// stored hash, which requires a Credential to have supplied one.
	switch cred.User.Status {
	case auth.StatusDisabled, auth.StatusDeactivated:
		// Same generic failure as a wrong password -- Account status must
		// never be observable to an unauthenticated caller.
		writeErrorCode(w, http.StatusUnauthorized, "invalid_credentials", "Incorrect email or password.")
		return
	}

	ctx := r.Context()
	nowMs := nowMS()

	// Checked BEFORE touching the session at all, and deliberately not
	// folded into the rotate/commit sequence below: RenewToken (next)
	// unconditionally revokes whatever session the request's cookie
	// already named, which may belong to a completely different Account
	// (a shared browser still signed in as someone else). A login that is
	// about to be refused for capacity must not destroy a session it had
	// no reason to touch. journal.Sessions.Commit still re-checks this
	// atomically before attaching an owner (see its doc comment) -- this
	// is a cheap early refusal, not a replacement for that guard. j is the
	// same journal handle already opened above for the credential lookup.
	if hasCapacity, err := j.Sessions().HasCapacity(ctx, cred.User.UserID, nowMs); err != nil {
		s.logger.Printf("flip web: check session capacity: %v", err)
		writeError(w, http.StatusInternalServerError, "could not process login")
		return
	} else if !hasCapacity {
		writeErrorCode(w, http.StatusForbidden, "session_limit_reached",
			"This account already has the maximum number of active sessions. Sign out of another session and try again.")
		return
	}

	if err := s.sessions.RenewToken(ctx); err != nil {
		s.logger.Printf("flip web: renew session token: %v", err)
		writeError(w, http.StatusInternalServerError, "could not create session")
		return
	}
	_ = s.sessions.Clear(ctx)
	s.sessions.Put(ctx, sessionValueUserID, string(cred.User.UserID))
	s.sessions.Put(ctx, sessionValueAuthenticatedAtMs, nowMs)

	if err := s.commitSession(ctx, w); err != nil {
		if errors.Is(err, journal.ErrSessionLimitReached) {
			// The narrow residual race HasCapacity's doc comment
			// describes: another login for this SAME Account won
			// concurrently, between the check above and this commit. Rare
			// enough, and the capacity check above already declined the
			// common case before rotating anything away.
			writeErrorCode(w, http.StatusForbidden, "session_limit_reached",
				"This account already has the maximum number of active sessions. Sign out of another session and try again.")
			return
		}
		s.logger.Printf("flip web: commit session: %v", err)
		writeError(w, http.StatusInternalServerError, "could not create session")
		return
	}
	writeJSON(w, http.StatusOK, loginResponse{User: toUserJSON(cred.User)})
}

// writeRetryAfter answers a rate-limited request with 429, code
// "rate_limited", and a whole-second Retry-After header rounded up so a
// client never retries before the bucket has actually refilled.
func writeRetryAfter(w http.ResponseWriter, d time.Duration) {
	seconds := int((d + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeErrorCode(w, http.StatusTooManyRequests, "rate_limited", "Too many attempts. Try again later.")
}

// -- GET /api/me ----------------------------------------------------------

type meResponse struct {
	User     userJSON `json:"user"`
	AuthKind string   `json:"auth_kind"`
	DeviceID *string  `json:"device_id"`
}

// @Summary      Inspect the current authenticated identity
// @Description  Browser (pending Accounts included) or Plugin bearer, any scope. No query or body.
// @Tags         auth
// @Produce      json
// @Security     BrowserSession
// @Security     PluginBearer
// @Success      200  {object}  meResponse
// @Failure      401  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Router       /api/me [get]
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "GET /api/me accepts no query parameters")
		return
	}
	if r.ContentLength > 0 {
		writeError(w, http.StatusUnprocessableEntity, "GET /api/me accepts no request body")
		return
	}
	u := principalFromContext(r.Context())
	if u == nil {
		// Unreachable through SecureHandler (PolicyBrowserOrPlugin already
		// denied), but s.Handler() has no policy layer -- answer the same
		// 401 rather than panic on a nil Principal.
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session or Plugin bearer token is required.")
		return
	}
	// A Plugin bearer request carries no Browser session to refresh or
	// report device_id for -- see pluginAuthInfo's doc comment. Everything
	// below this branch is unreachable for one, since it only ever runs
	// through withPrincipal (never withPluginAuth) when no bearer credential
	// was presented.
	if info, ok := pluginAuthFromContext(r.Context()); ok {
		writeJSON(w, http.StatusOK, meResponse{User: toUserJSON(*u), AuthKind: "plugin", DeviceID: &info.DeviceID})
		return
	}
	if err := s.commitSession(r.Context(), w); err != nil {
		// A refresh failure (including a concurrent revocation losing this
		// race, journal.ErrSessionRevoked) does not invalidate a request
		// already authorized by the session state loaded at the top of
		// this request -- see journal.Sessions.Commit's doc comment on that
		// exact race. The NEXT request re-authenticates from scratch and
		// will correctly see the revocation.
		s.logger.Printf("flip web: refresh session: %v", err)
	}
	writeJSON(w, http.StatusOK, meResponse{User: toUserJSON(*u), AuthKind: "browser", DeviceID: nil})
}

// -- POST /api/auth/logout -------------------------------------------------

// @Summary      Log out the current Browser session, or revoke the current Plugin session
// @Description  Browser (requires X-CSRF-Token) or Plugin bearer (no CSRF). No query or body. A Browser caller's durable session and cookie are revoked atomically; a Plugin caller's current session and its access credentials are revoked atomically, leaving its Linked device untouched.
// @Tags         auth
// @Security     BrowserSession
// @Security     PluginBearer
// @Success      204  "no content"
// @Failure      401  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody
// @Router       /api/auth/logout [post]
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/auth/logout accepts no query parameters")
		return
	}
	if r.ContentLength > 0 {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/auth/logout accepts no request body")
		return
	}
	u := principalFromContext(r.Context())
	if u == nil {
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session or Plugin bearer token is required.")
		return
	}

	if res := s.limits.accountMuts.Take(string(u.UserID), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	ctx := r.Context()

	// A Plugin bearer request carries no Browser session to destroy -- see
	// pluginAuthInfo's doc comment. It ends its OWN Plugin session (and,
	// through journal.PluginCredentials.Revoke, that session's refresh
	// family) atomically, and leaves the Linked device -- and every other
	// session, Browser or Plugin -- untouched.
	if info, ok := pluginAuthFromContext(ctx); ok {
		j, err := s.rawJournalCtx(r.Context())
		if err != nil {
			s.logger.Printf("flip web: open journal for plugin logout: %v", err)
			writeError(w, http.StatusInternalServerError, "could not log out")
			return
		}
		if err := j.PluginCredentials().Revoke(ctx, journal.RevokePluginSession{
			UserID: u.UserID, SessionID: info.SessionID, NowMs: nowMS(),
		}); err != nil {
			s.logger.Printf("flip web: revoke plugin session: %v", err)
			writeError(w, http.StatusInternalServerError, "could not log out")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Destroy revokes durable metadata/library state (through this
	// package's Store.DeleteCtx, which tombstones -- see sessions.go)
	// BEFORE the cookie is expired below, matching issue #29 acceptance criteria:
	// "Logout atomically revokes durable metadata and library state before
	// expiring the cookie."
	if err := s.sessions.Destroy(ctx); err != nil {
		s.logger.Printf("flip web: revoke session: %v", err)
		writeError(w, http.StatusInternalServerError, "could not log out")
		return
	}
	s.sessions.WriteSessionCookie(ctx, w, "", time.Time{})
	w.WriteHeader(http.StatusNoContent)
}

// handleUnavailable builds a fixed http.HandlerFunc that always answers 503
// with detail, for the target-but-unimplemented routes' safe responders
// (see policy.go's PolicyVerifiedUnavailable and web.go's
// recommendationsUnavailable/decisionsUnavailable/quoteUnavailable). It
// takes no Server receiver and touches no request state, so it is safe to
// build once at construction and reuse for every request.
func handleUnavailable(detail string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", detail)
	}
}
