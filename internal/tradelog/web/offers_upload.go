package web

// offers_upload.go is issue #120's POST /api/offers: the authenticated,
// normalized Parent upload (plans/userlogin/contracts/api.md step 06). A
// verified Plugin with offers:write posts exactly {offers: Parent[]}; each
// Parent is merged monotonically into the Account's Offer by
// journal.Offers.MergeParents, so the same set of Parents produces the same
// Offers whatever order or device they arrive from.
//
// The Account and Linked device that own a write are the Plugin Principal
// policy.go authorized -- never anything in the body, which carries no owner
// or device field and is refused if it tries. The loopback compatibility
// adapter's shipped `[{id,name,offer}]` shape is a different grammar served
// by handleLegacyPushOffers; it is reachable only when no Plugin Principal
// authorized the request (the raw Handler() behind InsecureLocalHandler),
// never through SecureHandler.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

const (
	// maxOfferUploadBodyBytes and maxOfferUploadParents are api.md step 06's
	// fixed upload limits.
	maxOfferUploadBodyBytes = 1 << 20
	maxOfferUploadParents   = 1000

	// maxOfferSlot is the highest GE slot index (slots are exactly 0-7).
	maxOfferSlot = 7

	// maxParentUUIDBytes and maxItemNameBytes are the Parent's text bounds.
	// Together they keep a Parent's JSON well inside the 4 KiB copy an
	// unresolved Observation retains (ge_offer_observations.submitted_parent).
	maxParentUUIDBytes = 128
	maxItemNameBytes   = 256

	// maxSafeInteger is the largest integer a JavaScript client can hold
	// exactly; every wire integer is bounded by it.
	maxSafeInteger = 1<<53 - 1
)

var validParentStates = map[string]bool{
	"BUYING": true, "SELLING": true, "BOUGHT": true, "SOLD": true,
	"CANCELLED_BUY": true, "CANCELLED_SELL": true,
}

// buyStates marks the states that belong to a buy Offer; every other valid
// state belongs to a sell.
var buyStates = map[string]bool{"BUYING": true, "BOUGHT": true, "CANCELLED_BUY": true}

var validParentOrigins = map[string]bool{"posted": true, "adopted": true, "imported": true}

// offerUploadRequest is the closed {offers} envelope. Offers stays raw until
// the array length is checked, so an oversized batch is refused before any
// Parent is parsed.
type offerUploadRequest struct {
	Offers json.RawMessage
}

func (r *offerUploadRequest) UnmarshalJSON(data []byte) error {
	r.Offers = nil
	return decodeClosedObject(data, map[string]*json.RawMessage{"offers": &r.Offers})
}

// offerUploadResponse is the exact 200 body.
type offerUploadResponse struct {
	Accepted   int `json:"accepted"`
	Unresolved int `json:"unresolved"`
}

// parentDTO is one normalized Parent. UnmarshalJSON is the whole grammar:
// every field but `spent` must be present (the three nullable ones as an
// explicit null), unknown and duplicate members are refused, and every value
// has exactly its documented type.
type parentDTO struct{ journal.ParentRecord }

func (p *parentDTO) UnmarshalJSON(data []byte) error {
	var uuid, origin, itemName, state, isBuy, price, itemID json.RawMessage
	var qtyFilled, qtyTotal, slot, completed, posted, spent json.RawMessage
	if err := decodeClosedObject(data, map[string]*json.RawMessage{
		"uuid": &uuid, "origin": &origin, "item_id": &itemID, "item_name": &itemName,
		"is_buy": &isBuy, "price": &price, "qty_filled": &qtyFilled, "qty_total": &qtyTotal,
		"slot": &slot, "state": &state, "completed_at_ms": &completed,
		"posted_at_ms": &posted, "spent": &spent,
	}); err != nil {
		return err
	}
	var r journal.ParentRecord
	var err error
	if r.UUID, err = boundedString(uuid, "uuid", maxParentUUIDBytes); err != nil {
		return err
	}
	if r.Origin, err = requiredString(origin, "origin"); err != nil {
		return err
	}
	if !validParentOrigins[r.Origin] {
		return errors.New("origin must be posted, adopted or imported")
	}
	if r.ItemID, err = requiredInt(itemID, "item_id"); err != nil {
		return err
	}
	if r.ItemID <= 0 {
		return errors.New("item_id must be positive")
	}
	if r.ItemName, err = boundedString(itemName, "item_name", maxItemNameBytes); err != nil {
		return err
	}
	if r.IsBuy, err = requiredBool(isBuy, "is_buy"); err != nil {
		return err
	}
	if r.Price, err = requiredInt(price, "price"); err != nil {
		return err
	}
	if r.QtyFilled, err = requiredInt(qtyFilled, "qty_filled"); err != nil {
		return err
	}
	if r.QtyTotal, err = requiredInt(qtyTotal, "qty_total"); err != nil {
		return err
	}
	if r.Price < 0 || r.QtyFilled < 0 || r.QtyTotal <= 0 || r.QtyFilled > r.QtyTotal {
		return errors.New("require price >= 0 and 0 <= qty_filled <= qty_total with qty_total > 0")
	}
	if r.State, err = requiredString(state, "state"); err != nil {
		return err
	}
	if !validParentStates[r.State] {
		return errors.New("state is not a known Offer state")
	}
	if r.IsBuy != buyStates[r.State] {
		return errors.New("state must match is_buy: BUYING, BOUGHT or CANCELLED_BUY for a buy, SELLING, SOLD or CANCELLED_SELL for a sell")
	}
	if r.Slot, err = nullableInt(slot, "slot", true); err != nil {
		return err
	}
	if r.Slot != nil && (*r.Slot < 0 || *r.Slot > maxOfferSlot) {
		return errors.New("slot must be 0-7 or null")
	}
	if r.CompletedAtMs, err = nullableInt(completed, "completed_at_ms", true); err != nil {
		return err
	}
	if r.PostedAtMs, err = nullableInt(posted, "posted_at_ms", true); err != nil {
		return err
	}
	if r.Spent, err = nullableInt(spent, "spent", false); err != nil {
		return err
	}
	for name, v := range map[string]*int64{
		"completed_at_ms": r.CompletedAtMs, "posted_at_ms": r.PostedAtMs, "spent": r.Spent,
	} {
		if v != nil && *v < 0 {
			return fmt.Errorf("%s must be non-negative or null", name)
		}
	}
	p.ParentRecord = r
	return nil
}

func isJSONNull(raw json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }

func requiredString(raw json.RawMessage, name string) (string, error) {
	var v string
	if len(raw) == 0 || isJSONNull(raw) || json.Unmarshal(raw, &v) != nil || v == "" {
		return "", fmt.Errorf("%s must be a non-empty string", name)
	}
	return v, nil
}

func requiredInt(raw json.RawMessage, name string) (int64, error) {
	var v int64
	if len(raw) == 0 || isJSONNull(raw) || json.Unmarshal(raw, &v) != nil || v > maxSafeInteger || v < -maxSafeInteger {
		return 0, fmt.Errorf("%s must be a safe integer", name)
	}
	return v, nil
}

func requiredBool(raw json.RawMessage, name string) (bool, error) {
	var v bool
	if len(raw) == 0 || isJSONNull(raw) || json.Unmarshal(raw, &v) != nil {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	return v, nil
}

// nullableInt accepts an integer or null; an absent member is allowed only
// when the field is optional.
func nullableInt(raw json.RawMessage, name string, required bool) (*int64, error) {
	if len(raw) == 0 {
		if required {
			return nil, fmt.Errorf("%s is required (integer or null)", name)
		}
		return nil, nil
	}
	if isJSONNull(raw) {
		return nil, nil
	}
	var v int64
	if err := json.Unmarshal(raw, &v); err != nil || v > maxSafeInteger || v < -maxSafeInteger {
		return nil, fmt.Errorf("%s must be a safe integer or null", name)
	}
	return &v, nil
}

// decodeOfferUpload parses the envelope into Parents, answering the request
// itself on failure.
func decodeOfferUpload(w http.ResponseWriter, r *http.Request) ([]journal.ParentRecord, bool) {
	const malformed = `Body must be exactly {"offers": [Parent, ...]} using the normalized Parent fields.`
	var req offerUploadRequest
	if !decodeExactJSONObject(w, r, maxOfferUploadBodyBytes, malformed, &req) {
		return nil, false
	}
	var raws []json.RawMessage
	if len(req.Offers) == 0 || isJSONNull(req.Offers) || json.Unmarshal(req.Offers, &raws) != nil {
		writeError(w, http.StatusUnprocessableEntity, malformed)
		return nil, false
	}
	if len(raws) > maxOfferUploadParents {
		writeError(w, http.StatusUnprocessableEntity,
			fmt.Sprintf("At most %d Parents may be uploaded at once.", maxOfferUploadParents))
		return nil, false
	}
	parents := make([]journal.ParentRecord, 0, len(raws))
	for i, raw := range raws {
		var p parentDTO
		if err := json.Unmarshal(raw, &p); err != nil {
			writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("offers[%d] is invalid: %v", i, err))
			return nil, false
		}
		parents = append(parents, p.ParentRecord)
	}
	return parents, true
}

// takeUploadBudget charges one upload against the per-device and
// per-Account buckets shared by both Offer upload routes, answering 429 with
// Retry-After when either refuses.
func (s *Server) takeUploadBudget(w http.ResponseWriter, userID, deviceID string) bool {
	now := time.Now()
	if res := s.limits.uploadDevice.Take(userID+"/"+deviceID, now); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return false
	}
	if res := s.limits.uploadAccount.Take(userID, now); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return false
	}
	return true
}

// handlePushOffers serves POST /api/offers. A request a Plugin Principal
// authorized gets the strict normalized grammar; one with no Plugin
// Principal (only the loopback adapter's raw Handler) gets the shipped
// Plugin format.
func (s *Server) handlePushOffers(w http.ResponseWriter, r *http.Request) {
	info, ok := pluginAuthFromContext(r.Context())
	if !ok {
		s.handleLegacyPushOffers(w, r)
		return
	}
	s.handleMergeParents(w, r, info)
}

// @Summary      Merge normalized Parent Offers
// @Description  Plugin bearer, scope offers:write. Body exactly {"offers": Parent[]} with at most 1,000 Parents and 1 MiB; abbreviated arrays, aliases, owner or device fields, unknown fields, query parameters and invalid numbers are 422 with nothing written. Each Parent merges monotonically into the Account's Offer: item, side, price and total quantity are fixed on first establishment, slot once from null, and origin is kept from first establishment without being compared; fill and spend take their furthest value; state moves open to terminal at most once; posted_at_ms and completed_at_ms keep their earliest non-null value. A Parent behind current state is accepted with no effect. A Parent that contradicts fixed identity or a terminal outcome changes nothing and is counted in `unresolved`. A Parent that first establishes an Offer is paired with an Offer on the other side of the adopted/non-adopted line when exactly one has the same slot and fixed identity, is unpaired, has non-adopted progress at or behind the adopted side's first progress, and was not reported departed by its posting device: the new Offer is then a retained duplicate excluded from occupancy, matching and totals, and its later evidence also advances the counted Offer. Several candidates make it an ambiguous duplicate, whose Observations stay unresolved. `accepted` counts the Parents merged or acknowledged as no-ops. Shares the per-device (12/min, burst 4) and per-Account (60/min) upload budgets with POST /api/offer-observations.
// @Tags         offers
// @Accept       json
// @Produce      json
// @Security     PluginBearer
// @Param        body  body      OfferUploadRequestDoc  true  "Normalized Parent Offers"
// @Success      200   {object}  PushOffersResultDoc
// @Failure      401   {object}  errorBody
// @Failure      403   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Router       /api/offers [post]
func (s *Server) handleMergeParents(w http.ResponseWriter, r *http.Request, info pluginAuthInfo) {
	j, ok := s.ownedJournal(w, r, "could not store offers")
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/offers accepts no query parameters")
		return
	}
	if !s.takeUploadBudget(w, string(j.UserID()), info.DeviceID) {
		return
	}
	parents, ok := decodeOfferUpload(w, r)
	if !ok {
		return
	}

	result, err := j.Offers().MergeParents(r.Context(),
		journal.ParentWriter{SessionID: info.SessionID, DeviceID: info.DeviceID}, parents, nowMS())
	if err != nil {
		if errors.Is(err, journal.ErrParentWriterRevoked) {
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
				"A valid Plugin bearer token is required.")
			return
		}
		s.logger.Printf("flip web: merge parents: %v", err)
		writeError(w, http.StatusInternalServerError, "could not store offers")
		return
	}

	// Committed. Everything below is best-effort follow-up that can never
	// turn a stored upload into a failed response.
	if result.Accepted > 0 {
		s.refreshLiveBudget()
	}
	records := make([]journal.OfferRecord, 0, len(parents))
	for i, p := range parents {
		if result.Reasons[i] == "" {
			records = append(records, p.OfferRecord)
		}
	}
	s.backfillDecisionOfferUUIDs(j, records)
	writeJSON(w, http.StatusOK, offerUploadResponse{Accepted: result.Accepted, Unresolved: result.Unresolved})
}
