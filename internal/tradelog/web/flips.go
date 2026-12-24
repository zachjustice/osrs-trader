package web

// flips.go is the derived history: the three reads a
// verified Browser caller reaches through SecureHandler -- GET /api/flips
// (realized Flips), GET /api/timeseries (daily cashflow) and
// GET /api/top-items (per-item ranking) -- each derived ONLY from the
// caller's own Portfolio.
//
// The ownership rule is the whole of this file's job, and its order matters:
//
//   - The Principal is resolved first (ownedJournal), ahead of the query
//     string and any body, exactly like offers_api.go: an unauthenticated
//     caller gets the same 401 whatever it sent.
//   - The caller's counted Offers AND both override classifications are read
//     through that one Account-scoped repository BEFORE FIFO matching runs.
//     matching.MatchOffers is pure -- it pairs whatever ledger it is handed
//     -- so the guarantee that one Account's buy is never matched against
//     another's sell lives entirely in which rows reach it.
//   - Matching always runs over the Account's FULL history; the item and
//     time filters apply only to its derived results. A sell inside the
//     requested interval therefore keeps the FIFO cost basis of a buy
//     outside it.
//
// The three reads share one query grammar (parseHistoryQuery): optional
// start_ms and end_ms, each a nonnegative JavaScript-safe integer, with
// start_ms <= end_ms when both are present, applied as the half-open
// [start_ms, end_ms) to every dated event (matching.InInterval); GET
// /api/flips additionally takes an exact item name, and GET /api/timeseries
// a required tz. Nothing else -- not the retired seconds-granularity
// start/end, not an owner -- is accepted. None of them writes a personal row
// or touches the market cache.
//
// Days are the request's, never the server's: GET /api/timeseries buckets
// and zero-fills in the IANA zone named by tz, validated by the same rule as
// display.timezone, and the server neither defaults a zone nor remembers one
// between requests. The client picks it (the Account's display.timezone, or
// its own browser's zone until that loads). /api/flips and /api/top-items
// only filter by instant and never bucket, so they take no zone.
import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/tradelog/matching"
)

// maxTimeseriesDays is GET /api/timeseries' fixed dense-response budget:
// the most calendar days one complete, zero-filled series may hold
// (about 27 years; well under a megabyte of JSON). It is an internal
// response bound, not an operator setting or a query knob. A request whose
// complete series would exceed it -- or reach past year 9999, which
// YYYY-MM-DD cannot spell -- is answered 503 timeseries_too_large, checked
// from the window's endpoints before any per-day work, and never as a
// silently truncated 200.
const maxTimeseriesDays = 10_000

// historyQuery is the validated query of one derived-history read. A nil
// field was omitted: unbounded for a bound, unfiltered for item. loc is set
// only when the route takes (and so requires) a tz.
type historyQuery struct {
	item    *string
	startMs *int64
	endMs   *int64
	loc     *time.Location
}

// historyParams says which parameters beyond start_ms and end_ms a route
// takes: item (an optional filter) and tz (required).
type historyParams struct {
	item, tz bool
}

// parseHistoryQuery validates the whole request before anything personal is
// read, returning the 422 detail for the first violation: no body; only
// start_ms, end_ms and the route's extra parameters, each at most once; each
// bound a canonical decimal integer from 0 to 9007199254740991; start_ms <=
// end_ms when both are present; a nonempty item; and, when the route takes
// tz, one IANA zone name (loadHistoryTimezone: not "Local", not an
// offset).
func parseHistoryQuery(r *http.Request, route string, params historyParams) (historyQuery, string, bool) {
	var q historyQuery
	optional := "start_ms and end_ms"
	if params.item {
		optional = "item, start_ms and end_ms"
	}
	required := ""
	if params.tz {
		required = ", and requires tz"
	}
	unsupported := fmt.Sprintf("%s accepts only the optional %s query parameters, each at most once%s.", route, optional, required)
	if requestHasBody(r) {
		return q, route + " accepts no request body.", false
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return q, unsupported, false
	}
	for name, values := range query {
		known := name == "start_ms" || name == "end_ms" || (params.item && name == "item") || (params.tz && name == "tz")
		if !known || len(values) != 1 {
			return q, unsupported, false
		}
	}
	if params.tz {
		values, present := query["tz"]
		if !present {
			return q, unsupported, false
		}
		loc, err := loadHistoryTimezone(values[0])
		if err != nil {
			return q, "tz must be an IANA time zone name such as America/New_York (not an offset, and not Local).", false
		}
		q.loc = loc
	}
	for _, bound := range []struct {
		name string
		dst  **int64
	}{{"start_ms", &q.startMs}, {"end_ms", &q.endMs}} {
		values, present := query[bound.name]
		if !present {
			continue
		}
		n, ok := parseCanonicalInt(values[0])
		if !ok || n < 0 || n > journal.MaxSafeInteger {
			return q, bound.name + " must be an integer from 0 to 9007199254740991 (Unix milliseconds).", false
		}
		*bound.dst = &n
	}
	if q.startMs != nil && q.endMs != nil && *q.startMs > *q.endMs {
		return q, "start_ms must not be greater than end_ms.", false
	}
	if values, present := query["item"]; present {
		if values[0] == "" {
			return q, "item must be a nonempty exact item name.", false
		}
		item := values[0]
		q.item = &item
	}
	return q, "", true
}

type historyResult struct {
	matching.MatchResult
	held []journal.HeldPurchase
}

// matchHistoryOffers applies one conversion and classification to both
// Account-scoped evidence sources so their matched money cannot diverge.
func matchHistoryOffers(rows []journal.Offer, overrideMap map[string]string, taxRules matching.TaxRules) matching.MatchResult {
	offers := make([]matching.OfferRow, 0, len(rows))
	for _, o := range rows {
		offers = append(offers, matching.OfferRow{
			UUID: o.UUID, ItemID: int(o.ItemID), ItemName: o.ItemName, IsBuy: o.IsBuy,
			Price: o.Price, QtyFilled: o.QtyFilled, State: o.State,
			CompletedAtMs: o.CompletedAtMs, PostedAtMs: o.PostedAtMs, Spent: o.Spent,
		})
	}
	return matching.MatchWithOverrides(offers, overrideMap, taxRules)
}

// ownedHistory is the shared front half of all three handlers: the
// Principal and its Character, then the query, then that Portfolio's matched
// history. It answers the request itself on any failure.
func (s *Server) ownedHistory(w http.ResponseWriter, r *http.Request, route string, params historyParams) (*journal.Portfolio, historyQuery, historyResult, bool) {
	const failure = "could not read trade history"
	_, pf, ok := s.ownedPortfolio(w, r, failure)
	if !ok {
		return nil, historyQuery{}, historyResult{}, false
	}
	q, detail, ok := parseHistoryQuery(r, route, params)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, detail)
		return nil, historyQuery{}, historyResult{}, false
	}
	_, plugin := pluginAuthFromContext(r.Context())
	includeHeld := plugin && params.item && q.item == nil && q.startMs == nil && q.endMs == nil
	evidence, err := pf.ReadHistory(r.Context(), includeHeld)
	if err != nil {
		s.logger.Printf("flip web: read trade history: %v", err)
		writeError(w, http.StatusInternalServerError, failure)
		return nil, historyQuery{}, historyResult{}, false
	}
	result := historyResult{MatchResult: matchHistoryOffers(evidence.Offers, evidence.Overrides, s.taxRules)}
	if includeHeld {
		matched := map[string]int64{}
		for _, l := range result.Lots {
			matched[l.BuyUUID] += l.Qty
			matched[l.SellUUID] += l.Qty
		}
		result.held = evidence.HeldPurchases(matched)
	}
	return pf, q, result, true
}

// heldBuy reports one outstanding purchase. Bought includes the part
// already sold. Cost belongs only to the remaining units.
type heldBuy struct {
	ItemID     int64  `json:"item_id" binding:"required"`
	Name       string `json:"item_name" binding:"required"`
	Bought     int64  `json:"bought" binding:"required"`
	Remaining  int64  `json:"remaining" binding:"required"`
	Cost       *int64 `json:"cost" binding:"required" extensions:"x-nullable"`
	BoughtAtMs *int64 `json:"bought_at_ms" binding:"required" extensions:"x-nullable"`
}

func outstanding(purchases []journal.HeldPurchase) []heldBuy {
	out := make([]heldBuy, 0, len(purchases))
	for _, p := range purchases {
		o := p.Buy
		at := o.CompletedAtMs
		if at == nil {
			at = o.PostedAtMs
		}
		h := heldBuy{ItemID: o.ItemID, Name: o.ItemName, Bought: o.QtyFilled, Remaining: p.Remaining, BoughtAtMs: at}
		if o.QtyFilled >= p.Remaining && o.Spent != nil && *o.Spent > 0 {
			cost := (matching.Fill{Qty: o.QtyFilled, Price: o.Price, Spent: o.Spent}).RemainingCost(p.Remaining)
			h.Cost = &cost
		}
		out = append(out, h)
	}
	return out
}

// flipsResponse is GET /api/flips's exact body: the Character the Flips
// belong to and their summary.
type flipsResponse struct {
	HeldBuys    *[]heldBuy `json:"held_buys,omitempty"`
	CharacterID string     `json:"character_id,omitempty"`
	matching.SummaryResult
}

// timeseriesResponse is GET /api/timeseries's exact body: the Character the
// series belongs to and the series.
type timeseriesResponse struct {
	CharacterID string `json:"character_id,omitempty"`
	matching.Timeseries
}

// -- GET /api/flips -----------------------------------------------------

// @Summary      List the caller's realized Flips
// @Description  Verified Browser, or a Plugin bearer token whose scope includes trades:read (a missing scope is 403 insufficient_scope; a request presenting both a cookie and a bearer token is 400; a bearer request needs no CSRF token). The Character comes from the path and is resolved inside the caller's Account before the query, any other path record or the body is read: an unknown Character and another Account's get the same 404 not_found. The response names it as character_id. Every lot is FIFO-matched from the authenticated Account's own Offers and overrides only -- over its full history, so a sell inside the range keeps the cost basis of an earlier buy outside it -- and only then filtered. Optional start_ms and end_ms are Unix milliseconds, each a canonical integer from 0 to 9007199254740991, applied to each lot's sell_completed_at_ms as the half-open [start_ms, end_ms): an omitted bound is unbounded, start_ms must not exceed end_ms, and equal bounds select nothing. Optional item selects only lots whose item_name equals it exactly (no case folding, trimming, substring or item-id lookup); an empty item is invalid. Any other query parameter (including the retired start and end), a repeated parameter, or a request body is 422. Items are ordered by profit descending; empty lists are []. Lot timestamps are Unix milliseconds and always present: buy_posted_at_ms is null when the buy's posted time is unknown, standing_ms (buy posted to sell completed) is null then or when it would be negative, and buy_completed_at_ms is nullable -- a force_flip buy with no recorded completion reports the posted time FIFO ordered it by. buy_price and sell_price are the realized per-unit fill prices (spent / filled, rounded) and tax is the per-unit GE tax at sell_price times qty. The response is Cache-Control: no-store.
// @Description  Unfiltered Plugin reads also include held_buys, one per unsold purchase with remaining cost and buy completion (posting time if still open). Unknown cost or date is null. Held units never enter realized totals.
// @Tags         flips
// @Produce      json
// @Security     BrowserSession
// @Security     PluginBearer
// @Param        character_id  path  string  true  "Opaque id of one of the caller's Characters"
// @Param        item      query     string  false  "Exact item name"
// @Param        start_ms  query     int     false  "Inclusive interval start, Unix milliseconds (0 to 9007199254740991)"
// @Param        end_ms    query     int     false  "Exclusive interval end, Unix milliseconds (0 to 9007199254740991)"
// @Success      200  {object}  SummaryResultDoc
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      404  {object}  errorBody  "unknown or foreign Character (indistinguishable)"
// @Failure      422  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Router       /api/characters/{character_id}/flips [get]
func (s *Server) handleFlips(w http.ResponseWriter, r *http.Request) {
	pf, q, result, ok := s.ownedHistory(w, r, "GET /api/flips", historyParams{item: true})
	if !ok {
		return
	}
	lots := matching.FilterLots(result.Lots, q.item, q.startMs, q.endMs)
	response := flipsResponse{CharacterID: pf.CharacterID(), SummaryResult: matching.Summarize(lots)}
	if result.held != nil {
		held := outstanding(result.held)
		response.HeldBuys = &held
	}
	s.refreshLedgerSession(r, w)
	writeJSON(w, http.StatusOK, response)
}

// -- GET /api/timeseries -------------------------------------------------

// @Summary      Get the caller's daily flip profit and non-flip cashflow
// @Description  Verified Browser (a Plugin bearer credential holding trades:read is a future alternative this build does not accept). The Character comes from the path and is resolved inside the caller's Account before the query, any other path record or the body is read: an unknown Character and another Account's get the same 404 not_found. The response names it as character_id. Derived from the authenticated Account's own Offers and overrides only, FIFO-matched over its full history. Optional start_ms and end_ms are Unix milliseconds, each a canonical integer from 0 to 9007199254740991, with start_ms not exceeding end_ms; every dated event -- a realized lot at its sell completion, unmatched income or spend at its completion -- counts only inside the half-open [start_ms, end_ms). Any other query parameter (including the retired start and end), a repeated parameter, or a request body is 422. Required tz is an IANA time zone name such as America/New_York, validated exactly like the Account's display.timezone (not an offset such as -04:00, and not Local); a missing, repeated or invalid tz is 422. The server keeps no zone of its own and no state between requests, so the client sends the zone it wants days read in. Days are calendar days in tz (YYYY-MM-DD), ascending and zero-filled, and a range crossing a daylight saving change places every midnight by the zone's rules (a 23- or 25-hour day is still one day): both bounds fill start_ms's day through the day holding end_ms - 1 (an end exactly at midnight in tz adds no day, and equal bounds give no days at all); only start_ms fills through today in tz; only end_ms fills from the first active day; neither fills the first through the last active day. The fill never narrows the event filter -- activity after today with an open end still appears on its own day. unrecognized_income and unrecognized_spend are the Account's unmatched cashflow with no known completion time, summed over all history regardless of the bounds and never placed in a day. A complete series is at most 10000 days and never reaches past year 9999: a request needing more is 503 with code timeseries_too_large (checked before any per-day work; never a truncated 200) -- narrow the range, and omit start_ms rather than sending 0 for all-time. The response is Cache-Control: no-store.
// @Tags         flips
// @Produce      json
// @Security     BrowserSession
// @Param        character_id  path  string  true  "Opaque id of one of the caller's Characters"
// @Param        start_ms  query     int     false  "Inclusive interval start, Unix milliseconds (0 to 9007199254740991)"
// @Param        end_ms    query     int     false  "Exclusive interval end, Unix milliseconds (0 to 9007199254740991)"
// @Param        tz        query     string  true   "IANA time zone name the days are read in, e.g. America/New_York (not an offset, not Local)"
// @Success      200  {object}  TimeseriesDoc
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      404  {object}  errorBody  "unknown or foreign Character (indistinguishable)"
// @Failure      422  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Failure      503  {object}  errorBody  "timeseries_too_large: the complete dense series would exceed 10000 days or reach past year 9999"
// @Router       /api/characters/{character_id}/timeseries [get]
func (s *Server) handleTimeseries(w http.ResponseWriter, r *http.Request) {
	pf, q, result, ok := s.ownedHistory(w, r, "GET /api/timeseries", historyParams{tz: true})
	if !ok {
		return
	}
	ts, err := matching.BuildTimeseries(result.Lots, result.UnmatchedBuys, result.UnmatchedSells,
		q.startMs, q.endMs, q.loc, s.taxRules, maxTimeseriesDays)
	if err != nil {
		if errors.Is(err, matching.ErrTimeseriesTooLarge) {
			writeErrorCode(w, http.StatusServiceUnavailable, "timeseries_too_large", fmt.Sprintf(
				"The requested series is larger than this server returns (at most %d days, through year 9999); narrow start_ms and end_ms.", maxTimeseriesDays))
			return
		}
		s.logger.Printf("flip web: build timeseries: %v", err)
		writeError(w, http.StatusInternalServerError, "could not read trade history")
		return
	}
	s.refreshLedgerSession(r, w)
	writeJSON(w, http.StatusOK, timeseriesResponse{CharacterID: pf.CharacterID(), Timeseries: ts})
}

// -- GET /api/top-items ---------------------------------------------------

// topItemsResponse is the exact body: the ranked items and nothing else.
type topItemsResponse struct {
	CharacterID string             `json:"character_id,omitempty"`
	Items       []matching.TopItem `json:"items"`
}

// @Summary      Rank the caller's items by realized flip results
// @Description  Verified Browser (a Plugin bearer credential holding trades:read is a future alternative this build does not accept). The Character comes from the path and is resolved inside the caller's Account before the query, any other path record or the body is read: an unknown Character and another Account's get the same 404 not_found. The response names it as character_id. Derived from the authenticated Account's own Offers and overrides only, FIFO-matched over its full history and then filtered to lots whose sell completed inside the half-open [start_ms, end_ms). Optional start_ms and end_ms are Unix milliseconds, each a canonical integer from 0 to 9007199254740991, with start_ms not exceeding end_ms; omitted bounds are unbounded and equal bounds select nothing. Any other query parameter (including item and the retired start and end), a repeated parameter, or a request body is 422. Items are ordered by profit descending; an empty ranking is []. roi is profit / buy_cost and is null when buy_cost is 0; profit_per_unit is profit / qty and is null when qty is 0 -- never NaN or infinity. The response is Cache-Control: no-store.
// @Tags         flips
// @Produce      json
// @Security     BrowserSession
// @Param        character_id  path  string  true  "Opaque id of one of the caller's Characters"
// @Param        start_ms  query     int  false  "Inclusive interval start, Unix milliseconds (0 to 9007199254740991)"
// @Param        end_ms    query     int  false  "Exclusive interval end, Unix milliseconds (0 to 9007199254740991)"
// @Success      200  {object}  TopItemsDoc
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      404  {object}  errorBody  "unknown or foreign Character (indistinguishable)"
// @Failure      422  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Router       /api/characters/{character_id}/top-items [get]
func (s *Server) handleTopItems(w http.ResponseWriter, r *http.Request) {
	pf, q, result, ok := s.ownedHistory(w, r, "GET /api/top-items", historyParams{})
	if !ok {
		return
	}
	lots := matching.FilterLots(result.Lots, nil, q.startMs, q.endMs)
	s.refreshLedgerSession(r, w)
	writeJSON(w, http.StatusOK, topItemsResponse{CharacterID: pf.CharacterID(), Items: matching.RankItems(lots)})
}
