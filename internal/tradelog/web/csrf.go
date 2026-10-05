package web

// csrf.go owns GET /api/auth/csrf and the shared mutation middleware. The
// token endpoint is Public (see policy.go) and must stay safe to
// call from anywhere without ever creating an authenticated session or
// revealing account state (plans/userlogin/contracts/api.md step 03) -- it
// only establishes pre-authentication CSRF state.
//
// gorilla/csrf (plans/userlogin/README.md's pinned choice) is wrapped
// around each cookie-mutation handler, not the whole mux. That is deliberate:
// protected mutation routes must check authentication and current
// eligibility BEFORE CSRF (api.md step 03's ordering rule), and
// gorilla/csrf's middleware validates the token unconditionally for every
// unsafe method it wraps. Wrapping the whole mux would put CSRF outside
// (i.e. before) this package's own auth check for every future protected
// write, backwards from the required order. Composing csrf.Protect per-route,
// innermost of the policy middleware, keeps that order for login, logout, and
// targeted session revocation.
import (
	"bytes"
	"io"
	"net/http"

	"github.com/gorilla/csrf"
)

// csrfCookieName is the "separately named" cookie the acceptance criteria
// require: distinct from the future browser-session cookie
// (browserSessionCookieName), using the same __Host- prefix (Secure,
// Path=/, no Domain -- enforced by the browser, not just by convention).
const csrfCookieName = "__Host-flip_csrf"

// newCSRFMiddleware builds the gorilla/csrf middleware from the process's
// configured key. Constructed once at server startup (NewServer) and
// reused, matching gorilla/csrf's own usage pattern -- it is not free to
// build per request.
func newCSRFMiddleware(key []byte) func(http.Handler) http.Handler {
	return csrf.Protect(key,
		csrf.CookieName(csrfCookieName),
		csrf.Path("/"),
		csrf.Secure(true),
		csrf.HttpOnly(true),
		csrf.SameSite(csrf.SameSiteLaxMode),
		// csrf_invalid is its own 403 code (issue #184) so a client can tell a
		// rejected token -- worth one retry with a fresh one -- from a request
		// that is forbidden outright.
		csrf.ErrorHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeErrorCode(w, http.StatusForbidden, "csrf_invalid", "A valid CSRF token is required.")
		})),
	)
}

// limitBodyBeforeCSRF reads a small, route-specific body before gorilla/csrf
// can parse a form for its token. gorilla/csrf ignores ParseForm errors while
// looking up that token, which would otherwise turn an oversized form into a
// CSRF or handler error instead of this route's 413 contract. Replacing the
// body with the bounded copy leaves the later CSRF and handler parsers with
// their ordinary input while making the limit effective for both known-length
// and chunked requests.
func limitBodyBeforeCSRF(limit int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength > limit {
				writeError(w, http.StatusRequestEntityTooLarge, "Request body exceeds the maximum allowed size.")
				return
			}
			original := r.Body
			defer original.Close()
			body, err := io.ReadAll(http.MaxBytesReader(w, original, limit))
			if err != nil {
				if bodyTooLarge(err) {
					writeError(w, http.StatusRequestEntityTooLarge, "Request body exceeds the maximum allowed size.")
					return
				}
				writeError(w, http.StatusUnprocessableEntity, "Request body is malformed.")
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			next.ServeHTTP(w, r)
		})
	}
}

// csrfUnlessPlugin wraps next with the shared CSRF middleware, except for a
// request policyMiddleware has already resolved to a Plugin bearer Principal
// (pluginAuthFromContext), which carries no cookie or CSRF state at all and
// must not be asked for a token it can never present -- issue #95's
// acceptance criterion that a bearer POST /api/auth/logout "requires no
// CSRF". This composes AFTER the policy switch attaches the Principal (see
// SecureHandler's middleware order), so the branch below is deciding between
// two already-authenticated credential kinds, never skipping authentication
// itself.
func (s *Server) csrfUnlessPlugin(next http.HandlerFunc) http.HandlerFunc {
	protected := wrapHandlerFunc(s.csrf, next)
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := pluginAuthFromContext(r.Context()); ok {
			next(w, r)
			return
		}
		protected(w, r)
	}
}

// csrfTokenResponse is GET /api/auth/csrf's exact documented body.
type csrfTokenResponse struct {
	CSRFToken string `json:"csrf_token"`
}

// @Summary      Issue pre-authentication CSRF state
// @Description  Public. Accepts no query or body. Returns a CSRF token and sets a separately named, secure CSRF cookie. Does not create a browser session or reveal account state.
// @Tags         auth
// @Produce      json
// @Success      200  {object}  csrfTokenResponse
// @Failure      422  {object}  errorBody
// @Router       /api/auth/csrf [get]
func (s *Server) handleCSRFToken(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "GET /api/auth/csrf accepts no query parameters")
		return
	}
	if r.ContentLength > 0 {
		writeError(w, http.StatusUnprocessableEntity, "GET /api/auth/csrf accepts no request body")
		return
	}
	writeJSON(w, http.StatusOK, csrfTokenResponse{CSRFToken: csrf.Token(r)})
}
