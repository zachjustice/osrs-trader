package web

// offers_api.go is issue #31 (T4)'s owned Offer ledger: the three step-03
// routes a verified Browser caller reaches through SecureHandler --
// GET /api/offers, GET /api/last-buy/{item_id} and
// PUT /api/overrides/{uuid} (plans/userlogin/contracts/api.md step 03).
//
// Every handler here resolves its journal through journalForPrincipal (see
// web.go), so the Account whose rows it touches is the one policy.go's
// PolicyVerifiedBrowser case authenticated -- never anything a caller could put in a path, query, header or body. The
// repositories underneath are Account-scoped by construction
// (journal.UserJournal), so there is no unscoped query for a handler here to
// write even by accident.
//
// Two orderings in this file are contract, not style:
//
//   - Authentication precedes ALL request parsing. The policy layer runs
//     before any handler, and each handler below resolves its Principal
//     (ownedJournal) as its very first statement -- ahead of the query
//     string, the body, and any path parameter. So a caller with no session
//     gets the same 401 whatever it sent, and learns nothing about whether an
//     item id or Offer UUID exists. This matters for the raw, policy-free
//     Handler() too, where no middleware would answer first.
//
//   - For the override write, the target is resolved in the CALLER's
//     Portfolio before the body is read at all. A UUID this Account does not
//     hold -- whether nobody holds it or another Account does -- gets the
//     same 404, with the same message, whatever the body contained. Validating
//     first would have made a malformed body answer 422 for a foreign UUID and
//     404 for a missing one, which is a membership oracle for another
//     operator's ledger.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// -- GET /api/offers ---------------------------------------------------------

// offerJSON is api.md step 03's Offer type: one ge_offers row of the
// caller's Portfolio flattened with its current override (null if none).
//
// The field set is exact and closed. Nullable columns are always PRESENT as
// null rather than omitted (no omitempty anywhere below), timestamps are the
// owned schema's millisecond columns under their `_ms` names, and there is
// no ownership field -- GET /api/me identifies whose ledger this is, so
// repeating a user id on every row would only invite a client to treat it as
// authority.
//
// Spent is the stored ge_offers.spent verbatim, including zero and null: it
// is what the RuneLite plugin observed actually leaving (or entering) the
// operator's gold, which is NOT price*qty_filled for a partially filled
// offer, an offer that filled under its typed price, or a pre-v2 row that
// predates the plugin sending it at all. Deriving it here would silently
// replace an observation with an estimate.
type offerJSON struct {
	UUID          string  `json:"uuid"`
	ItemID        int64   `json:"item_id"`
	ItemName      string  `json:"item_name"`
	IsBuy         bool    `json:"is_buy"`
	Price         int64   `json:"price"`
	QtyFilled     int64   `json:"qty_filled"`
	QtyTotal      int64   `json:"qty_total"`
	Slot          *int64  `json:"slot"`
	State         string  `json:"state"`
	CompletedAtMs *int64  `json:"completed_at_ms"`
	PostedAtMs    *int64  `json:"posted_at_ms"`
	ImportedAtMs  int64   `json:"imported_at_ms"`
	Spent         *int64  `json:"spent"`
	Override      *string `json:"override"`
}

// @Summary      List the caller's GE offers
// @Description  Verified Browser. The Character comes from the path and is resolved inside the caller's Account before the query, any other path record or the body is read: an unknown Character and another Account's get the same 404 not_found. The response names it as character_id. No query parameters or body. Returns the Character's ge_offers rows as offers, each with its current flip-classification override. An empty ledger is []. Timestamps are Unix milliseconds; `spent` is the stored observation, including zero and null.
// @Tags         offers
// @Produce      json
// @Security     BrowserSession
// @Param        character_id  path  string  true  "Opaque id of one of the caller's Characters"
// @Success      200  {object}  OffersResponseDoc
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      404  {object}  errorBody  "unknown or foreign Character (indistinguishable)"
// @Failure      422  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Router       /api/characters/{character_id}/offers [get]
func (s *Server) handleGetOffers(w http.ResponseWriter, r *http.Request) {
	_, pf, ok := s.ownedPortfolio(w, r, "could not read offers")
	if !ok {
		return
	}
	if rejectQueryAndBody(w, r, "GET /api/offers") {
		return
	}

	rows, err := pf.Offers().AllOffers()
	if err != nil {
		s.logger.Printf("flip web: list offers: %v", err)
		writeError(w, http.StatusInternalServerError, "could not read offers")
		return
	}
	overrideMap, err := pf.Overrides().AllOverrides()
	if err != nil {
		s.logger.Printf("flip web: list overrides: %v", err)
		writeError(w, http.StatusInternalServerError, "could not read offers")
		return
	}

	out := make([]offerJSON, 0, len(rows))
	for _, o := range rows {
		var override *string
		if v, ok := overrideMap[o.UUID]; ok {
			override = &v
		}
		out = append(out, offerJSON{
			UUID: o.UUID, ItemID: o.ItemID, ItemName: o.ItemName, IsBuy: o.IsBuy,
			Price: o.Price, QtyFilled: o.QtyFilled, QtyTotal: o.QtyTotal, Slot: o.Slot,
			State: o.State, CompletedAtMs: o.CompletedAtMs, PostedAtMs: o.PostedAtMs,
			ImportedAtMs: o.ImportedAtMs, Spent: o.Spent, Override: override,
		})
	}
	s.refreshLedgerSession(r, w)
	writeJSON(w, http.StatusOK, characterOffersResponse{CharacterID: pf.CharacterID(), Offers: out})
}

// characterOffersResponse is GET /api/characters/{character_id}/offers's
// exact body: the Character the ledger belongs to and its rows.
type characterOffersResponse struct {
	CharacterID string      `json:"character_id"`
	Offers      []offerJSON `json:"offers"`
}

// -- GET /api/last-buy/{item_id} ---------------------------------------------

// lastBuyResponse is api.md step 03's exact body: the echoed item id and a
// nullable price, nothing else.
type lastBuyResponse struct {
	CharacterID  string `json:"character_id,omitempty"`
	ItemID       int64  `json:"item_id"`
	LastBuyPrice *int64 `json:"last_buy_price"`
}

// @Summary      Get the caller's last recorded buy price for an item
// @Description  Verified Browser, or a Plugin bearer token whose scope includes trades:read (a missing scope is 403 insufficient_scope; a request presenting both a cookie and a bearer token is 400; a bearer request needs no CSRF token). The Character comes from the path and is resolved inside the caller's Account before the query, any other path record or the body is read: an unknown Character and another Account's get the same 404 not_found. The response names it as character_id. Positive integer item id; no query parameters or body. The price comes from the authenticated Account's own Portfolio: an item another Account bought, but this one never did, answers 200 with a null price -- never the other Account's number, and never a market quote.
// @Tags         offers
// @Produce      json
// @Security     BrowserSession
// @Security     PluginBearer
// @Param        character_id  path  string  true  "Opaque id of one of the caller's Characters"
// @Param        item_id  path      int  true  "Item id (positive integer)"
// @Success      200      {object}  LastBuyDoc
// @Failure      400      {object}  errorBody
// @Failure      401      {object}  errorBody
// @Failure      403      {object}  errorBody
// @Failure      404  {object}  errorBody  "unknown or foreign Character (indistinguishable)"
// @Failure      422      {object}  errorBody
// @Failure      500      {object}  errorBody
// @Router       /api/characters/{character_id}/last-buy/{item_id} [get]
func (s *Server) handleLastBuy(w http.ResponseWriter, r *http.Request) {
	_, pf, ok := s.ownedPortfolio(w, r, "could not read the last buy price")
	if !ok {
		return
	}
	if rejectQueryAndBody(w, r, "GET /api/last-buy/{item_id}") {
		return
	}
	// Parsed only after the caller is known to be authorized: an
	// unauthenticated request must not be able to tell a malformed item id
	// from a well-formed one.
	itemID, ok := positiveItemIDPathParam(r)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "item_id must be a positive integer")
		return
	}

	price, err := pf.Offers().LastBuyPrice(itemID)
	if err != nil {
		s.logger.Printf("flip web: last buy price: %v", err)
		writeError(w, http.StatusInternalServerError, "could not read the last buy price")
		return
	}
	s.refreshLedgerSession(r, w)
	writeJSON(w, http.StatusOK, lastBuyResponse{CharacterID: pf.CharacterID(), ItemID: itemID, LastBuyPrice: price})
}

// -- PUT /api/overrides/{uuid} ------------------------------------------------

// setOverrideRequest is the complete override body grammar: exactly one
// JSON object with exactly one field. UnmarshalJSON rejects unknown and
// duplicate fields, while DisallowUnknownFields retains the same rule at the
// outer decoder, so `user_id`, `owner` or any other attempt to supply
// authority is a 422 rather than a silently ignored extra key (api.md's common rule:
// "`user_id` or `device_id` in a body/query never supplies authority.
// Reject them on new write DTOs").
//
// Override is json.RawMessage rather than *string so the handler can tell
// apart the three cases a plain *string -- or even a *json.RawMessage --
// collapses into one: field absent (nil), field present and explicitly null
// ([]byte("null"), because encoding/json calls an Unmarshaler even for a
// null input), and field present with a value. Absent and null mean
// different things here: null CLEARS the override, absent is a malformed
// request.
type setOverrideRequest struct {
	Override json.RawMessage `json:"override"`
}

// UnmarshalJSON preserves the object grammar that encoding/json's usual
// struct decoding cannot: duplicate object members. The standard decoder
// silently keeps the final value for duplicate struct fields, but this DTO
// must contain exactly one `override` member. decodeClosedObject
// (errors.go) is the shared implementation of that closed-object grammar
// for every wire type whose fields must stay json.RawMessage -- it also
// preserves the absent-vs-explicit-null distinction this type depends on,
// since it decodes a present member with the same dec.Decode(dst) call this
// type's grammar always used.
func (r *setOverrideRequest) UnmarshalJSON(data []byte) error {
	r.Override = nil
	return decodeClosedObject(data, map[string]*json.RawMessage{
		"override": &r.Override,
	})
}

// setOverrideResponse is api.md step 03's exact body: the target UUID and
// the accepted nullable override, nothing else.
type setOverrideResponse struct {
	CharacterID string  `json:"character_id,omitempty"`
	UUID        string  `json:"uuid"`
	Override    *string `json:"override"`
}

// maxOverrideBodyBytes is a small per-route cap, exactly like
// maxLoginBodyBytes in auth.go: a route whose entire grammar is one short
// object must not let an oversized body reach decode. Over it, the 413 comes
// from decodeErrorResponse, never folded into a 422 "malformed JSON".
const maxOverrideBodyBytes = 4 << 10

// @Summary      Set or clear a flip-classification override on the caller's offer
// @Description  Verified Browser, requires X-CSRF-Token. The Character comes from the path and is resolved inside the caller's Account before the query, any other path record or the body is read: an unknown Character and another Account's get the same 404 not_found. The response names it as character_id. Nonempty Offer UUID path, no query parameters, body exactly {"override": "not_flip" | "force_flip" | null}. The target is resolved in the caller's own Portfolio BEFORE the body is read, so a UUID this Account does not hold answers the same 404 whether it is missing entirely or held by another Account -- including when the body is malformed. Unknown fields, wrong types, extra JSON values, and any attempt to name an owner are 422.
// @Tags         offers
// @Accept       json
// @Produce      json
// @Security     BrowserSession
// @Param        character_id  path  string  true  "Opaque id of one of the caller's Characters"
// @Param        uuid          path      string                 true  "Offer uuid"
// @Param        X-CSRF-Token  header    string                 true  "token issued by GET /api/auth/csrf"
// @Param        body          body      SetOverrideRequestDoc  true  "override: \"not_flip\" | \"force_flip\" | null"
// @Success      200   {object}  SetOverrideResultDoc
// @Failure      400   {object}  errorBody
// @Failure      401   {object}  errorBody
// @Failure      403   {object}  errorBody
// @Failure      404   {object}  errorBody  "unknown or foreign Character, or missing or foreign-owned offer (indistinguishable)"
// @Failure      413   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Router       /api/characters/{character_id}/overrides/{uuid} [put]
func (s *Server) handleSetOverride(w http.ResponseWriter, r *http.Request) {
	j, pf, ok := s.ownedPortfolio(w, r, "could not update the override")
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity,
			"PUT /api/overrides/{uuid} accepts no query parameters")
		return
	}
	// The shared authenticated-Account mutation limiter, keyed by the
	// Principal ownedJournal just proved exists -- the same registry logout
	// and session revocation share (limits.go).
	if res := s.limits.accountMuts.Take(string(j.UserID()), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	// api.md requires a nonempty UUID path, and net/http's {uuid} wildcard
	// is what enforces it: the pattern does not match an empty path segment,
	// so "/api/overrides/" never reaches this handler at all. There is
	// deliberately no empty-string branch here -- it would be unreachable,
	// and therefore untestable, code.
	uuid := r.PathValue("uuid")
	// The ownership gate, ahead of every byte of the body: see this file's
	// doc comment on why the order is part of the contract.
	owned, err := pf.Offers().OfferExists(uuid)
	if err != nil {
		s.logger.Printf("flip web: resolve offer for override: %v", err)
		writeError(w, http.StatusInternalServerError, "could not update the override")
		return
	}
	if !owned {
		writeErrorCode(w, http.StatusNotFound, "not_found", "Offer not found.")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxOverrideBodyBytes)
	override, status, detail := decodeOverrideBody(r)
	if status != 0 {
		writeError(w, status, detail)
		return
	}

	if err := pf.Overrides().SetOverride(uuid, override, nowMS()); err != nil {
		s.logger.Printf("flip web: set override: %v", err)
		writeError(w, http.StatusInternalServerError, "could not update the override")
		return
	}
	s.refreshLedgerSession(r, w)
	writeJSON(w, http.StatusOK, setOverrideResponse{CharacterID: pf.CharacterID(), UUID: uuid, Override: override})
}

// decodeOverrideBody reads and validates the one-field override body from an
// ALREADY-CAPPED r.Body (the handler installs the cap, so this function
// needs no ResponseWriter). status 0 means the body was accepted, and the
// returned override is then the value to store -- nil for an explicit null,
// which clears it. A nonzero status is the refusal to answer with.
//
// It is deliberately total about the body grammar: a missing field, an
// unknown or duplicate field, a non-string value, a string outside
// journal.ValidOverrides, and a second JSON value after the object are each
// a distinct 422, and a body over the cap is a 413.
func decodeOverrideBody(r *http.Request) (override *string, status int, detail string) {
	const malformed = `Body must be exactly {"override": "not_flip" | "force_flip" | null}.`
	var req setOverrideRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		status, detail := decodeErrorResponse(err, malformed)
		return nil, status, detail
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, http.StatusUnprocessableEntity, "Body must contain exactly one JSON object."
		}
		status, detail := decodeErrorResponse(err, "Body must contain exactly one JSON object.")
		return nil, status, detail
	}
	if len(req.Override) == 0 {
		return nil, http.StatusUnprocessableEntity, `Body must include "override".`
	}

	var raw any
	if err := json.Unmarshal(req.Override, &raw); err != nil {
		return nil, http.StatusUnprocessableEntity, malformed
	}
	if raw == nil {
		// Present and explicitly null: clear the override.
		return nil, 0, ""
	}
	value, isString := raw.(string)
	if !isString || !isValidOverrideValue(value) {
		return nil, http.StatusUnprocessableEntity, fmt.Sprintf(
			"Invalid override; expected one of %s or null.", validOverrideList())
	}
	return &value, 0, ""
}

// -- shared helpers -----------------------------------------------------------

// refreshLedgerSession advances a real Browser session's idle deadline before
// a successful ledger response. Raw Handler tests inject a Principal without
// sessionLoadMiddleware; they exercise handler behavior, not session lifecycle.
func (s *Server) refreshLedgerSession(r *http.Request, w http.ResponseWriter) {
	// A bearer request has no Browser session to advance.
	if _, plugin := pluginAuthFromContext(r.Context()); plugin || !sessionLoaded(r.Context()) {
		return
	}
	if err := s.commitSession(r.Context(), w); err != nil {
		s.logger.Printf("flip web: refresh session before ledger response: %v", err)
	}
}

// ownedJournal is the one place a personal handler obtains a repository --
// this file's Browser-only routes and, since issue #93, the Plugin-bearer
// offer-upload routes in web.go. It answers the request itself on failure --
// 401 when nothing authorized the request (unreachable through
// SecureHandler, see errNoPrincipal), a generic 500 otherwise -- so no
// handler below can proceed with a nil or wrongly-scoped handle.
// failureDetail is the route's own safe message; the underlying error goes
// to the log, never to the caller, since it can carry filesystem paths and
// SQL text.
func (s *Server) ownedJournal(w http.ResponseWriter, r *http.Request, failureDetail string) (*journal.UserJournal, bool) {
	j, err := s.journalForPrincipal(r.Context())
	if err != nil {
		if errors.Is(err, errNoPrincipal) {
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required",
				"Authentication is required.")
			return nil, false
		}
		s.logger.Printf("flip web: open owned journal: %v", err)
		writeError(w, http.StatusInternalServerError, failureDetail)
		return nil, false
	}
	return j, true
}

// ownedPortfolio is the single place HTTP derives a Portfolio from the
// caller: it resolves the owned Account via ownedJournal, then the Character
// the path names inside that Account, and returns the Account together with
// that Character's Portfolio. Handlers keep the Account for UserID(),
// rate-limit keys and Preferences(), and read trading records only through
// the Portfolio, so how a Portfolio is built from the request changes here and
// nowhere else.
//
// Every handler calls it before reading its query, path records or body, so a
// Character the Account does not own -- unknown, malformed or another
// Account's -- gets one byte-identical 404 whatever else the request carried.
func (s *Server) ownedPortfolio(w http.ResponseWriter, r *http.Request, failureDetail string) (*journal.UserJournal, *journal.Portfolio, bool) {
	if resolved, ok := r.Context().Value(resolvedPortfolioContextKey{}).(resolvedPortfolio); ok {
		return resolved.journal, resolved.portfolio, true
	}
	j, ok := s.ownedJournal(w, r, failureDetail)
	if !ok {
		return nil, nil, false
	}
	pf, err := j.CharacterPortfolio(r.Context(), r.PathValue("character_id"))
	if errors.Is(err, journal.ErrCharacterNotFound) {
		writeErrorCode(w, http.StatusNotFound, "not_found", "Character not found.")
		return nil, nil, false
	}
	if err != nil {
		s.logger.Printf("flip web: resolve character: %v", err)
		writeError(w, http.StatusInternalServerError, failureDetail)
		return nil, nil, false
	}
	return j, pf, true
}

// assignedAdvice refuses advice, fresh or replayed, to a Character without a
// current assignment. Only advice is gated: a linked Character keeps reading
// its Portfolio and delivering evidence after its assignment ends.
func (s *Server) assignedAdvice(w http.ResponseWriter, r *http.Request, j *journal.UserJournal, pf *journal.Portfolio) bool {
	assigned, err := j.Characters().HasAssignment(r.Context(), pf.CharacterID())
	if err != nil {
		s.logger.Printf("flip web: check character assignment: %v", err)
		writeError(w, http.StatusInternalServerError, "could not check Character access")
		return false
	}
	if !assigned {
		writeErrorCode(w, http.StatusForbidden, "character_inactive", "This Character needs an assignment to receive advice.")
		return false
	}
	return true
}

type resolvedPortfolioContextKey struct{}

type resolvedPortfolio struct {
	journal   *journal.UserJournal
	portfolio *journal.Portfolio
}

// withResolvedPortfolio runs after credential policy and before the body cap
// and CSRF check on Decisions and Recommendations. The handler reuses it through
// ownedPortfolio, so an unknown or foreign Character answers 404 before any
// request body is read.
func (s *Server) withResolvedPortfolio(failureDetail string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		j, pf, ok := s.ownedPortfolio(w, r, failureDetail)
		if !ok {
			return
		}
		ctx := context.WithValue(r.Context(), resolvedPortfolioContextKey{}, resolvedPortfolio{j, pf})
		next(w, r.WithContext(ctx))
	}
}

// isValidOverrideValue reports whether v is one of the override values the
// journal's own CHECK constraint allows (journal.ValidOverrides). Checked
// here as well as there so an invalid value is a 422 about the request
// rather than a 500 carrying repository error text.
func isValidOverrideValue(v string) bool {
	for _, o := range journal.ValidOverrides {
		if v == o {
			return true
		}
	}
	return false
}

// validOverrideList renders journal.ValidOverrides for an error detail --
// quoted and comma-separated, so the message names exactly what the caller
// may send.
func validOverrideList() string {
	quoted := make([]string, 0, len(journal.ValidOverrides))
	for _, o := range journal.ValidOverrides {
		quoted = append(quoted, strconv.Quote(o))
	}
	return strings.Join(quoted, ", ")
}

// positiveItemIDPathParam parses api.md's "positive integer path" item id.
// It is parseIntPathParam (web.go) plus the one thing this route's contract
// adds: strictly greater than zero. Delegating rather than re-parsing keeps
// the two agreeing about everything else -- no sign, no leading zeros, no
// trailing garbage -- so a future fix to that parsing reaches both.
func positiveItemIDPathParam(r *http.Request) (int64, bool) {
	n, ok := parseIntPathParam(r, "item_id")
	if !ok || n <= 0 {
		return 0, false
	}
	return n, true
}
