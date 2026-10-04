package web

import (
	"errors"
	"io"
	"net/http"
	"sort"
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

// @Summary      List active Browser and Plugin sessions
// @Description  Browser (pending Accounts included). No query or body. Returns only the caller's active, unexpired, unrevoked session metadata, Browser and Plugin alike; never tokens, hashes, library data, raw user agents, or network addresses.
// @Tags         sessions
// @Produce      json
// @Success      200  {object}  SessionsResponseDoc
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Failure      503  {object}  errorBody "journal still opening or upgrading; see Retry-After"
// @Security     BrowserSession
// @Router       /api/sessions [get]
func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	if rejectQueryAndBody(w, r, "GET /api/sessions") {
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
	j, err := s.rawJournal(r.Context())
	if err != nil {
		s.logger.Printf("flip web: open journal for session list: %v", err)
		writeError(w, http.StatusInternalServerError, "could not list sessions")
		return
	}
	nowMs := nowMS()
	currentHash := sessionTokenHash(s.sessions.Token(r.Context()))
	browserSessions, err := j.Sessions().ListActive(r.Context(), u.UserID, currentHash, nowMs)
	if err != nil {
		s.logger.Printf("flip web: list sessions: %v", err)
		writeError(w, http.StatusInternalServerError, "could not list sessions")
		return
	}
	pluginSessions, err := j.PluginCredentials().ListActive(r.Context(), u.UserID, nowMs)
	if err != nil {
		s.logger.Printf("flip web: list plugin sessions: %v", err)
		writeError(w, http.StatusInternalServerError, "could not list sessions")
		return
	}
	response := sessionsResponse{Sessions: make([]sessionJSON, 0, len(browserSessions)+len(pluginSessions))}
	for _, session := range browserSessions {
		response.Sessions = append(response.Sessions, sessionJSON{
			ID: session.ID, Kind: "browser", DeviceID: nil, Label: "Browser",
			CreatedAtMs: session.CreatedAtMs, LastSeenAtMs: session.LastSeenAtMs,
			ExpiresAtMs: session.ExpiresAtMs, Current: session.Current,
		})
	}
	for _, session := range pluginSessions {
		deviceID := session.DeviceID
		response.Sessions = append(response.Sessions, sessionJSON{
			ID: session.ID, Kind: "plugin", DeviceID: &deviceID, Label: session.DeviceLabel,
			CreatedAtMs: session.CreatedAtMs, LastSeenAtMs: session.LastSeenAtMs,
			ExpiresAtMs: session.ExpiresAtMs,
			// A Browser session authenticated this request, so no bearer
			// credential is in play here -- a Plugin entry is never the
			// caller's "current" session on this route.
			Current: false,
		})
	}
	sort.SliceStable(response.Sessions, func(i, k int) bool {
		return response.Sessions[i].CreatedAtMs > response.Sessions[k].CreatedAtMs
	})
	writeJSON(w, http.StatusOK, response)
}

// @Summary      Revoke one Browser or Plugin session
// @Description  Browser (pending Accounts included), requires X-CSRF-Token. No query or body. Foreign and missing identifiers return the same 404. Revoking the current Browser session expires its cookie; revoking a Plugin session never revokes its Linked device.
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
// @Failure      503  {object}  errorBody "journal still opening or upgrading; see Retry-After"
// @Security     BrowserSession
// @Router       /api/sessions/{id} [delete]
func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	if rejectQueryAndBody(w, r, "DELETE /api/sessions/{id}") {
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

	j, err := s.rawJournal(r.Context())
	if err != nil {
		s.logger.Printf("flip web: open journal for session revocation: %v", err)
		writeError(w, http.StatusInternalServerError, "could not revoke session")
		return
	}
	id := r.PathValue("id")
	currentHash := sessionTokenHash(s.sessions.Token(r.Context()))
	revoked, current, err := j.Sessions().RevokeActiveByID(r.Context(), u.UserID, id, currentHash, nowMS())
	if err != nil {
		s.logger.Printf("flip web: revoke session by id: %v", err)
		writeError(w, http.StatusInternalServerError, "could not revoke session")
		return
	}
	if !revoked {
		// Not a live Browser session of the caller's -- try the Plugin
		// namespace before answering 404, so a caller cannot distinguish a
		// Plugin session id from a Browser one by which lookup answered.
		pluginRevoked, err := j.PluginCredentials().RevokeActiveByID(r.Context(), u.UserID, id, nowMS())
		if err != nil {
			s.logger.Printf("flip web: revoke plugin session by id: %v", err)
			writeError(w, http.StatusInternalServerError, "could not revoke session")
			return
		}
		if !pluginRevoked {
			writeErrorCode(w, http.StatusNotFound, "not_found", "Session not found.")
			return
		}
		w.WriteHeader(http.StatusNoContent)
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
