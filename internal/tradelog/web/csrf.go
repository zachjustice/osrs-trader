package web

// csrf.go owns GET /api/auth/csrf and the shared mutation middleware. The
// token endpoint is Public (see policy.go) and must stay safe to call from
// anywhere without ever creating an authenticated session or revealing
// account state -- it only establishes pre-authentication CSRF state.
//
// Check mutations inside the route policy so authentication and eligibility
// still precede CSRF validation.
import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/securecookie"
)

const (
	csrfCookieName = "__Host-flip_csrf"
	csrfFormField  = "gorilla.csrf.Token" // Existing authorization form contract.
	csrfSize       = 32
	csrfLifetime   = 12 * time.Hour
)

type csrfProtection struct {
	origins *http.CrossOriginProtection
	cookies *securecookie.SecureCookie
}

func newCSRFProtection(key []byte) csrfProtection {
	return csrfProtection{
		origins: http.NewCrossOriginProtection(),
		cookies: securecookie.New(key, nil).SetSerializer(securecookie.JSONEncoder{}).MaxAge(int(csrfLifetime.Seconds())),
	}
}

func (c csrfProtection) secret(r *http.Request) []byte {
	cookie, err := r.Cookie(csrfCookieName)
	var secret []byte
	if err != nil || c.cookies.Decode(csrfCookieName, cookie.Value, &secret) != nil || len(secret) != csrfSize {
		return nil
	}
	return secret
}

// CrossOriginProtection allows clients that omit both browser headers and
// compares hosts without schemes on its Origin fallback. Require evidence of
// HTTPS even when a reverse proxy terminates TLS.
func (c csrfProtection) sameOrigin(r *http.Request) bool {
	if c.origins.Check(r) != nil {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		return strings.EqualFold(origin, "https://"+r.Host)
	}
	ref, err := url.Parse(r.Referer())
	return err == nil && ref.Scheme == "https" && strings.EqualFold(ref.Host, r.Host)
}

func (c csrfProtection) validToken(r *http.Request) bool {
	secret := c.secret(r)
	if secret == nil {
		return false
	}
	token := r.Header.Get("X-CSRF-Token")
	if token == "" && r.Method == http.MethodPost {
		token = r.PostFormValue(csrfFormField)
	}
	if len(token) != base64.StdEncoding.EncodedLen(2*csrfSize) {
		return false
	}
	pair, err := base64.StdEncoding.DecodeString(token)
	if err != nil || len(pair) != 2*csrfSize {
		return false
	}
	subtle.XORBytes(pair[:csrfSize], pair[:csrfSize], pair[csrfSize:])
	return subtle.ConstantTimeCompare(pair[:csrfSize], secret) == 1
}

func (s *Server) csrf(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.csrfProtection.sameOrigin(r) || !s.csrfProtection.validToken(r) {
			writeErrorCode(w, http.StatusForbidden, "csrf_invalid", "A valid CSRF token is required.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// limitBodyBeforeCSRF enforces the route's 413 contract before PostFormValue
// can consume a chunked body and discard the parse error.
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
// must not be asked for a token it can never present, so a bearer POST
// /api/auth/logout needs no CSRF token. This composes AFTER the policy
// switch attaches the Principal (see SecureHandler's middleware order), so
// the branch below is deciding between two already-authenticated credential
// kinds, never skipping authentication itself.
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
	secret := s.csrfProtection.secret(r)
	if secret == nil {
		secret = make([]byte, csrfSize)
		rand.Read(secret)
		value, err := s.csrfProtection.cookies.Encode(csrfCookieName, secret)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Could not issue CSRF token.")
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name: csrfCookieName, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
			MaxAge: int(csrfLifetime.Seconds()), Expires: time.Now().Add(csrfLifetime),
		})
	}
	// Send a fresh mask followed by the masked secret so compressed responses
	// never repeat the secret and tokens from other tabs stay valid.
	var pair [2 * csrfSize]byte
	rand.Read(pair[:csrfSize])
	subtle.XORBytes(pair[csrfSize:], pair[:csrfSize], secret)
	w.Header().Add("Vary", "Cookie")
	writeJSON(w, http.StatusOK, csrfTokenResponse{CSRFToken: base64.StdEncoding.EncodeToString(pair[:])})
}
