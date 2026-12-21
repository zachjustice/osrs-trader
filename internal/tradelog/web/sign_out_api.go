package web

// A pending Account must be able to evict compromised access before its
// email is verified. The Browser Principal supplies the only Account owner;
// the route accepts no owner field.

import (
	"errors"
	"net/http"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// @Summary      Sign out every Browser and Plugin session
// @Description  Browser (pending Accounts included), requires X-CSRF-Token. No query or body; the Account is the caller's. In one transaction ends every Browser session including this one, every Plugin session with its access and refresh credentials and interrupted-refresh recovery, every approved-but-unredeemed Plugin authorization code, and every unused emailed Account link (verification, password reset, email change). Linked devices, history and audit records are kept, so a Plugin reconnects through a new Browser approval. Success expires this browser's session cookie and every old credential is refused on its next request. A 500 has changed nothing and may be retried. A 401 means this Browser session had already ended.
// @Tags         sessions
// @Param        X-CSRF-Token  header  string  true  "token issued by GET /api/auth/csrf"
// @Success      204  "no content"
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Security     BrowserSession
// @Router       /api/me/sign-out-everywhere [post]
func (s *Server) handleSignOutEverywhere(w http.ResponseWriter, r *http.Request) {
	if rejectQueryAndBody(w, r, "POST /api/me/sign-out-everywhere") {
		return
	}
	u := principalFromContext(r.Context())
	if u == nil {
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session is required.")
		return
	}
	if result := s.limits.accountMuts.Take(string(u.UserID), time.Now()); !result.Allowed {
		writeRetryAfter(w, result.RetryAfter)
		return
	}
	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for sign out everywhere: %v", err)
		writeError(w, http.StatusInternalServerError, "could not sign out everywhere")
		return
	}
	err = j.Accounts().SignOutEverywhere(r.Context(), journal.SignOut{
		UserID:             u.UserID,
		BrowserSessionHash: sessionTokenHash(s.sessions.Token(r.Context())),
		NowMs:              nowMS(),
	})
	switch {
	case errors.Is(err, journal.ErrSessionRevoked), errors.Is(err, journal.ErrInvalidAction):
		// This session ended, or its Account stopped being usable, after the
		// request authenticated it.
		s.sessions.WriteSessionCookie(r.Context(), w, "", time.Time{})
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session is required.")
		return
	case err != nil:
		s.logger.Printf("flip web: sign out everywhere: %v", err)
		writeError(w, http.StatusInternalServerError, "could not sign out everywhere")
		return
	}
	s.sessions.WriteSessionCookie(r.Context(), w, "", time.Time{})
	w.WriteHeader(http.StatusNoContent)
}
