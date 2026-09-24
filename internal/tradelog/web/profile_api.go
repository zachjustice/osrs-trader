package web

// profile_api.go is issue #74's PUT /api/me/profile: a pending or active
// Browser Account changing its own non-unique display name. It requires
// only PolicyBrowser (see web.go's registration), not
// PolicyVerifiedBrowser -- a pending Account may already pick the label a
// verification email and every later page shows it under -- and it shares
// ownedJournal/journalForPrincipal with offers_api.go, so the Account this
// mutates is always the caller's own, never one named by request input.
import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/accounts"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

type updateProfileRequest struct {
	DisplayName string `json:"display_name"`
}

type updateProfileResponse struct {
	User userJSON `json:"user"`
}

// maxProfileBodyBytes is a per-route cap far smaller than maxRequestBody,
// exactly like maxLoginBodyBytes and maxOverrideBodyBytes: this route's
// entire grammar is one short string field.
const maxProfileBodyBytes = 4 << 10

// @Summary      Update the caller's display name
// @Description  Browser (pending Accounts included), requires X-CSRF-Token. No query parameters. Body exactly {"display_name": string}, 1-80 Unicode characters after trimming, no control characters. Changes only the caller's own display name and Account timestamp -- never email, password, status, role, verification state, or any session/credential -- and returns the freshly committed User.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Security     BrowserSession
// @Param        X-CSRF-Token  header    string                    true  "token issued by GET /api/auth/csrf"
// @Param        body          body      updateProfileRequest      true  "display_name: 1-80 characters"
// @Success      200   {object}  updateProfileResponse
// @Failure      400   {object}  errorBody
// @Failure      401   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      415   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Router       /api/me/profile [put]
func (s *Server) handleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	j, ok := s.ownedJournal(w, r, "could not update your profile")
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "PUT /api/me/profile accepts no query parameters")
		return
	}
	// The shared authenticated-Account mutation limiter, keyed by the
	// Principal ownedJournal just proved exists -- the same registry
	// logout, session revocation, and override writes share (limits.go).
	if res := s.limits.accountMuts.Take(string(j.UserID()), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type",
			"Content-Type must be application/json.")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxProfileBodyBytes)
	var req updateProfileRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		status, detail := decodeErrorResponse(err, `Body must be exactly {"display_name":string}.`)
		writeError(w, status, detail)
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			writeError(w, http.StatusUnprocessableEntity, "Body must contain exactly one JSON object.")
			return
		}
		status, detail := decodeErrorResponse(err, "Body must contain exactly one JSON object.")
		writeError(w, status, detail)
		return
	}

	displayName, err := accounts.ValidateProfileDisplayName(req.DisplayName)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, profileDisplayNameErrorDetail(err))
		return
	}

	updated, err := j.UpdateDisplayName(displayName, nowMS())
	if err != nil {
		if errors.Is(err, journal.ErrAccountNotFound) {
			// The session reload at the top of this request (ownedJournal
			// -> journalForPrincipal -> authenticateBrowser) proved this
			// Account existed moments ago; losing it between then and this
			// write means it stopped existing mid-request, an event this
			// build has no path to trigger deliberately. Answer generically
			// rather than invent a status for a case that cannot currently
			// happen.
			s.logger.Printf("flip web: update display name: account vanished mid-request")
			writeError(w, http.StatusInternalServerError, "could not update your profile")
			return
		}
		s.logger.Printf("flip web: update display name: %v", err)
		writeError(w, http.StatusInternalServerError, "could not update your profile")
		return
	}

	// Advance the idle deadline on this successful mutation, exactly like
	// handleMe's own comment: a refresh failure (including a concurrent
	// revocation of this same session losing the race) must not invalidate
	// a request already authorized by the session state loaded at the top
	// of it. The next request re-authenticates from scratch.
	if sessionLoaded(r.Context()) {
		if err := s.commitSession(r.Context(), w); err != nil {
			s.logger.Printf("flip web: refresh session before profile response: %v", err)
		}
	}
	writeJSON(w, http.StatusOK, updateProfileResponse{User: toUserJSON(updated)})
}

// hasJSONContentType reports whether r's Content-Type header names
// application/json, ignoring parameters like charset. A missing or
// malformed header, or any other media type, is rejected -- this route's
// only accepted body shape is JSON, and a client sending anything else has
// not read the API's contract.
func hasJSONContentType(r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return mediaType == "application/json"
}

// profileDisplayNameErrorDetail turns an *accounts.InvalidDisplayNameError
// into the safe, specific 422 detail this route answers with. It never
// echoes the candidate value -- InvalidDisplayNameError itself carries only
// the reason, never the rejected string.
func profileDisplayNameErrorDetail(err error) string {
	var invalid *accounts.InvalidDisplayNameError
	if !errors.As(err, &invalid) {
		return "Invalid display name."
	}
	switch invalid.Reason {
	case accounts.InvalidDisplayNameReasonEmpty:
		return "display_name must contain at least one non-whitespace character."
	case accounts.InvalidDisplayNameReasonTooLong:
		return "display_name must be at most 80 characters."
	case accounts.InvalidDisplayNameReasonControlCharacter:
		return "display_name must not contain control characters."
	default:
		return "Invalid display name."
	}
}
