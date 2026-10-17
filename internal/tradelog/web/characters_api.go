package web

// characters_api.go is GET /api/characters: the Account's linked Characters
// with its Character slot capacity and occupancy.
//
// The Account comes only from the Browser Principal, so another Account's
// Characters can never be named. The Character DTO is the one detection
// returns; it carries no external binding.

import "net/http"

// accountCharacterJSON is the Character DTO as the Account lists it: the
// detection DTO plus the slot's reassignment deadline, which the Plugin's
// contract does not carry yet.
type accountCharacterJSON struct {
	characterJSON
	// When the held slot may next be reassigned; null while there is no wait.
	ReassignmentDeadlineMs *int64 `json:"reassignment_deadline_ms" binding:"required"`
}

// charactersResponse is the exact 200 body. Characters is never null: an
// Account with none gets an empty list.
type charactersResponse struct {
	Characters []accountCharacterJSON `json:"characters" binding:"required"`
	// Every slot the Account can assign, the free slot included before its
	// first Character is linked.
	SlotCapacity int `json:"slot_capacity" binding:"required"`
	// How many of those slots hold a Character now.
	SlotsAssigned int `json:"slots_assigned" binding:"required"`
}

// @Summary      List the Account's Characters
// @Description  Verified Browser. No query or body. Returns every Character linked to the caller's Account, the Primary character first and then by link time, each as the Character DTO: its opaque id, display label (a neutral label until a name is observed), Primary flag, link time, last observed membership with the time it was observed (null while unknown), access state (active, or inactive as no_capacity or unassigned), the kind of slot it holds (null when inactive) and the reassignment deadline of that slot (null when there is none). Also the Account's slot capacity and how many slots are assigned. The Account is the caller's alone and the external account hash never appears. Every response is Cache-Control: no-store.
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
	listed, err := j.Characters().List(r.Context())
	if err != nil {
		s.logger.Printf("flip web: list characters: %v", err)
		writeError(w, http.StatusInternalServerError, "could not list characters")
		return
	}
	response := charactersResponse{
		Characters:    make([]accountCharacterJSON, 0, len(listed.Characters)),
		SlotCapacity:  listed.SlotCapacity,
		SlotsAssigned: listed.SlotsAssigned,
	}
	for _, c := range listed.Characters {
		response.Characters = append(response.Characters, accountCharacterJSON{
			characterJSON:          *toCharacterJSON(c),
			ReassignmentDeadlineMs: c.ReassignmentDeadlineMs,
		})
	}
	writeJSON(w, http.StatusOK, response)
}
