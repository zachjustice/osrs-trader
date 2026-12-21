package web

// characters_api.go is GET /api/characters: the Account's linked Characters
// with its Character slots, capacity and occupancy.
//
// The Account comes only from the Browser Principal, so another Account's
// Characters can never be named. The Character DTO is the one detection
// returns; it carries no external binding.

import (
	"net/http"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// characterSlotJSON is one Character slot the Account can assign now.
type characterSlotJSON struct {
	// Opaque; a reassignment names the slot it takes by this id.
	SlotID string `json:"slot_id" binding:"required"`
	Kind   string `json:"kind" binding:"required" enums:"free,purchased"`
	// The Character holding the slot now; null while it is open.
	CharacterID *string `json:"character_id" binding:"required"`
	// The current holder's display label; null while the slot is open.
	HolderLabel *string `json:"holder_label" binding:"required"`
	// The Character assigned the slot most recently, held now or released;
	// null for a slot never held. Giving the slot to anyone else is a
	// reassignment.
	LastCharacterID *string `json:"last_character_id" binding:"required"`
	// When the slot's running Reassignment cooldown ends; null while none runs.
	CooldownEndsAtMs *int64 `json:"cooldown_ends_at_ms" binding:"required"`
}

// charactersResponse is the exact 200 body. Characters and Slots are never
// null: an Account with none gets an empty list.
type charactersResponse struct {
	Characters []characterJSON `json:"characters" binding:"required"`
	// The free slot first, then purchased slots by creation. Retired slots
	// are left out until they are restored.
	Slots []characterSlotJSON `json:"slots" binding:"required"`
	// Every slot the Account can assign, the free slot included before its
	// first Character is linked.
	SlotCapacity int `json:"slot_capacity" binding:"required"`
	// How many of those slots hold a Character now.
	SlotsAssigned int `json:"slots_assigned" binding:"required"`
	// How long a purchased slot's Reassignment cooldown lasts once a switch
	// starts it, so a client can preview when it would end.
	ReassignmentCooldownMs int64 `json:"reassignment_cooldown_ms" binding:"required"`
}

func toCharacterSlotsJSON(slots []journal.CharacterSlot) []characterSlotJSON {
	out := make([]characterSlotJSON, 0, len(slots))
	for _, s := range slots {
		slot := characterSlotJSON{SlotID: s.SlotID, Kind: string(s.Kind), CooldownEndsAtMs: s.CooldownEndsAtMs}
		if s.CharacterID != "" {
			slot.CharacterID = &s.CharacterID
			slot.HolderLabel = &s.HolderLabel
		}
		if s.LastCharacterID != "" {
			slot.LastCharacterID = &s.LastCharacterID
		}
		out = append(out, slot)
	}
	return out
}

// @Summary      List the Account's Characters
// @Description  Verified Browser. No query or body. Returns every Character linked to the caller's Account, the Primary character first and then by link time, each as the Character DTO: its opaque id, display label (a neutral label until a name is observed), Primary flag, link time, last observed membership with the time it was observed (null while unknown), access state (active, or inactive as unassigned when a slot it could take now is open, cooldown when every open slot is a purchased slot another Character held last whose Reassignment cooldown still runs, or no_capacity when no slot is open), the kind of slot it holds (null when inactive) and its reassignment deadline (when the held slot's cooldown ends while active, when the earliest blocking purchased slot's cooldown ends while inactive; null otherwise). Each Character also carries access_decision, billing_notice and allowance from the shared advice policy. Also the Account's assignable slots -- the free slot first, then purchased slots by creation, each with its holder, its last holder and its running cooldown's end; retired slots are left out until restored -- the slot capacity, how many slots are assigned, and how long a cooldown lasts once a switch starts it. The Account is the caller's alone and the external account hash never appears. Every response is Cache-Control: no-store.
// @Tags         characters
// @Produce      json
// @Success      200  {object}  charactersResponse
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Security     BrowserSession
// @Router       /api/characters [get]
func (s *Server) handleListCharacters(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if rejectQueryAndBody(w, r, "GET /api/characters") {
		return
	}
	j, ok := s.ownedJournal(w, r, "could not list characters")
	if !ok {
		return
	}
	if !s.settleRenewalGrace(w, r, j, "could not list characters") {
		return
	}
	listed, err := j.Characters().List(r.Context(), nowMS())
	if err != nil {
		s.logger.Printf("flip web: list characters: %v", err)
		writeError(w, http.StatusInternalServerError, "could not list characters")
		return
	}
	response := charactersResponse{
		Characters:             make([]characterJSON, 0, len(listed.Characters)),
		Slots:                  toCharacterSlotsJSON(listed.Slots),
		SlotCapacity:           listed.SlotCapacity,
		SlotsAssigned:          listed.SlotsAssigned,
		ReassignmentCooldownMs: journal.ReassignmentCooldownMs,
	}
	for _, c := range listed.Characters {
		character, err := toCharacterJSON(c)
		if err != nil {
			s.logger.Printf("flip web: list characters: %v", err)
			writeError(w, http.StatusInternalServerError, "could not list characters")
			return
		}
		response.Characters = append(response.Characters, *character)
	}
	writeJSON(w, http.StatusOK, response)
}
