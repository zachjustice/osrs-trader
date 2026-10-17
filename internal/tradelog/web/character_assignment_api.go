package web

// character_assignment_api.go is the website's Character capacity choices:
// PUT and DELETE /api/characters/{character_id}/assignment assign, free-replace
// and release a Character's slot, and PUT /api/me/primary-character chooses
// the Primary character.
//
// The Account comes only from the verified Browser Principal, and the
// assignment routes resolve the path's Character inside it before the CSRF
// token or the body is read, so an unknown Character and another Account's
// get one byte-identical 404 whatever else the request carried. A Plugin
// never reaches these routes: the website owns assignment changes.

import (
	"errors"
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// maxAssignmentBodyBytes bounds both one-field bodies here.
const maxAssignmentBodyBytes = 1 << 10

// AssignmentRequestDoc is the exact PUT .../assignment body.
type AssignmentRequestDoc struct {
	// assign takes an open Character slot; free_replace takes the free slot
	// from the Character holding it.
	Choice string `json:"choice" binding:"required" enums:"assign,free_replace"`
}

// characterAssignmentResponse is the exact 200 body of both assignment routes.
type characterAssignmentResponse struct {
	// The Character as it stands after the change.
	Character accountCharacterJSON `json:"character" binding:"required"`
	// The Character a free replacement made Inactive; null when none was.
	ReplacedCharacterID *string `json:"replaced_character_id" binding:"required"`
}

// PrimaryCharacterRequestDoc is the exact PUT /api/me/primary-character body.
type PrimaryCharacterRequestDoc struct {
	CharacterID string `json:"character_id" binding:"required"`
}

// primaryCharacterResponse is the exact 200 body of PUT /api/me/primary-character.
type primaryCharacterResponse struct {
	// The Account's Primary character now.
	CharacterID string `json:"character_id" binding:"required"`
}

func toAccountCharacterJSON(c journal.Character) accountCharacterJSON {
	return accountCharacterJSON{characterJSON: *toCharacterJSON(c), ReassignmentDeadlineMs: c.ReassignmentDeadlineMs}
}

// @Summary      Assign a Character a slot
// @Description  Verified Browser with CSRF. The Character comes from the path and is resolved inside the caller's Account before the CSRF token or the body is read: an unknown Character and another Account's get the same 404 not_found. No query parameters. Content-Type must be application/json. The body is exactly {"choice": "assign" | "free_replace"}; anything else is 422. "assign" takes an open Character slot the Character may hold without a reassignment -- the free slot, a purchased slot no Character has held, or a purchased slot this Character held last -- and is 409 no_capacity when there is none. "free_replace" takes the free slot, making whichever other Character holds it Inactive in the same transaction; the free slot has no cooldown, so it may be replaced again at once. Both run in one transaction that reads capacity at commit, so of two claims racing for the last slot exactly one is assigned and the other is 409 no_capacity. A Character that already holds a slot is answered as it stands and nothing changes. The Primary character never changes. Requests share the Account's mutation limit of 30 per minute (burst 30); a limited request is a 429 with Retry-After. Every response is Cache-Control: no-store.
// @Tags         characters
// @Accept       json
// @Produce      json
// @Param        character_id  path      string                true  "Character id"
// @Param        body          body      AssignmentRequestDoc  true  "Capacity choice"
// @Success      200           {object}  characterAssignmentResponse
// @Failure      401           {object}  errorBody
// @Failure      403           {object}  errorBody
// @Failure      404           {object}  errorBody
// @Failure      409           {object}  errorBody
// @Failure      413           {object}  errorBody
// @Failure      415           {object}  errorBody
// @Failure      422           {object}  errorBody
// @Failure      429           {object}  errorBody
// @Failure      500           {object}  errorBody
// @Security     BrowserSession
// @Router       /api/characters/{character_id}/assignment [put]
func (s *Server) handlePutAssignment(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	j, pf, ok := s.ownedPortfolio(w, r, "could not change the assignment")
	if !ok || !s.acceptAccountMutation(w, r, j, "PUT /api/characters/{character_id}/assignment") {
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return
	}
	const malformed = `Body must be exactly {"choice": "assign" | "free_replace"}.`
	var req AssignmentRequestDoc
	if !decodeExactJSONObject(w, r, maxAssignmentBodyBytes, malformed, &req) {
		return
	}
	choice := journal.AssignmentChoice(req.Choice)
	if !choice.Valid() {
		writeError(w, http.StatusUnprocessableEntity, malformed)
		return
	}
	result, err := j.Characters().Assign(r.Context(), pf.CharacterID(), choice, nowMS())
	s.writeAssignment(w, result, err)
}

// @Summary      Release a Character's assignment
// @Description  Verified Browser with CSRF. The Character comes from the path and is resolved inside the caller's Account before the CSRF token is read: an unknown Character and another Account's get the same 404 not_found. No query or body. Ends the Character's assignment and keeps its link, its Portfolio and the slot's record of its last assignment. A released Character stays released: detecting it later answers linked and Inactive and restores nothing. Releasing a Character without an assignment changes nothing. The Primary character never changes. Requests share the Account's mutation limit of 30 per minute (burst 30); a limited request is a 429 with Retry-After. Every response is Cache-Control: no-store.
// @Tags         characters
// @Produce      json
// @Param        character_id  path      string  true  "Character id"
// @Success      200           {object}  characterAssignmentResponse
// @Failure      401           {object}  errorBody
// @Failure      403           {object}  errorBody
// @Failure      404           {object}  errorBody
// @Failure      422           {object}  errorBody
// @Failure      429           {object}  errorBody
// @Failure      500           {object}  errorBody
// @Security     BrowserSession
// @Router       /api/characters/{character_id}/assignment [delete]
func (s *Server) handleDeleteAssignment(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	const route = "DELETE /api/characters/{character_id}/assignment"
	j, pf, ok := s.ownedPortfolio(w, r, "could not release the assignment")
	if !ok || rejectQueryAndBody(w, r, route) || !s.acceptAccountMutation(w, r, j, route) {
		return
	}
	character, err := j.Characters().Release(r.Context(), pf.CharacterID(), nowMS())
	s.writeAssignment(w, journal.AssignmentResult{Character: character}, err)
}

// @Summary      Choose the Primary character
// @Description  Verified Browser with CSRF. No query parameters. Content-Type must be application/json. The body is exactly {"character_id": string}, one of the caller's Characters; an unknown Character and another Account's get the same 404 not_found. Makes it the Primary character -- the one that keeps free access if paid access ends, and the one a fresh History visit starts on -- and changes nothing else: no assignment, and no History view already open. Choosing the current Primary again is a 200. Requests share the Account's mutation limit of 30 per minute (burst 30); a limited request is a 429 with Retry-After. Every response is Cache-Control: no-store.
// @Tags         characters
// @Accept       json
// @Produce      json
// @Param        body  body      PrimaryCharacterRequestDoc  true  "Character"
// @Success      200   {object}  primaryCharacterResponse
// @Failure      401   {object}  errorBody
// @Failure      403   {object}  errorBody
// @Failure      404   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      415   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Security     BrowserSession
// @Router       /api/me/primary-character [put]
func (s *Server) handlePutPrimaryCharacter(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	j, ok := s.ownedJournal(w, r, "could not change the Primary character")
	if !ok || !s.acceptAccountMutation(w, r, j, "PUT /api/me/primary-character") {
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return
	}
	const malformed = `Body must be exactly {"character_id": string}.`
	var req PrimaryCharacterRequestDoc
	if !decodeExactJSONObject(w, r, maxAssignmentBodyBytes, malformed, &req) {
		return
	}
	if req.CharacterID == "" {
		writeError(w, http.StatusUnprocessableEntity, malformed)
		return
	}
	switch err := j.Characters().SetPrimary(r.Context(), req.CharacterID); {
	case errors.Is(err, journal.ErrCharacterNotFound):
		writeErrorCode(w, http.StatusNotFound, "not_found", "Character not found.")
	case err != nil:
		s.logger.Printf("flip web: set primary character: %v", err)
		writeError(w, http.StatusInternalServerError, "could not change the Primary character")
	default:
		writeJSON(w, http.StatusOK, primaryCharacterResponse{CharacterID: req.CharacterID})
	}
}

// acceptAccountMutation refuses a query string and takes one token from the
// Account's shared mutation limiter, answering the request when either fails.
func (s *Server) acceptAccountMutation(w http.ResponseWriter, r *http.Request, j *journal.UserJournal, route string) bool {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, route+" accepts no query parameters")
		return false
	}
	if res := s.limits.accountMuts.Take(string(j.UserID()), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return false
	}
	return true
}

func (s *Server) writeAssignment(w http.ResponseWriter, result journal.AssignmentResult, err error) {
	switch {
	case errors.Is(err, journal.ErrCharacterNotFound):
		writeErrorCode(w, http.StatusNotFound, "not_found", "Character not found.")
		return
	case errors.Is(err, journal.ErrNoCharacterCapacity):
		writeErrorCode(w, http.StatusConflict, "no_capacity",
			"Every Character slot is in use. Release a Character or replace the one on the free slot.")
		return
	case err != nil:
		s.logger.Printf("flip web: change character assignment: %v", err)
		writeError(w, http.StatusInternalServerError, "could not change the assignment")
		return
	}
	resp := characterAssignmentResponse{Character: toAccountCharacterJSON(result.Character)}
	if result.ReplacedCharacterID != "" {
		resp.ReplacedCharacterID = &result.ReplacedCharacterID
	}
	writeJSON(w, http.StatusOK, resp)
}
