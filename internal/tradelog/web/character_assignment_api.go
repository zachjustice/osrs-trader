package web

// character_assignment_api.go is the website's Character capacity choices:
// PUT and DELETE /api/characters/{character_id}/assignment assign, free-replace,
// reassign and release a Character's slot, and PUT /api/me/primary-character chooses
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

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// maxAssignmentBodyBytes bounds both one-field bodies here.
const maxAssignmentBodyBytes = 1 << 10

// AssignmentRequestDoc is the exact PUT .../assignment body.
type AssignmentRequestDoc struct {
	// assign takes an open Character slot; free_replace takes the free slot
	// from the Character holding it; reassign takes the named purchased slot.
	Choice string `json:"choice" binding:"required" enums:"assign,free_replace,reassign"`
	// With reassign only, and then required: the purchased slot to take.
	SlotID *string `json:"slot_id,omitempty"`
	// The Character the caller previewed holding the slot the choice takes, a
	// precondition and never a target. Required with free_replace; with
	// reassign, present exactly when the previewed slot was held.
	Replaces *string `json:"replaces,omitempty"`
}

// characterAssignmentResponse is the exact 200 body of both assignment routes.
type characterAssignmentResponse struct {
	// The Character as it stands after the change.
	Character characterJSON `json:"character" binding:"required"`
	// The Character a free replacement or a reassignment made Inactive; null
	// when none was.
	ReplacedCharacterID *string `json:"replaced_character_id" binding:"required"`
}

// cooldownErrorBody is the 409 reassignment_cooldown body: the shared error
// body plus when the slot may switch again.
type cooldownErrorBody struct {
	Detail string `json:"detail" binding:"required"`
	Code   string `json:"code" binding:"required" enums:"reassignment_cooldown"`
	// When the slot's Reassignment cooldown ends.
	ReassignmentDeadlineMs int64 `json:"reassignment_deadline_ms" binding:"required"`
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

// @Summary      Assign a Character a slot
// @Description  Verified Browser with CSRF. The Character comes from the path and is resolved inside the caller's Account before the CSRF token or the body is read: an unknown Character and another Account's get the same 404 not_found. No query parameters. Content-Type must be application/json. The body is exactly {"choice": "assign"}, {"choice": "free_replace", "replaces": string} or {"choice": "reassign", "slot_id": string} with an optional "replaces": string; anything else is 422. "assign" takes an open Character slot the Character may hold without a reassignment -- the free slot, a purchased slot no Character has held, or a purchased slot this Character held last, whose cooldown deadline stays where it is -- and is 409 no_capacity when there is none. "free_replace" takes the free slot, making the Character holding it Inactive in the same transaction; "replaces" is the Character id the caller previewed on the free slot, and when another holds it at commit the request is 409 free_slot_changed and nothing changes. The free slot has no cooldown, so it may be replaced again at once. "reassign" takes the purchased slot "slot_id" names (one of the caller's slots GET /api/characters lists; anything else, the free slot included, is 409 slot_unavailable), making any Character holding it Inactive; "replaces" is the Character the caller previewed holding it, omitted when it was open, and another holder at commit is 409 slot_changed with nothing changed. Taking a slot from a last holder other than this Character switches it: while the slot's 30-day Reassignment cooldown runs the switch is 409 reassignment_cooldown, whose body carries reassignment_deadline_ms, and nothing changes; otherwise the switch starts the cooldown again from now. Taking a never-held slot, or the slot this Character held last, starts and moves no clock. Every choice runs in one transaction that reads capacity at commit, so of two claims racing for the last slot exactly one is assigned and the other is 409 no_capacity. A Character that already holds a slot is answered as it stands and nothing changes. The Primary character never changes. Requests share the Account's mutation limit of 30 per minute (burst 30); a limited request is a 429 with Retry-After. Every response is Cache-Control: no-store.
// @Tags         characters
// @Accept       json
// @Produce      json
// @Param        character_id  path      string                true  "Character id"
// @Param        body          body      AssignmentRequestDoc  true  "Capacity choice"
// @Success      200           {object}  characterAssignmentResponse
// @Failure      401           {object}  errorBody
// @Failure      403           {object}  errorBody
// @Failure      404           {object}  errorBody
// @Failure      409           {object}  cooldownErrorBody  "reassignment_cooldown; no_capacity, free_slot_changed, slot_changed and slot_unavailable carry only detail and code"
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
	const malformed = `Body must be exactly {"choice": "assign"}, {"choice": "free_replace", "replaces": string} ` +
		`or {"choice": "reassign", "slot_id": string} with an optional "replaces": string.`
	var req AssignmentRequestDoc
	if !decodeExactJSONObject(w, r, maxAssignmentBodyBytes, malformed, &req) {
		return
	}
	choice, ok := capacityChoice(req.Choice, req.SlotID, req.Replaces)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, malformed)
		return
	}
	if !s.settleRenewalGrace(w, r, j, "could not change the assignment") {
		return
	}
	result, err := j.Characters().Assign(r.Context(), pf.CharacterID(), choice, nowMS())
	s.writeAssignment(w, result, err)
}

// capacityChoice validates one explicit capacity choice as both the
// assignment route and confirmation spell it: every present member must be
// one the choice takes, and none may be empty.
func capacityChoice(choice string, slotID, replaces *string) (journal.CapacityChoice, bool) {
	if (slotID != nil && *slotID == "") || (replaces != nil && *replaces == "") {
		return journal.CapacityChoice{}, false
	}
	out := journal.CapacityChoice{Choice: journal.AssignmentChoice(choice)}
	if replaces != nil {
		out.ExpectedHolder = *replaces
	}
	if slotID != nil {
		out.SlotID = *slotID
	}
	switch out.Choice {
	case journal.AssignOpenSlot:
		return out, slotID == nil && replaces == nil
	case journal.AssignFreeReplacement:
		return out, slotID == nil && replaces != nil
	case journal.AssignReassignment:
		return out, slotID != nil
	}
	return journal.CapacityChoice{}, false
}

// @Summary      Release a Character's assignment
// @Description  Verified Browser with CSRF. The Character comes from the path and is resolved inside the caller's Account before the CSRF token is read: an unknown Character and another Account's get the same 404 not_found. No query or body. Ends the Character's assignment and keeps its link, its Portfolio and the slot's record of its last assignment, so the slot keeps any Reassignment cooldown, and assigning the same Character again later moves no deadline. A released Character stays released: detecting it later answers linked and Inactive and restores nothing. Releasing a Character without an assignment changes nothing. The Primary character never changes. Requests share the Account's mutation limit of 30 per minute (burst 30); a limited request is a 429 with Retry-After. Every response is Cache-Control: no-store.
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
	if !s.settleRenewalGrace(w, r, j, "could not release the assignment") {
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

// writeCapacityRefusal answers the refusals a free replacement or a
// reassignment shares between the assignment route and confirmation, and
// reports whether err was one.
func writeCapacityRefusal(w http.ResponseWriter, err error) bool {
	var cooldown *journal.CooldownError
	switch {
	case errors.Is(err, journal.ErrFreeSlotChanged):
		writeErrorCode(w, http.StatusConflict, "free_slot_changed",
			"The free slot changed since you reviewed it. Review the replacement again.")
	case errors.Is(err, journal.ErrSlotChanged):
		writeErrorCode(w, http.StatusConflict, "slot_changed",
			"This Character slot changed since you reviewed it. Review the reassignment again.")
	case errors.Is(err, journal.ErrSlotUnavailable):
		writeErrorCode(w, http.StatusConflict, "slot_unavailable",
			"This Character slot is not one of your purchased slots now. Review your Characters again.")
	case errors.As(err, &cooldown):
		writeJSON(w, http.StatusConflict, cooldownErrorBody{
			Code: "reassignment_cooldown",
			Detail: "This Character slot was reassigned recently. It can be reassigned to another Character after " +
				time.UnixMilli(cooldown.DeadlineMs).UTC().Format(time.RFC3339) + ".",
			ReassignmentDeadlineMs: cooldown.DeadlineMs,
		})
	default:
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
	case writeCapacityRefusal(w, err):
		return
	case err != nil:
		s.logger.Printf("flip web: change character assignment: %v", err)
		writeError(w, http.StatusInternalServerError, "could not change the assignment")
		return
	}
	character, err := toCharacterJSON(result.Character)
	if err != nil {
		s.logger.Printf("flip web: change character assignment: %v", err)
		writeError(w, http.StatusInternalServerError, "could not change the assignment")
		return
	}
	resp := characterAssignmentResponse{Character: *character}
	if result.ReplacedCharacterID != "" {
		resp.ReplacedCharacterID = &result.ReplacedCharacterID
	}
	writeJSON(w, http.StatusOK, resp)
}
