package web

// decisions.go is POST /api/decisions: one Account's accept or
// skip Decision about a Suggestion it was actually returned, safely retryable,
// with server-owned provenance.
//
// The Account comes only from the Principal the policy layer resolved (a
// verified Browser plus CSRF, or a Plugin holding decisions:write, which
// recommendations:read alone does not satisfy); the body names no owner,
// device or time. The Recommendation and Suggestion are resolved by that
// Account, recommendation_id and item_id inside journal.UserJournal.
// RecordDecision's one transaction, so an unknown Recommendation, another
// Account's, an item the Recommendation did not return and an item that was
// only ever Quoted are one indistinguishable 404. The submitted on-screen
// values are checked against the saved Suggestion by that method's
// compatibility rule and stored exactly as submitted. decision_id makes the
// write idempotent per Account: first valid use {recorded:true}, identical
// retry {recorded:false}, any changed payload 409. The decision time is the
// server's clock and the Linked device is the Principal's.

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// maxDecisionsBodyBytes caps a request: seven small fields and a decision id
// of at most 128 bytes, even fully escaped, are far below it.
const maxDecisionsBodyBytes = 8 << 10

const decisionsBodyMalformedDetail = "Body must be exactly one JSON object with decision_id, recommendation_id, " +
	"item_id, action, buy, sell, qty and net_unit, and no other fields."

// decisionResponse is the exact 200 body.
type decisionResponse struct {
	CharacterID string `json:"character_id,omitempty" binding:"required"`
	Recorded    bool   `json:"recorded" binding:"required"`
}

// @Summary      Record a Decision against a returned Suggestion
// @Description  Verified Browser with X-CSRF-Token, or a Plugin bearer token whose scope includes decisions:write (recommendations:read alone is 403 insufficient_scope; no CSRF for a Plugin; a request presenting both a cookie and a bearer token is 400). The Character comes from the path and is resolved inside the caller's Account before the query, any other path record or the body is read: an unknown Character and another Account's get the same 404 not_found. The response names it as character_id. The Account comes only from that credential: the body names no owner, device, time or other provenance. No query parameters. Content-Type must be application/json. The body is exactly decision_id (nonblank valid UTF-8, at most 128 bytes), recommendation_id and item_id (positive JSON safe integers), action ("accept" or "skip"), buy, sell and qty (nonnegative JSON safe integers) and net_unit (a finite number). An unknown, repeated, missing, null, wrongly typed, fractional, overflowing or non-finite value, or trailing JSON, is a 422 and records nothing. The Recommendation and Suggestion are resolved by the authenticated Account, recommendation_id and item_id: an unknown Recommendation, another Account's, an item that Recommendation did not return, and an item that was only Quoted are all the same 404 and reveal nothing. Compatibility rule: the submitted values must match the owned saved Suggestion -- buy and sell equal its buy and sell, qty is from 0 up to its qty (a smaller order is allowed, a larger one is not) and net_unit equals its net_unit -- otherwise 422. Accepted values are stored exactly as submitted, never rederived or replaced with current market data. decision_id is unique per Account: the first valid use inserts one row and answers {"recorded":true}; an identical retry (same recommendation_id, item_id, action, buy, sell, qty and net_unit) answers 200 {"recorded":false} and writes nothing; the same id with any changed value is 409 decision_id_reused and writes nothing. A failed write does not claim the id. The decision time is the server's clock at receipt, and a Plugin's Linked device is recorded from its credential. Another Account may use the same decision_id independently. New requests are limited per Account to 60 per minute (burst 60), shared by its Browser and Plugin sessions, counting every request that passes authorization including retries; a limited request is a 429 with Retry-After and records nothing. Every response is Cache-Control: no-store.
// @Tags         decisions
// @Accept       json
// @Produce      json
// @Security     BrowserSession
// @Security     PluginBearer
// @Param        character_id  path  string  true  "Opaque id of one of the caller's Characters"
// @Param        X-CSRF-Token  header  string              false  "Browser only: token issued by GET /api/auth/csrf. A Plugin bearer sends none."
// @Param        body          body    DecisionRequestDoc  true   "Decision"
// @Success      200   {object}  decisionResponse
// @Failure      400   {object}  errorBody
// @Failure      401   {object}  errorBody
// @Failure      403   {object}  errorBody
// @Failure      404   {object}  errorBody  "unknown or foreign Character, or no Suggestion with that recommendation_id and item_id for this Account"
// @Failure      409   {object}  errorBody  "the decision_id already recorded a different payload for this Account (code decision_id_reused); nothing is written"
// @Failure      413   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody  "more than 60 requests per minute for this Account; Retry-After gives the whole seconds to wait"
// @Failure      500   {object}  errorBody
// @Router       /api/characters/{character_id}/decisions [post]
func (s *Server) handleDecisions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	j, pf, ok := s.ownedPortfolio(w, r, "could not record decision")
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/decisions accepts no query parameters")
		return
	}
	if !hasJSONContentType(r) {
		writeError(w, http.StatusUnprocessableEntity, "Content-Type must be application/json.")
		return
	}
	if !s.takeDecisionBudget(w, j.UserID(), time.Now()) {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDecisionsBodyBytes))
	if err != nil {
		status, detail := decodeErrorResponse(err, decisionsBodyMalformedDetail)
		writeError(w, status, detail)
		return
	}
	d, detail, ok := decodeDecisionRequest(body)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, detail)
		return
	}

	// Server-owned provenance: the clock at receipt and the credential's
	// Linked device (none for a Browser).
	d.DecidedAtMs = nowMS()
	if info, isPlugin := pluginAuthFromContext(r.Context()); isPlugin {
		deviceID := info.DeviceID
		d.DeviceID = &deviceID
	}

	recorded, err := pf.RecordDecision(r.Context(), d)
	var valueErr *journal.DecisionValueError
	switch {
	case errors.Is(err, journal.ErrSuggestionNotFound):
		writeErrorCode(w, http.StatusNotFound, "not_found", "No such Suggestion.")
	case errors.As(err, &valueErr):
		writeError(w, http.StatusUnprocessableEntity,
			valueErr.Field+" "+valueErr.Reason+" for that recommendation_id and item_id.")
	case errors.Is(err, journal.ErrDecisionIDConflict):
		writeErrorCode(w, http.StatusConflict, "decision_id_reused",
			"This decision_id already recorded a different decision; use a new id for a new decision.")
	case err != nil:
		s.logRecommendationFailure("record decision", err)
		writeError(w, http.StatusInternalServerError, "could not record decision")
	default:
		writeJSON(w, http.StatusOK, decisionResponse{CharacterID: pf.CharacterID(), Recorded: recorded})
	}
}

// takeDecisionBudget charges the Account's decision allowance,
// answering 429 with Retry-After when it is spent. It runs after
// authorization and before any body or journal work, and counts retries.
func (s *Server) takeDecisionBudget(w http.ResponseWriter, userID auth.UserID, now time.Time) bool {
	if res := s.limits.decisions.Take(string(userID), now); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return false
	}
	return true
}

// decodeDecisionRequest validates body completely before anything personal
// is read, returning the 422 detail for the first violation. Only the fields
// the client may state are set on the Decision; provenance is the caller's.
func decodeDecisionRequest(body []byte) (journal.Decision, string, bool) {
	var d journal.Decision
	if !utf8.Valid(body) || !singleJSONValue(body) {
		return d, decisionsBodyMalformedDetail, false
	}
	var rawID, rawRec, rawItem, rawAction, rawBuy, rawSell, rawQty, rawNet json.RawMessage
	if err := decodeClosedObject(body, map[string]*json.RawMessage{
		"decision_id": &rawID, "recommendation_id": &rawRec, "item_id": &rawItem, "action": &rawAction,
		"buy": &rawBuy, "sell": &rawSell, "qty": &rawQty, "net_unit": &rawNet,
	}); err != nil {
		return d, decisionsBodyMalformedDetail, false
	}

	var id string
	if len(rawID) == 0 || rawID[0] != '"' || json.Unmarshal(rawID, &id) != nil ||
		len(id) == 0 || len(id) > 128 || strings.TrimSpace(id) == "" {
		return d, "decision_id is required and must be a nonblank UTF-8 string of at most 128 bytes.", false
	}
	d.DecisionID = &id

	for _, f := range []struct {
		name string
		raw  json.RawMessage
		min  int64
		dst  *int64
	}{
		{"recommendation_id", rawRec, 1, &d.RecommendationID},
		{"item_id", rawItem, 1, &d.ItemID},
		{"buy", rawBuy, 0, &d.Buy},
		{"sell", rawSell, 0, &d.Sell},
		{"qty", rawQty, 0, &d.Qty},
	} {
		n, ok := parseExactInt(f.raw)
		if !ok || n < f.min || n > journal.MaxSafeInteger {
			bound := "nonnegative"
			if f.min == 1 {
				bound = "positive"
			}
			return d, f.name + " is required and must be a " + bound + " integer no larger than 9007199254740991.", false
		}
		*f.dst = n
	}

	var action string
	if len(rawAction) == 0 || rawAction[0] != '"' || json.Unmarshal(rawAction, &action) != nil ||
		(action != "accept" && action != "skip") {
		return d, `action is required and must be "accept" or "skip".`, false
	}
	d.Action = action

	net, ok := parseFiniteNumber(rawNet)
	if !ok || math.IsNaN(net) || math.IsInf(net, 0) {
		return d, "net_unit is required and must be a finite number.", false
	}
	d.NetUnit = net
	return d, "", true
}
