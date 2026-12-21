package web

// preview_api.go is GET /api/auth/authorize/preview: a verified Browser
// Principal's read-only look at one still-pending Plugin authorization
// request before deciding it. Approval and denial are separate POST
// handlers -- Reading here changes nothing at all, ever: no approval,
// denial, owner binding, device create/rename/restore, session creation, or
// code issue, however many times the same request_id is previewed or by
// whom.
//
// The route accepts only the opaque request_id
// GET /api/auth/authorize handed back (journal.PluginAuthorizations'
// request_id), never a code, token, verifier, challenge, redirect URI, or
// digest -- Preview (internal/journal/plugin_authorizations.go) returns none
// of those, so there is nothing here to leak even by accident. Every
// unusable case -- a request_id that never existed, one that expired, one
// already decided (approved/denied/revoked), or one already consumed --
// collapses into the identical safe "unavailable" response, matching
// Preview's own single ErrPluginAuthorizationClosed outcome: a Browser
// caller cannot distinguish "wrong id" from "somebody else's id" from "too
// late".
//
// requested_device_id, if the original request carried one, is resolved
// ONLY inside the calling Principal's own Account -- Preview never even
// queries a device the caller does not own, so a random UUID and a foreign
// Account's UUID are indistinguishable here for the same reason they are in
// Preview itself.
import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// authorizePreviewAccount is the Account the caller would be connecting --
// the verified Browser Principal itself, never anything read off the
// request being previewed (a pending request has no owner at all).
type authorizePreviewAccount struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
}

// authorizePreviewResponse is the exact, closed field set this route may
// ever return: the connecting Account, the untrusted device label, the
// canonical scopes as a list, the request's own expiry, and the
// same-Account device-hint state. No code, token, verifier, challenge,
// redirect URI, or digest -- Preview's own return type carries none of
// those to begin with.
type authorizePreviewResponse struct {
	Account     authorizePreviewAccount `json:"account"`
	DeviceName  string                  `json:"device_name"`
	Scopes      []string                `json:"scopes"`
	ExpiresAtMs int64                   `json:"expires_at_ms"`
	// DeviceHint is one of "none", "reauthorization", "revoked" --
	// journal.PluginDeviceHintStatus's wire spelling.
	DeviceHint string `json:"device_hint"`
	// Review is the opaque proof that this Browser session saw this preview;
	// the native decision forms submit it back (authorizationReview).
	Review string `json:"review"`
}

const authorizePreviewUnavailableDetail = "This authorization request is unavailable."

// @Summary      Preview a pending Plugin authorization request
// @Description  Verified Browser only. Accepts only the opaque request_id GET /api/auth/authorize returned. review binds this preview to the current Browser session for the native decision forms. Non-mutating: repeated calls never approve, deny, bind an owner, create/restore a device, or issue a session/code. Unknown, expired, decided, and consumed requests all answer the identical safe 404. requested_device_id, if the original request carried one, is resolved only inside the caller's own Account.
// @Tags         auth
// @Produce      json
// @Param        request_id  query  string  true  "the opaque request handle from GET /api/auth/authorize"
// @Success      200  {object}  authorizePreviewResponse
// @Failure      401  {object}  errorBody
// @Failure      404  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Security     BrowserSession
// @Router       /api/auth/authorize/preview [get]
func (s *Server) handlePreviewAuthorization(w http.ResponseWriter, r *http.Request) {
	principal := principalFromContext(r.Context())
	if principal == nil {
		// Unreachable through SecureHandler (PolicyVerifiedBrowser already
		// denied an unauthenticated or unverified caller), but s.Handler()
		// has no policy layer -- answer the same 401 rather than dereference
		// a nil Principal.
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session is required.")
		return
	}

	requestID, ok := parsePreviewQuery(r)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "GET /api/auth/authorize/preview requires exactly one request_id query parameter")
		return
	}
	if requestHasBody(r) {
		writeError(w, http.StatusUnprocessableEntity, "GET /api/auth/authorize/preview accepts no request body")
		return
	}

	// Both budgets must admit the attempt, same "two independent keys" shape
	// as login: an Account-keyed limit bounds how fast ITS OWN caller can
	// probe requested_device_id outcomes, and a client-address limit bounds
	// the same for a caller cycling through Accounts or sessions.
	clientAddr, ok := s.security.resolveClientAddr(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !ok {
		writeErrorCode(w, http.StatusBadRequest, "invalid_forwarding", "Request forwarding information is malformed.")
		return
	}
	now := time.Now()
	if res := s.limits.previewAccount.Take(string(principal.UserID), now); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}
	if res := s.limits.previewAddress.Take(clientAddr.String(), now); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for authorization preview: %v", err)
		writeError(w, http.StatusInternalServerError, "could not load authorization request")
		return
	}
	preview, err := j.PluginAuthorizations().Preview(r.Context(), requestID, principal.UserID, nowMS())
	if err != nil {
		if errors.Is(err, journal.ErrPluginAuthorizationClosed) {
			writeErrorCode(w, http.StatusNotFound, "authorization_unavailable", authorizePreviewUnavailableDetail)
			return
		}
		s.logger.Printf("flip web: preview plugin authorization: %v", err)
		writeError(w, http.StatusInternalServerError, "could not load authorization request")
		return
	}

	writeJSON(w, http.StatusOK, authorizePreviewResponse{
		Account:     authorizePreviewAccount{Email: principal.Email, DisplayName: principal.DisplayName},
		DeviceName:  preview.DeviceName,
		Scopes:      strings.Fields(preview.Scope),
		ExpiresAtMs: preview.RequestExpiresAtMs,
		DeviceHint:  string(preview.DeviceHint),
		Review:      s.authorizationReview(requestID, s.sessions.Token(r.Context())),
	})
}

// parsePreviewQuery accepts exactly one recognized parameter, request_id,
// present exactly once and non-blank: the request is named by an opaque
// handle only, checked syntactically before anything looks the value up.
func parsePreviewQuery(r *http.Request) (requestID string, ok bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(values) != 1 {
		return "", false
	}
	ids, present := values["request_id"]
	if !present || len(ids) != 1 || ids[0] == "" {
		return "", false
	}
	return ids[0], true
}
