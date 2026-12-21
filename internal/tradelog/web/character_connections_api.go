package web

// character_connections_api.go is the website half of connecting an additional
// Character: GET /api/character-connections/{handle} shows what a detection
// saw and what confirming would do, and POST .../confirm links it.
//
// The Account comes only from the verified Browser Principal. The handle is
// resolved inside that Account before anything else is read, so another
// Account's handle, an unknown one, a malformed one and an expired one get
// one byte-identical 404. The handle names a Character the Plugin detected;
// nothing in the request can name another, which is why confirmation takes no
// body beyond an explicit free replacement or reassignment. That choice names
// the Character the caller previewed on the slot, as a precondition only: it
// is never a Character to link. The handle is never logged.

import (
	"bytes"
	"errors"
	"io"
	"net/http"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// characterConnectionResponse is the exact 200 body of both routes.
type characterConnectionResponse struct {
	// pending until confirmed; a confirmed connection keeps answering with
	// what its confirmation did.
	Status string `json:"status" binding:"required" enums:"pending,confirmed"`
	// The detected display name, or a neutral label when none was observed.
	DisplayLabel string `json:"display_label" binding:"required"`
	// The membership the game reported at detection.
	Membership string `json:"membership" binding:"required" enums:"member,f2p,unknown"`
	// While pending, what confirming now would do; once confirmed, what it
	// did, which later assignments and releases never rewrite.
	Outcome string `json:"outcome" binding:"required" enums:"assigned,inactive"`
	// The linked Character once confirmed, with its current access; null
	// while pending.
	Character *characterJSON `json:"character" binding:"required"`
	// While pending and Inactive for lack of capacity, the Character holding
	// the free slot, which a free replacement would make Inactive; otherwise null.
	FreeSlotCharacter *characterRefJSON `json:"free_slot_character" binding:"required"`
	// The Account's assignable slots, capacity and occupancy now, as
	// GET /api/characters lists them.
	Slots         []characterSlotJSON `json:"slots" binding:"required"`
	SlotCapacity  int                 `json:"slot_capacity" binding:"required"`
	SlotsAssigned int                 `json:"slots_assigned" binding:"required"`
	// How long a purchased slot's Reassignment cooldown lasts once a switch
	// starts it.
	ReassignmentCooldownMs int64 `json:"reassignment_cooldown_ms" binding:"required"`
	// When the connection stops being usable.
	ExpiresAtMs int64 `json:"expires_at_ms" binding:"required"`
}

// characterRefJSON names a Character the way a preview shows it.
type characterRefJSON struct {
	CharacterID  string `json:"character_id" binding:"required"`
	DisplayLabel string `json:"display_label" binding:"required"`
}

// ConfirmConnectionRequestDoc is confirmation's optional body: an explicit
// free replacement or reassignment.
type ConfirmConnectionRequestDoc struct {
	Choice string `json:"choice" binding:"required" enums:"free_replace,reassign"`
	// With reassign only, and then required: the purchased slot to take.
	SlotID *string `json:"slot_id,omitempty"`
	// The Character the caller previewed holding the slot the choice takes: the
	// free_slot_character for free_replace (required), the slot's holder for
	// reassign (omitted when it was open). A precondition: another holder at
	// commit is 409 free_slot_changed or slot_changed.
	Replaces *string `json:"replaces,omitempty"`
}

const connectionUnavailableDetail = "This Character confirmation is not available. It may have expired or belong to " +
	"another Account. Log in to the Character in RuneLite again to start a new one."

// @Summary      Read a pending Character connection
// @Description  Verified Browser. No query or body. {handle} is the opaque connection_handle a detection returned to the Plugin. Returns the detected Character's display label and membership, and the capacity outcome: while pending, whether confirming now would assign an open Character slot ("assigned") or leave the Character linked and Inactive ("inactive"); once confirmed, what the confirmation did, with the linked Character as it stands now: its access follows later assignments and releases, while outcome stays the recorded result. While confirming would leave it Inactive, free_slot_character names the Character holding the free slot, which a free replacement would make Inactive; it is null otherwise. slots lists the Account's assignable slots as GET /api/characters does, so a reassignment of a named purchased slot can be previewed: whether it would start the slot's Reassignment cooldown (reassignment_cooldown_ms long) or is refused while one runs. A reached renewal grace deadline falls back to the Free tier before this preview reads capacity. A handle that is unknown, malformed, expired (30 minutes after detection) or another Account's is 404 connection_unavailable, byte-identical in every case. A pending connection whose identity is already linked to the Account is 409 connection_conflict. The account hash never appears. Every response is Cache-Control: no-store.
// @Tags         characters
// @Produce      json
// @Param        handle  path      string  true  "Connection handle"
// @Success      200     {object}  characterConnectionResponse
// @Failure      401     {object}  errorBody
// @Failure      403     {object}  errorBody
// @Failure      404     {object}  errorBody
// @Failure      409     {object}  errorBody
// @Failure      422     {object}  errorBody
// @Failure      500     {object}  errorBody
// @Security     BrowserSession
// @Router       /api/character-connections/{handle} [get]
func (s *Server) handleCharacterConnection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	j, handle, ok := s.ownedConnection(w, r)
	if !ok || rejectQueryAndBody(w, r, "GET /api/character-connections/{handle}") {
		return
	}
	nowMs := nowMS()
	if !s.settleRenewalGraceAt(w, r, j, "could not read the character connection", nowMs) {
		return
	}
	connection, err := j.Characters().Connection(r.Context(), handle, nowMs)
	s.writeConnection(w, connection, err)
}

// @Summary      Confirm a pending Character connection
// @Description  Verified Browser with CSRF. No query. A reached renewal grace deadline falls back to the Free tier before confirmation assigns capacity. The body is empty, exactly {"choice": "free_replace", "replaces": string}, or exactly {"choice": "reassign", "slot_id": string} with an optional "replaces": string (anything else is 422): the connection names the Character, and nothing in the request can name another -- "replaces" is the Character the caller previewed holding the slot (the free_slot_character for free_replace; for reassign the slot's holder, omitted when it was open), a precondition and never a Character to link. Links the Character the detection saw -- whatever that RuneLite window plays now -- and applies the explicit capacity choice in the same transaction. An empty body takes an eligible open slot (the free slot or a purchased slot no Character has held) when one exists, otherwise it stays linked and Inactive. An explicit free replacement takes the free slot and makes its holder Inactive, with no cooldown, unless another Character than "replaces" holds it (409 free_slot_changed, nothing linked). An explicit reassignment takes the named purchased slot even if another slot is open: its current holder becomes Inactive, and switching from a previous holder starts the 30-day Reassignment cooldown; a changed holder (409 slot_changed), unavailable or retired slot (409 slot_unavailable), or running cooldown (409 reassignment_cooldown with reassignment_deadline_ms) links nothing. Of two confirmations racing for the last slot exactly one is assigned. The Primary character and every other assignment are unchanged through confirmation. A retry of a completed confirmation answers its original outcome and makes no connection-specific change, but it still settles a reached renewal grace deadline; that settlement can change billing, retire purchased slots and assign the Primary character to the free slot. Beyond those, refusals are those of GET /api/character-connections/{handle}: 404 connection_unavailable for an unknown, malformed, expired or foreign handle, and 409 connection_conflict when the identity is already linked by another connection. Every response is Cache-Control: no-store.
// @Tags         characters
// @Accept       json
// @Produce      json
// @Param        handle  path      string                       true   "Connection handle"
// @Param        body    body      ConfirmConnectionRequestDoc  false  "Explicit free replacement or reassignment"
// @Success      200     {object}  characterConnectionResponse
// @Failure      401     {object}  errorBody
// @Failure      403     {object}  errorBody
// @Failure      404     {object}  errorBody
// @Failure      409     {object}  cooldownErrorBody  "reassignment_cooldown; connection_conflict, free_slot_changed, slot_changed and slot_unavailable carry only detail and code"
// @Failure      413     {object}  errorBody
// @Failure      422     {object}  errorBody
// @Failure      500     {object}  errorBody
// @Security     BrowserSession
// @Router       /api/character-connections/{handle}/confirm [post]
func (s *Server) handleConfirmCharacterConnection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	const route = "POST /api/character-connections/{handle}/confirm"
	j, handle, ok := s.ownedConnection(w, r)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, route+" accepts no query parameters")
		return
	}
	choice, ok := decodeConfirmChoice(w, r)
	if !ok {
		return
	}
	connection, err := j.Characters().ConfirmConnection(r.Context(), handle, choice, nowMS())
	s.writeConnection(w, connection, err)
}

// confirmChoiceMalformed names the bodies confirmation accepts.
const confirmChoiceMalformed = `Body must be empty, exactly {"choice": "free_replace", "replaces": string}, ` +
	`or exactly {"choice": "reassign", "slot_id": string} with an optional "replaces": string.`

// decodeConfirmChoice reads confirmation's optional body. An empty body takes
// an open slot or leaves the Character Inactive; a body is an explicit free
// replacement or reassignment, whose holder is checked, never linked, so
// nothing in it can name the Character to link.
func decodeConfirmChoice(w http.ResponseWriter, r *http.Request) (journal.CapacityChoice, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAssignmentBodyBytes))
	if err != nil {
		status, detail := decodeErrorResponse(err, confirmChoiceMalformed)
		writeError(w, status, detail)
		return journal.CapacityChoice{}, false
	}
	if len(body) == 0 {
		return journal.CapacityChoice{Choice: journal.AssignOpenSlot}, true
	}
	var req ConfirmConnectionRequestDoc
	r.Body = io.NopCloser(bytes.NewReader(body))
	if !decodeExactJSONObject(w, r, maxAssignmentBodyBytes, confirmChoiceMalformed, &req) {
		return journal.CapacityChoice{}, false
	}
	choice, ok := capacityChoice(req.Choice, req.SlotID, req.Replaces)
	if !ok || choice.Choice == journal.AssignOpenSlot {
		writeError(w, http.StatusUnprocessableEntity, confirmChoiceMalformed)
		return journal.CapacityChoice{}, false
	}
	return choice, true
}

// ownedConnection resolves the caller's Account and the path's handle. A
// malformed handle answers exactly as an unknown one.
func (s *Server) ownedConnection(w http.ResponseWriter, r *http.Request) (*journal.UserJournal, auth.ConnectionHandle, bool) {
	j, ok := s.ownedJournal(w, r, "could not read the character connection")
	if !ok {
		return nil, "", false
	}
	handle, err := auth.ParseConnectionHandle(r.PathValue("handle"))
	if err != nil {
		writeErrorCode(w, http.StatusNotFound, "connection_unavailable", connectionUnavailableDetail)
		return nil, "", false
	}
	return j, handle, true
}

func (s *Server) writeConnection(w http.ResponseWriter, c journal.CharacterConnection, err error) {
	switch {
	case errors.Is(err, journal.ErrCharacterConnectionUnavailable):
		writeErrorCode(w, http.StatusNotFound, "connection_unavailable", connectionUnavailableDetail)
		return
	case errors.Is(err, journal.ErrCharacterConnectionConflict):
		writeErrorCode(w, http.StatusConflict, "connection_conflict",
			"This Character is already linked to your Account. Manage it under Characters in Account.")
		return
	case writeCapacityRefusal(w, err):
		return
	case err != nil:
		s.logger.Printf("flip web: character connection: %v", err)
		writeError(w, http.StatusInternalServerError, "could not complete the character connection")
		return
	}
	resp := characterConnectionResponse{
		Status:                 "pending",
		DisplayLabel:           c.Label(),
		Membership:             string(c.Membership),
		Outcome:                string(c.Outcome),
		Slots:                  toCharacterSlotsJSON(c.Slots),
		SlotCapacity:           c.SlotCapacity,
		SlotsAssigned:          c.SlotsAssigned,
		ReassignmentCooldownMs: journal.ReassignmentCooldownMs,
		ExpiresAtMs:            c.ExpiresAtMs,
	}
	if c.FreeSlotHolder != nil {
		resp.FreeSlotCharacter = &characterRefJSON{CharacterID: c.FreeSlotHolder.CharacterID, DisplayLabel: c.FreeSlotHolder.Label()}
	}
	if c.Confirmed {
		resp.Status = "confirmed"
		character, err := toCharacterJSON(*c.Character)
		if err != nil {
			s.logger.Printf("flip web: character connection: %v", err)
			writeError(w, http.StatusInternalServerError, "could not complete the character connection")
			return
		}
		resp.Character = character
	}
	writeJSON(w, http.StatusOK, resp)
}
