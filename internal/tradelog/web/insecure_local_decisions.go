package web

// Local-mode POST /api/decisions: the shipped RuneLite Plugin's decision
// contract, frozen for the insecure loopback adapter (see insecure_local.go).
// It is a deliberate copy of the shared handleDecisions, which later #9 slices
// rewrite into the authenticated, personal contract; the two share no handler
// code path (including the field readers below), so changing one never changes
// the other. It must not be registered in routes() or reachable through
// SecureHandler, and it has no Swagger annotation because it is not part of the
// target API.
//
// TODO(#6,#9,#11): delete this file with the rest of the adapter.

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// handleLegacyDecisions records one operator accept/skip decision for the
// shipped Plugin: an optional decision_id, a server-stamped decision time (the
// body's own clock is never trusted), and the {recorded} response. The
// decision lands in the configured local Account's journal.
func (s *Server) handleLegacyDecisions(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	var payload map[string]any
	if err := dec.Decode(&payload); err != nil {
		status, detail := decodeErrorResponse(err, "body must be a JSON object")
		writeError(w, status, detail)
		return
	}

	runID, ok := legacyRequiredInt64(payload, "run_id")
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "run_id must be an integer")
		return
	}
	itemID, ok := legacyRequiredInt64(payload, "item_id")
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "item_id must be an integer")
		return
	}
	action, ok := payload["action"].(string)
	if !ok || (action != "accept" && action != "skip") {
		writeError(w, http.StatusUnprocessableEntity, `action must be "accept" or "skip"`)
		return
	}
	buy, ok := legacyRequiredInt64(payload, "buy")
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "buy must be an integer")
		return
	}
	sell, ok := legacyRequiredInt64(payload, "sell")
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "sell must be an integer")
		return
	}
	qty, ok := legacyRequiredInt64(payload, "qty")
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "qty must be an integer")
		return
	}
	netUnit, ok := legacyRequiredFloat64(payload, "net_unit")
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
		DecidedAtMs:      int64(clock.Now() * 1000),
		RecommendationID: runID,
		ItemID:           itemID,
		Action:           action,
		Buy:              buy,
		Sell:             sell,
		Qty:              qty,
		NetUnit:          netUnit,
		DecisionID:       decisionID,
	}
	j, err := s.journalHandle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	recorded, err := j.InsertDecisionRecorded(d)
	if err != nil {
		if errors.Is(err, journal.ErrRecommendationNotFound) {
			// See InsertDecision's doc comment: this run_id never gained a
			// `recommendations` row within the bounded wait, which only happens when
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

// legacyRequiredInt64 reads a required integer field off a json.Number-decoded
// payload (see handleLegacyDecisions's dec.UseNumber()). Rejects a bool
// masquerading as a number, and rejects a non-integer number (e.g. 1.5)
// rather than truncating it silently.
func legacyRequiredInt64(payload map[string]any, key string) (int64, bool) {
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

// legacyRequiredFloat64 reads a required numeric field (net_unit is a fractional
// gold amount, unlike the integer fields above).
func legacyRequiredFloat64(payload map[string]any, key string) (float64, bool) {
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
