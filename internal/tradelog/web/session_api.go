package web

import (
	"errors"
	"io"
	"net/http"
	"time"
)

type sessionJSON struct {
	ID           string  `json:"id"`
	Kind         string  `json:"kind"`
	DeviceID     *string `json:"device_id"`
	Label        string  `json:"label"`
	CreatedAtMs  int64   `json:"created_at_ms"`
	LastSeenAtMs *int64  `json:"last_seen_at_ms"`
	ExpiresAtMs  int64   `json:"expires_at_ms"`
	Current      bool    `json:"current"`
}

type sessionsResponse struct {
	Sessions []sessionJSON `json:"sessions"`
}

// @Summary      List active Browser sessions
// @Description  Browser (pending Accounts included). No query or body. Returns only the caller's active, unexpired, unrevoked session metadata; never tokens, hashes, library data, raw user agents, or network addresses.
// @Tags         sessions
// @Produce      json
// @Success      200  {object}  SessionsResponseDoc
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Security     BrowserSession
// @Router       /api/sessions [get]
func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "GET /api/sessions accepts no query parameters")
		return
	}
	if requestHasBody(r) {
		writeError(w, http.StatusUnprocessableEntity, "GET /api/sessions accepts no request body")
		return
	}
	u := principalFromContext(r.Context())
	if u == nil {
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session is required.")
		return
	}

	// Keep the ordinary SCS idle-timeout lifecycle: a successful personal
	// read refreshes the current Browser session before returning its freshly
	// persisted timestamps in the list.
	if err := s.commitSession(r.Context(), w); err != nil {
		// Mirrors handleMe's handling of this exact race (see its comment
		// and journal.Sessions.Commit's doc comment): a benign concurrent
		// revocation of THIS session losing the idle-refresh race must not
		// fail an already-authorized read. The next request re-authenticates
		// from scratch and will correctly see the revocation.
		s.logger.Printf("flip web: refresh session before listing: %v", err)
	}
	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for session list: %v", err)
		writeError(w, http.StatusInternalServerError, "could not list sessions")
		return
	}
	currentHash := sessionTokenHash(s.sessions.Token(r.Context()))
	listed, err := j.Sessions().ListActive(r.Context(), u.UserID, currentHash, nowMS())
	if err != nil {
		s.logger.Printf("flip web: list sessions: %v", err)
		writeError(w, http.StatusInternalServerError, "could not list sessions")
		return
	}
	response := sessionsResponse{Sessions: make([]sessionJSON, 0, len(listed))}
	for _, session := range listed {
		response.Sessions = append(response.Sessions, sessionJSON{
			ID: session.ID, Kind: "browser", DeviceID: nil, Label: "Browser",
			CreatedAtMs: session.CreatedAtMs, LastSeenAtMs: session.LastSeenAtMs,
			ExpiresAtMs: session.ExpiresAtMs, Current: session.Current,
		})
	}
	writeJSON(w, http.StatusOK, response)
}

// @Summary      Revoke one Browser session
// @Description  Browser (pending Accounts included), requires X-CSRF-Token. No query or body. Foreign and missing identifiers return the same 404. Revoking the current session expires its Browser cookie.
// @Tags         sessions
// @Param        id  path  string  true  "opaque session id"
// @Param        X-CSRF-Token  header  string  true  "token issued by GET /api/auth/csrf"
// @Success      204  "no content"
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      404  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Security     BrowserSession
// @Router       /api/sessions/{id} [delete]
func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "DELETE /api/sessions/{id} accepts no query parameters")
		return
	}
	if requestHasBody(r) {
		writeError(w, http.StatusUnprocessableEntity, "DELETE /api/sessions/{id} accepts no request body")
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
		s.logger.Printf("flip web: open journal for session revocation: %v", err)
		writeError(w, http.StatusInternalServerError, "could not revoke session")
		return
	}
	currentHash := sessionTokenHash(s.sessions.Token(r.Context()))
	revoked, current, err := j.Sessions().RevokeActiveByID(r.Context(), u.UserID, r.PathValue("id"), currentHash, nowMS())
	if err != nil {
		s.logger.Printf("flip web: revoke session by id: %v", err)
		writeError(w, http.StatusInternalServerError, "could not revoke session")
		return
	}
	if !revoked {
		writeErrorCode(w, http.StatusNotFound, "not_found", "Session not found.")
		return
	}
	if current {
		s.sessions.WriteSessionCookie(r.Context(), w, "", time.Time{})
	}
	w.WriteHeader(http.StatusNoContent)
}

// requestHasBody rejects bodies even when a client uses chunked transfer and
// ContentLength is unknown. Session endpoints have no body grammar at all.
func requestHasBody(r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return false
	}
	var one [1]byte
	n, err := r.Body.Read(one[:])
	return n != 0 || !errors.Is(err, io.EOF)
}
