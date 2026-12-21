package web

// The Browser decides a previously previewed Plugin request with a CSRF
// protected POST. The journal owns the entire decision transaction. A
// callback is exposed only after that method returns from its commit.
//
// The native forms on /authorize also carry the preview's review proof. The
// CSRF token is bound to its cookie, not to the Browser session, so without
// it a page rendered for one session could decide for whichever session the
// browser holds at submit, under an Account it never displayed. JSON callers
// render nothing and keep the request_id-only contract.
import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

type authorizationDecisionWire struct {
	RequestID json.RawMessage `json:"request_id"`
}

func (w *authorizationDecisionWire) UnmarshalJSON(data []byte) error {
	return decodeClosedObject(data, map[string]*json.RawMessage{"request_id": &w.RequestID})
}

type authorizationDecisionRequestDoc struct {
	RequestID string `json:"request_id"`
}

const (
	authorizationDecisionMalformed          = `Body must be exactly {"request_id":string}, or a form with request_id, review and the CSRF token.`
	maxAuthorizationDecisionBodyBytes int64 = 512
)

// @Summary Approve a pending Plugin authorization
// @Description Verified Browser and CSRF only. Commits the Account and device binding and a two-minute code before redirecting to the saved loopback callback with code and state. A native form also sends request_id, the CSRF token and the preview's review; a review from another Browser session is 409 authorization_review_required.
// @Tags auth
// @Accept json
// @Produce json
// @Security BrowserSession
// @Param X-CSRF-Token header string true "CSRF token"
// @Param body body authorizationDecisionRequestDoc true "opaque request handle"
// @Success 303 "redirect to saved loopback callback"
// @Failure 401 {object} errorBody
// @Failure 403 {object} errorBody
// @Failure 404 {object} errorBody
// @Failure 409 {object} errorBody
// @Failure 413 {object} errorBody
// @Failure 422 {object} errorBody
// @Failure 500 {object} errorBody
// @Router /api/auth/authorize/approve [post]
func (s *Server) handleApproveAuthorization(w http.ResponseWriter, r *http.Request) {
	s.decideAuthorization(w, r, true)
}

// @Summary Deny a pending Plugin authorization
// @Description Verified Browser and CSRF only. Commits a terminal denial before redirecting to the saved loopback callback with access_denied and state. A native form also sends request_id, the CSRF token and the preview's review; a review from another Browser session is 409 authorization_review_required.
// @Tags auth
// @Accept json
// @Produce json
// @Security BrowserSession
// @Param X-CSRF-Token header string true "CSRF token"
// @Param body body authorizationDecisionRequestDoc true "opaque request handle"
// @Success 303 "redirect to saved loopback callback"
// @Failure 401 {object} errorBody
// @Failure 403 {object} errorBody
// @Failure 404 {object} errorBody
// @Failure 409 {object} errorBody
// @Failure 413 {object} errorBody
// @Failure 422 {object} errorBody
// @Failure 500 {object} errorBody
// @Router /api/auth/authorize/deny [post]
func (s *Server) handleDenyAuthorization(w http.ResponseWriter, r *http.Request) {
	s.decideAuthorization(w, r, false)
}

func (s *Server) decideAuthorization(w http.ResponseWriter, r *http.Request, approve bool) {
	principal := principalFromContext(r.Context())
	if principal == nil {
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session is required.")
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, authorizationDecisionMalformed)
		return
	}
	var requestID, review string
	var ok, native bool
	if hasJSONContentType(r) {
		var wire authorizationDecisionWire
		if !decodeExactJSONObject(w, r, maxAuthorizationDecisionBodyBytes, authorizationDecisionMalformed, &wire) {
			return
		}
		requestID, ok = decodeStrictJSONString(wire.RequestID)
	} else if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		r.Body = http.MaxBytesReader(w, r.Body, maxAuthorizationDecisionBodyBytes)
		if err := r.ParseForm(); err != nil || len(r.PostForm) != 3 || len(r.PostForm["request_id"]) != 1 || len(r.PostForm["review"]) != 1 || len(r.PostForm[csrfFormField]) != 1 {
			writeError(w, http.StatusUnprocessableEntity, authorizationDecisionMalformed)
			return
		}
		requestID, review, ok, native = r.PostForm.Get("request_id"), r.PostForm.Get("review"), true, true
	} else {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json or application/x-www-form-urlencoded.")
		return
	}
	if !ok || uuid.Validate(requestID) != nil {
		writeError(w, http.StatusUnprocessableEntity, authorizationDecisionMalformed)
		return
	}
	if native && !hmac.Equal([]byte(review), []byte(s.authorizationReview(requestID, s.sessions.Token(r.Context())))) {
		writeErrorCode(w, http.StatusConflict, "authorization_review_required",
			"This connection was reviewed in a different session. Review it again before deciding.")
		return
	}
	j, err := s.rawJournal()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not decide authorization request")
		return
	}
	var callback, state, key, value string
	if approve {
		result, decisionErr := j.PluginAuthorizations().Approve(r.Context(), journal.ApprovePluginAuthorization{
			RequestID: requestID, Principal: auth.Principal{UserID: principal.UserID},
			BrowserSessionHash: sessionTokenHash(s.sessions.Token(r.Context())), NowMs: nowMS(),
		})
		err = decisionErr
		callback, state, key, value = result.RedirectURI, result.State, "code", string(result.Code)
	} else {
		result, decisionErr := j.PluginAuthorizations().DenyWithRedirect(r.Context(), journal.DenyPluginAuthorization{
			RequestID: requestID, Principal: auth.Principal{UserID: principal.UserID}, NowMs: nowMS(),
		})
		err = decisionErr
		callback, state, key, value = result.RedirectURI, result.State, "error", "access_denied"
	}
	if err != nil {
		switch {
		case errors.Is(err, journal.ErrPluginAuthorizationClosed), errors.Is(err, journal.ErrInvalidDeviceHint):
			writeErrorCode(w, http.StatusNotFound, "authorization_unavailable", authorizePreviewUnavailableDetail)
		case errors.Is(err, journal.ErrSessionLimitReached):
			writeErrorCode(w, http.StatusConflict, "session_limit_reached", "Too many active sessions. Revoke a session and try again.")
		case errors.Is(err, journal.ErrSessionRevoked):
			// The session was revoked after this request authenticated it.
			s.sessions.WriteSessionCookie(r.Context(), w, "", time.Time{})
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session is required.")
		default:
			// Deliberately do not log the wrapped SQL error: a future driver may
			// include a submitted field or callback in its error text.
			s.logger.Print("flip web: plugin authorization decision failed")
			writeError(w, http.StatusInternalServerError, "could not decide authorization request")
		}
		return
	}
	u, _ := url.Parse(callback) // Revalidated by the journal inside the decision.
	u.RawQuery = (url.Values{key: {value}, "state": {state}}).Encode()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Location", u.String())
	w.WriteHeader(http.StatusSeeOther)
}

// authorizationReview is the opaque proof that the Browser session holding
// token previewed requestID. A new sign-in, in either Account, issues a new
// session token and so retires every earlier review.
func (s *Server) authorizationReview(requestID, token string) string {
	mac := hmac.New(sha256.New, s.security.CSRFKey)
	mac.Write([]byte("plugin-authorization-review:v1:"))
	mac.Write([]byte(requestID))
	mac.Write([]byte{0})
	mac.Write([]byte(sessionTokenHash(token)))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
