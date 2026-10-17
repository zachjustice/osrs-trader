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
// body beyond the explicit free-replacement choice. That choice names the
// Character the caller previewed on the free slot, as a precondition only:
// it is never a Character to link. The handle is never logged.

import (
	"bytes"
	"errors"
	"io"
	"net/http"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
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
	// While pending, what confirming now would do; once confirmed, what it did.
	Outcome string `json:"outcome" binding:"required" enums:"assigned,inactive"`
	// The linked Character once confirmed; null while pending.
	Character *characterJSON `json:"character" binding:"required"`
	// While pending and Inactive for lack of capacity, the Character holding
	// the free slot, which a free replacement would make Inactive; otherwise null.
	FreeSlotCharacter *characterRefJSON `json:"free_slot_character" binding:"required"`
	// The Account's slot capacity and occupancy now.
	SlotCapacity  int `json:"slot_capacity" binding:"required"`
	SlotsAssigned int `json:"slots_assigned" binding:"required"`
	// When the connection stops being usable.
	ExpiresAtMs int64 `json:"expires_at_ms" binding:"required"`
}

// characterRefJSON names a Character the way a preview shows it.
type characterRefJSON struct {
	CharacterID  string `json:"character_id" binding:"required"`
	DisplayLabel string `json:"display_label" binding:"required"`
}

// ConfirmConnectionRequestDoc is confirmation's optional body: the explicit
// free replacement.
type ConfirmConnectionRequestDoc struct {
	Choice string `json:"choice" binding:"required" enums:"free_replace"`
	// The free_slot_character the caller previewed. A precondition: another
	// holder at commit is 409 free_slot_changed.
	Replaces string `json:"replaces" binding:"required"`
}

const connectionUnavailableDetail = "This Character confirmation is not available. It may have expired or belong to " +
	"another Account. Log in to the Character in RuneLite again to start a new one."

// @Summary      Read a pending Character connection
// @Description  Verified Browser. No query or body. {handle} is the opaque connection_handle a detection returned to the Plugin. Returns the detected Character's display label and membership, and the capacity outcome: while pending, whether confirming now would assign an open Character slot ("assigned") or leave the Character linked and Inactive ("inactive"); once confirmed, what the confirmation did, with the linked Character. While confirming would leave it Inactive, free_slot_character names the Character holding the free slot, which a free replacement would make Inactive; it is null otherwise. Reading changes nothing. A handle that is unknown, malformed, expired (30 minutes after detection) or another Account's is 404 connection_unavailable, byte-identical in every case. A pending connection whose identity is already linked to the Account is 409 connection_conflict. The account hash never appears. Every response is Cache-Control: no-store.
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
	connection, err := j.Characters().Connection(r.Context(), handle, nowMS())
	s.writeConnection(w, connection, err)
}

// @Summary      Confirm a pending Character connection
// @Description  Verified Browser with CSRF. No query. The body is empty, or exactly {"choice": "free_replace", "replaces": string} (anything else is 422): the connection names the Character, and nothing in the request can name another -- "replaces" is the free_slot_character id the caller previewed, a precondition and never a Character to link. Links the Character the detection saw -- whatever that RuneLite window plays now -- then checks capacity again inside the same transaction: an open Character slot it can take without a reassignment (the free slot, or a purchased slot no Character has held) is assigned to it ("assigned"); otherwise, with the explicit free replacement, it takes the free slot and the Character holding it becomes Inactive, with no cooldown ("assigned") -- unless another Character than "replaces" holds it, which is 409 free_slot_changed and links nothing; otherwise it stays linked and Inactive ("inactive"), keeping its history. Of two confirmations racing for the last slot exactly one is assigned. The Primary character and every other assignment are unchanged. A retry of a completed confirmation answers its original outcome and links, assigns and starts nothing. Beyond free_slot_changed, refusals are those of GET /api/character-connections/{handle}: 404 connection_unavailable for an unknown, malformed, expired or foreign handle, and 409 connection_conflict when the identity is already linked by another connection. Every response is Cache-Control: no-store.
// @Tags         characters
// @Accept       json
// @Produce      json
// @Param        handle  path      string                       true   "Connection handle"
// @Param        body    body      ConfirmConnectionRequestDoc  false  "Explicit free replacement"
// @Success      200     {object}  characterConnectionResponse
// @Failure      401     {object}  errorBody
// @Failure      403     {object}  errorBody
// @Failure      404     {object}  errorBody
// @Failure      409     {object}  errorBody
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
	choice, replaces, ok := decodeConfirmChoice(w, r)
	if !ok {
		return
	}
	connection, err := j.Characters().ConfirmConnection(r.Context(), handle, choice, replaces, nowMS())
	s.writeConnection(w, connection, err)
}

// confirmChoiceMalformed names the one body confirmation accepts.
const confirmChoiceMalformed = `Body must be empty or exactly {"choice": "free_replace", "replaces": string}.`

// decodeConfirmChoice reads confirmation's optional body and returns the
// choice with the free slot's previewed holder. An empty body takes an open
// slot or leaves the Character Inactive; the only body is the explicit free
// replacement, whose holder is checked, never linked, so nothing in it can
// name the Character to link.
func decodeConfirmChoice(w http.ResponseWriter, r *http.Request) (journal.AssignmentChoice, string, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAssignmentBodyBytes))
	if err != nil {
		status, detail := decodeErrorResponse(err, confirmChoiceMalformed)
		writeError(w, status, detail)
		return "", "", false
	}
	if len(body) == 0 {
		return journal.AssignOpenSlot, "", true
	}
	var req ConfirmConnectionRequestDoc
	r.Body = io.NopCloser(bytes.NewReader(body))
	if !decodeExactJSONObject(w, r, maxAssignmentBodyBytes, confirmChoiceMalformed, &req) {
		return "", "", false
	}
	if journal.AssignmentChoice(req.Choice) != journal.AssignFreeReplacement || req.Replaces == "" {
		writeError(w, http.StatusUnprocessableEntity, confirmChoiceMalformed)
		return "", "", false
	}
	return journal.AssignFreeReplacement, req.Replaces, true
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
	case errors.Is(err, journal.ErrFreeSlotChanged):
		writeFreeSlotChanged(w)
		return
	case err != nil:
		s.logger.Printf("flip web: character connection: %v", err)
		writeError(w, http.StatusInternalServerError, "could not complete the character connection")
		return
	}
	resp := characterConnectionResponse{
		Status:        "pending",
		DisplayLabel:  c.Label(),
		Membership:    string(c.Membership),
		Outcome:       string(c.Outcome),
		SlotCapacity:  c.SlotCapacity,
		SlotsAssigned: c.SlotsAssigned,
		ExpiresAtMs:   c.ExpiresAtMs,
	}
	if c.FreeSlotHolder != nil {
		resp.FreeSlotCharacter = &characterRefJSON{CharacterID: c.FreeSlotHolder.CharacterID, DisplayLabel: c.FreeSlotHolder.Label()}
	}
	if c.Confirmed {
		resp.Status = "confirmed"
		resp.Character = toCharacterJSON(*c.Character)
	}
	writeJSON(w, http.StatusOK, resp)
}
