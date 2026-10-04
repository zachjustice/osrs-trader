package web

// slots.go is issue #122's GET /api/slots (plans/userlogin/contracts/api.md
// step 06): which Offers the server believes occupy each of the eight Grand
// Exchange slots. A verified Plugin with trades:read reads exactly its own
// Account's occupancy; the request carries no query and no body, so nothing
// the caller sends can select an owner or filter the answer.
//
// An Offer occupies its slot while it has that slot, has not departed and is
// not a duplicate. A terminal Offer nobody has collected still occupies. An
// empty list is an empty slot; more than one entry means a departure is
// missing, and the reading device is the one that can observe the slot and
// report it (a `departed` Observation).

import (
	"net/http"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// slotOccupancyJSON is one slot's entry; offers is always an array.
type slotOccupancyJSON struct {
	Slot   int                    `json:"slot"`
	Offers []journal.ParentRecord `json:"offers"`
}

// slotsResponse is the exact 200 body.
type slotsResponse struct {
	Slots []slotOccupancyJSON `json:"slots"`
}

// @Summary      Read Slot occupancy
// @Description  Plugin bearer, scope trades:read. No query parameters or body. Returns exactly eight entries ordered by slot 0 through 7, each listing the authenticated Account's Offers that occupy it as normalized Parents: those with that slot that have not departed and are not duplicates, oldest-established first. A terminal Offer that has not departed still occupies its slot. An empty `offers` list is an empty slot; more than one entry means departure evidence is missing, which the reading device can report with a `departed` Observation on POST /api/offer-observations.
// @Tags         offers
// @Produce      json
// @Security     PluginBearer
// @Success      200  {object}  SlotsResponseDoc
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Failure      503  {object}  errorBody "journal still opening or upgrading; see Retry-After"
// @Router       /api/slots [get]
func (s *Server) handleGetSlots(w http.ResponseWriter, r *http.Request) {
	j, ok := s.ownedJournal(w, r, "could not read slots")
	if !ok {
		return
	}
	if rejectQueryAndBody(w, r, "GET /api/slots") {
		return
	}
	occupants, err := j.Offers().SlotOccupants()
	if err != nil {
		s.logger.Printf("flip web: read slot occupancy: %v", err)
		writeError(w, http.StatusInternalServerError, "could not read slots")
		return
	}
	resp := slotsResponse{Slots: make([]slotOccupancyJSON, len(occupants))}
	for slot, offers := range occupants {
		entry := slotOccupancyJSON{Slot: slot, Offers: make([]journal.ParentRecord, len(offers))}
		for i, o := range offers {
			entry.Offers[i] = journal.ParentRecord{OfferRecord: o.OfferRecord, Origin: o.Origin}
		}
		resp.Slots[slot] = entry
	}
	writeJSON(w, http.StatusOK, resp)
}
