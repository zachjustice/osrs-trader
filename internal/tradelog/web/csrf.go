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
		csrf.ErrorHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeErrorCode(w, http.StatusForbidden, "forbidden", "A valid CSRF token is required.")
		})),
	)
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
