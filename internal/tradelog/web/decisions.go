package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// -- POST /api/decisions ------------------------------------------------
//
// handleDecisions records what the operator actually DID with a
// recommendation, as distinct from what the server suggested (`suggestions`,
// journaled by journalScoreRun). Change 7 of
// plans/done/2026_08_22-recommendation-query-layer.md: without this, /tune can only see the
// tool's own advice, never learn that the operator routinely skips a whole
// class of item, and nothing links a finished GE offer back to the run that
// suggested it -- so a prediction can only ever be guessed at from item id
// and rough timing, never actually joined to its outcome.
//
// Accepts exactly one decision per request: {run_id, item_id, action ("accept"
// or "skip"), buy, sell, qty, net_unit}. decided_at is NOT read from the
// body -- it is stamped here, at request receipt, via clock.Now(). The
// operator's click and this request's arrival are separated only by a
// same-machine HTTP round trip, so trusting the plugin's own clock would add
// a skew risk for no real gain in accuracy. offer_uuid is never set here; it
// starts NULL and is filled in later by BackfillDecisionOfferUUID once the
// resulting offer reaches a GE slot and is pushed via POST /api/offers (see
// that function's doc comment and handlePushOffers's call into it).
//
// This must never be the reason a recommendation stalls or disappears --
// the plugin's own FlipApiClient call is fire-and-forget for exactly that
// reason, and this handler mirrors that on the server side: it takes no
// slow lock (mu guards the live shortlist/tick state, not this table) and a
// failed write here -- a malformed body, or run_id never showing up in
// `runs` within InsertDecision's bounded wait -- only ever costs the
// improvement loop one data point, never the operator's own advice.
// @Summary      Record an operator accept/skip decision against a run's suggestion
// @Description  decided_at is stamped server-side at request receipt; offer_uuid is never set here.
// @Tags         decisions
// @Accept       json
// @Produce      json
// @Param        body  body      DecisionRequestDoc  true  "Decision"
// @Success      200   {object}  DecisionResultDoc
// @Failure      422   {object}  ErrorDetail  "missing/invalid field"
// @Failure      500   {object}  ErrorDetail  "could not record decision"
// @Failure      503   {object}  ErrorDetail "journal still opening or upgrading; see Retry-After"
// @Router       /api/decisions [post]
func (s *Server) handleDecisions(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	var payload map[string]any
	if err := dec.Decode(&payload); err != nil {
		status, detail := decodeErrorResponse(err, "body must be a JSON object")
		writeError(w, status, detail)
		return
	}

	runID, ok := requiredInt64(payload, "run_id")
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "run_id must be an integer")
		return
	}
	itemID, ok := requiredInt64(payload, "item_id")
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "item_id must be an integer")
		return
	}
	action, ok := payload["action"].(string)
	if !ok || (action != "accept" && action != "skip") {
		writeError(w, http.StatusUnprocessableEntity, `action must be "accept" or "skip"`)
		return
	}
	buy, ok := requiredInt64(payload, "buy")
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "buy must be an integer")
		return
	}
	sell, ok := requiredInt64(payload, "sell")
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "sell must be an integer")
		return
	}
	qty, ok := requiredInt64(payload, "qty")
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "qty must be an integer")
		return
	}
	netUnit, ok := requiredFloat64(payload, "net_unit")
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "net_unit must be a number")
		return
	}
	var decisionID *string
	if raw, present := payload["decision_id"]; present {
		v, ok := raw.(string)
		if !ok || len([]byte(v)) == 0 || len([]byte(v)) > 128 || !utf8.ValidString(v) || strings.TrimSpace(v) == "" {
			writeError(w, http.StatusUnprocessableEntity, "decision_id must be a nonblank UTF-8 string of at most 128 bytes")
			return
		}
		decisionID = &v
	}

	d := journal.Decision{
		DecidedAtMs: int64(clock.Now() * 1000),
		RunID:       runID,
		ItemID:      itemID,
		Action:      action,
		Buy:         buy,
		Sell:        sell,
		Qty:         qty,
		NetUnit:     netUnit,
		DecisionID:  decisionID,
	}
	j, err := s.journalHandle(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	recorded, err := j.InsertDecisionRecorded(d)
	if err != nil {
		if errors.Is(err, journal.ErrRunNotFound) {
			// See InsertDecision's doc comment: this run_id never gained a
			// `runs` row within the bounded wait, which only happens when
			// journalScoreRun's own write for that tick already failed (and
			// was itself logged and swallowed there). Nothing to correlate
			// this decision with either way -- log it distinctly and move
			// on, same non-fatal treatment.
			s.logger.Printf("flip web: decision dropped, run_id=%d never appeared: %v", runID, err)
		} else {
			s.logger.Printf("flip web: insert decision run_id=%d item_id=%d: %v", runID, itemID, err)
		}
		writeError(w, http.StatusInternalServerError, "could not record decision")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"recorded": recorded})
}

// requiredInt64 reads a required integer field off a json.Number-decoded
// payload (see handleDecisions's dec.UseNumber()). Rejects a bool
// masquerading as a number, and rejects a non-integer number (e.g. 1.5)
// rather than truncating it silently.
func requiredInt64(payload map[string]any, key string) (int64, bool) {
	raw, present := payload[key]
	if !present {
		return 0, false
	}
	if _, isBool := raw.(bool); isBool {
		return 0, false
	}
	num, ok := raw.(json.Number)
	if !ok {
		return 0, false
	}
	n, err := num.Int64()
	if err != nil {
		return 0, false
	}
	return n, true
}

// requiredFloat64 reads a required numeric field (net_unit is a fractional
// gold amount, unlike the integer fields above).
func requiredFloat64(payload map[string]any, key string) (float64, bool) {
	raw, present := payload[key]
	if !present {
		return 0, false
	}
	if _, isBool := raw.(bool); isBool {
		return 0, false
	}
	num, ok := raw.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := num.Float64()
	if err != nil {
		return 0, false
	}
	return f, true
}
