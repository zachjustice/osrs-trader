package web

// observations_upload.go is issue #121's POST /api/offer-observations: the
// authenticated, durably acknowledged Offer Observation batch
// (plans/userlogin/contracts/api.md step 06). A verified Plugin with
// offers:write posts exactly {batch_id, sent_at_ms, offers, observations};
// journal.Offers.MergeObservationBatch merges the Parents, stores each new
// Observation immutably, and merges the trusted ones, in one transaction.
// Only after it commits does this handler answer with the per-event results,
// so an acknowledged event is always one the journal retained.
//
// The envelope and every Parent are all-or-nothing: any fault is 422 and
// nothing is written. An Observation is judged on its own: a malformed one
// is a permanent per-event rejection that never stalls the rest of the
// batch. batch_id is echoed for correlation and nothing else -- idempotency
// lives on each event_id -- and sent_at_ms is transport metadata that never
// stands in for an observation's own time.
//
// A request no Plugin Principal authorized is refused outright.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"unicode/utf8"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

const (
	// maxObservationUploadObservations is api.md step 06's per-envelope cap;
	// the body and Parent caps are shared with POST /api/offers.
	maxObservationUploadObservations = 5000

	// maxEventIDBytes bounds event_id and batch_id; offer_uuid shares the
	// Parent uuid bound.
	maxEventIDBytes = 128
)

// Observation kinds. `departed` (issue #122) records that the Offer left its
// slot: it may omit qty_filled, takes any known state, and is never progress.
var validObservationKinds = map[string]bool{
	"posted": true, "fill_change": true, "snapshot": true, "terminal": true, "departed": true,
}

// observationBatchRequest is the closed four-member envelope. The arrays stay
// raw until their lengths are checked.
type observationBatchRequest struct {
	BatchID, SentAtMs, Offers, Observations json.RawMessage
}

func (r *observationBatchRequest) UnmarshalJSON(data []byte) error {
	*r = observationBatchRequest{}
	return decodeClosedObject(data, map[string]*json.RawMessage{
		"batch_id": &r.BatchID, "sent_at_ms": &r.SentAtMs,
		"offers": &r.Offers, "observations": &r.Observations,
	})
}

// eventResult is one entry of unresolved_events or rejected_events.
type eventResult struct {
	EventID string `json:"event_id"`
	Reason  string `json:"reason"`
}

// observationBatchResponse is the exact 200 body. Every array is non-null.
type observationBatchResponse struct {
	CharacterID          string        `json:"character_id,omitempty"`
	BatchID              string        `json:"batch_id"`
	AcknowledgedEventIDs []string      `json:"acknowledged_event_ids"`
	UnresolvedEvents     []eventResult `json:"unresolved_events"`
	RejectedEvents       []eventResult `json:"rejected_events"`
}

// observationDTO is one Observation. Its UnmarshalJSON is the whole
// per-event grammar; an error from it rejects that event alone.
type observationDTO struct{ journal.ObservationRecord }

func (o *observationDTO) UnmarshalJSON(data []byte) error {
	var eventID, offerUUID, seq, observed, filled, spent, state, kind json.RawMessage
	if err := decodeClosedObject(data, map[string]*json.RawMessage{
		"event_id": &eventID, "offer_uuid": &offerUUID, "offer_seq": &seq,
		"observed_at_ms": &observed, "qty_filled": &filled, "spent": &spent,
		"state": &state, "kind": &kind,
	}); err != nil {
		return err
	}
	var r journal.ObservationRecord
	var err error
	if r.EventID, err = boundedString(eventID, "event_id", maxEventIDBytes); err != nil {
		return err
	}
	if r.OfferUUID, err = boundedString(offerUUID, "offer_uuid", maxParentUUIDBytes); err != nil {
		return err
	}
	if r.Kind, err = requiredString(kind, "kind"); err != nil {
		return err
	}
	if !validObservationKinds[r.Kind] {
		return errors.New("kind must be posted, fill_change, snapshot, terminal or departed")
	}
	if r.State, err = requiredString(state, "state"); err != nil {
		return err
	}
	if !journal.IsOfferState(r.State) {
		return errors.New("state is not a known Offer state")
	}
	terminal := r.State != "BUYING" && r.State != "SELLING"
	switch {
	case r.Kind == "terminal" && !terminal:
		return errors.New("a terminal observation requires a terminal state")
	case (r.Kind == "posted" || r.Kind == "fill_change") && terminal:
		return fmt.Errorf("a %s observation requires an open state", r.Kind)
	}
	if r.OfferSeq, err = requiredInt(seq, "offer_seq"); err != nil {
		return err
	}
	if r.ObservedAtMs, err = requiredInt(observed, "observed_at_ms"); err != nil {
		return err
	}
	if r.Kind == "departed" && (len(filled) == 0 || isJSONNull(filled)) {
		r.QtyFilledAbsent = true
	} else if r.QtyFilled, err = requiredInt(filled, "qty_filled"); err != nil {
		return err
	}
	if r.Spent, err = nullableInt(spent, "spent", false); err != nil {
		return err
	}
	if r.OfferSeq < 0 || r.ObservedAtMs < 0 || r.QtyFilled < 0 || (r.Spent != nil && *r.Spent < 0) {
		return errors.New("offer_seq, observed_at_ms, qty_filled and spent must be non-negative")
	}
	o.ObservationRecord = r
	return nil
}

// boundedString is requiredString plus valid UTF-8 and a byte bound.
func boundedString(raw json.RawMessage, name string, maxBytes int) (string, error) {
	v, err := requiredString(raw, name)
	if err != nil {
		return "", err
	}
	if len(v) > maxBytes || !utf8.ValidString(v) {
		return "", fmt.Errorf("%s must be valid UTF-8 of at most %d bytes", name, maxBytes)
	}
	return v, nil
}

// rejectedEventID recovers a malformed Observation's event_id for its
// rejection entry, or "" when there is none to name.
func rejectedEventID(raw json.RawMessage) string {
	var probe struct {
		EventID json.RawMessage `json:"event_id"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return ""
	}
	var id string
	if json.Unmarshal(probe.EventID, &id) != nil {
		return ""
	}
	return id
}

// pendingObservation is one input Observation in input order: either decoded
// (index into the journal call) or already rejected by the grammar.
type pendingObservation struct {
	eventID  string
	index    int
	rejected string
}

// decodeObservationBatch parses the envelope, answering the request itself
// on any envelope or Parent fault.
func decodeObservationBatch(w http.ResponseWriter, r *http.Request) (batchID string, parents []journal.ParentRecord,
	records []journal.ObservationRecord, pending []pendingObservation, ok bool) {
	const malformed = `Body must be exactly {"batch_id", "sent_at_ms", "offers": [Parent, ...], "observations": [Observation, ...]}.`
	var req observationBatchRequest
	if !decodeExactJSONObject(w, r, maxOfferUploadBodyBytes, malformed, &req) {
		return "", nil, nil, nil, false
	}
	fail := func(detail string) (string, []journal.ParentRecord, []journal.ObservationRecord, []pendingObservation, bool) {
		writeError(w, http.StatusUnprocessableEntity, detail)
		return "", nil, nil, nil, false
	}
	batchID, err := boundedString(req.BatchID, "batch_id", maxEventIDBytes)
	if err != nil {
		return fail(err.Error())
	}
	sentAt, err := requiredInt(req.SentAtMs, "sent_at_ms")
	if err != nil || sentAt < 0 {
		return fail("sent_at_ms must be a non-negative integer")
	}
	var rawParents, rawObservations []json.RawMessage
	if len(req.Offers) == 0 || isJSONNull(req.Offers) || json.Unmarshal(req.Offers, &rawParents) != nil ||
		len(req.Observations) == 0 || isJSONNull(req.Observations) || json.Unmarshal(req.Observations, &rawObservations) != nil {
		return fail(malformed)
	}
	if len(rawParents) > maxOfferUploadParents {
		return fail(fmt.Sprintf("At most %d Parents may be uploaded at once.", maxOfferUploadParents))
	}
	if len(rawObservations) > maxObservationUploadObservations {
		return fail(fmt.Sprintf("At most %d Observations may be uploaded at once.", maxObservationUploadObservations))
	}
	parents = make([]journal.ParentRecord, 0, len(rawParents))
	for i, raw := range rawParents {
		var p parentDTO
		if err := json.Unmarshal(raw, &p); err != nil {
			return fail(fmt.Sprintf("offers[%d] is invalid: %v", i, err))
		}
		parents = append(parents, p.ParentRecord)
	}

	// Only the first occurrence of an event_id in one batch is considered;
	// later ones are suppressed, so each event_id gets exactly one result.
	seen := make(map[string]bool, len(rawObservations))
	for i, raw := range rawObservations {
		var o observationDTO
		if err := json.Unmarshal(raw, &o); err != nil {
			id := rejectedEventID(raw)
			if id != "" {
				if seen[id] {
					continue
				}
				seen[id] = true
			}
			pending = append(pending, pendingObservation{eventID: id,
				rejected: fmt.Sprintf("observations[%d] is invalid: %v", i, err)})
			continue
		}
		if seen[o.EventID] {
			continue
		}
		seen[o.EventID] = true
		pending = append(pending, pendingObservation{eventID: o.EventID, index: len(records)})
		records = append(records, o.ObservationRecord)
	}
	return batchID, parents, records, pending, true
}

// @Summary      Durably acknowledge an Offer Observation batch
// @Description  Plugin bearer, scope offers:write. The Character comes from the path and is resolved inside the caller's Account before the query, any other path record or the body is read: an unknown Character and another Account's get the same 404 not_found. The response names it as character_id. Body exactly {"batch_id", "sent_at_ms", "offers": Parent[], "observations": Observation[]} within 1 MiB, 1,000 Parents and 5,000 Observations, with no query parameters. A malformed envelope or Parent, an unknown or owner/device field, or an unsafe number is 422 with nothing written. Parents merge exactly as on POST /api/offers. Each Observation must name a Parent in the envelope or an Offer the Account already has; cumulative values are never additive. event_id is unique per Account and offer_seq per (Account, Linked device, Offer): an identical retry is acknowledged from the stored row, while changed content or device under a used event_id, or a used sequence under a new event_id, is rejected and nothing is overwritten. Results are returned only after one commit, in input order, one per event_id (later duplicates within a batch are suppressed). acknowledged_event_ids lists every retained event, including unresolved ones; unresolved_events repeats those with reason identity_mismatch, inconsistent_progress or ambiguous_duplicate (an event of an Offer that several adopted or posted Offers could duplicate) -- retained, but not counted. rejected_events are permanent, not stored, and must not be retried. batch_id is echoed for correlation only and sent_at_ms is never used as an observation time. 401, 403, 413, 422, 429 and 5xx carry no acknowledgements. Shares the per-device (36/min, burst 12) and per-Account (60/min) upload budgets with POST /api/offers. A counted buy Offer this upload first stores is attributed, in the same transaction, to the latest idea served to this Character for its item no later than its receipt and at most 24 hours earlier: that records one use in the idea's Usage window (even one that has ended) and allocates the Offer to it. Later fills, repeats, duplicates, Decisions in either order and other devices never count it again; an Offer the server held before the idea, or a paired duplicate, is never attributed.
// @Tags         offers
// @Accept       json
// @Produce      json
// @Security     PluginBearer
// @Param        character_id  path  string  true  "Opaque id of one of the caller's Characters"
// @Param        body  body      OfferObservationBatchRequestDoc  true  "Observation batch"
// @Success      200   {object}  OfferObservationBatchResponseDoc
// @Failure      401   {object}  errorBody
// @Failure      403   {object}  errorBody
// @Failure      404  {object}  errorBody  "unknown or foreign Character (indistinguishable)"
// @Failure      413   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Router       /api/characters/{character_id}/offer-observations [post]
func (s *Server) handleMergeObservations(w http.ResponseWriter, r *http.Request, info pluginAuthInfo) {
	j, pf, ok := s.ownedPortfolio(w, r, "could not store offer observations")
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/offer-observations accepts no query parameters")
		return
	}
	if !s.takeUploadBudget(w, string(j.UserID()), info.DeviceID) {
		return
	}
	batchID, parents, records, pending, ok := decodeObservationBatch(w, r)
	if !ok {
		return
	}

	result, err := pf.Offers().MergeObservationBatch(r.Context(),
		journal.ParentWriter{SessionID: info.SessionID, DeviceID: info.DeviceID}, parents, records, nowMS())
	if err != nil {
		if errors.Is(err, journal.ErrParentWriterRevoked) {
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
				"A valid Plugin bearer token is required.")
			return
		}
		s.logger.Printf("flip web: merge observation batch: %v", err)
		writeError(w, http.StatusInternalServerError, "could not store offer observations")
		return
	}

	// Committed. Everything below is best-effort follow-up that can never
	// turn a stored batch into a failed response.
	resp := observationBatchResponse{
		CharacterID:          pf.CharacterID(),
		BatchID:              batchID,
		AcknowledgedEventIDs: []string{},
		UnresolvedEvents:     []eventResult{},
		RejectedEvents:       []eventResult{},
	}
	for _, p := range pending {
		if p.rejected != "" {
			resp.RejectedEvents = append(resp.RejectedEvents, eventResult{EventID: p.eventID, Reason: p.rejected})
			continue
		}
		switch outcome := result.Outcomes[p.index]; outcome.Disposition {
		case journal.ObservationTrusted:
			resp.AcknowledgedEventIDs = append(resp.AcknowledgedEventIDs, p.eventID)
		case journal.ObservationUnresolved:
			resp.AcknowledgedEventIDs = append(resp.AcknowledgedEventIDs, p.eventID)
			resp.UnresolvedEvents = append(resp.UnresolvedEvents, eventResult{EventID: p.eventID, Reason: outcome.Reason})
		default:
			resp.RejectedEvents = append(resp.RejectedEvents, eventResult{EventID: p.eventID, Reason: outcome.Reason})
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
