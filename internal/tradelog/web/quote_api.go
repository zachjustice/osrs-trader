package web

// quote_api.go is issue #161's GET /api/quote/{item_id}: one Account's
// personal Quote for a single item, priced for an explicit Horizon, gold
// amount and Slot count and filtered and sized by that Account's own Personal
// preferences and Portfolio. The item may be one the Prefilter never admitted.
//
// The Account comes only from the Principal the policy layer resolved (a
// verified Browser, or a Plugin bearer holding recommendations:read); the
// request names no owner, and neither the server's YAML trading values nor
// another Account's history is read.
//
// The market half is the Horizon's published Market Snapshot when it holds
// the item, otherwise Market.EvaluateItem: the same fetch and model pass for
// that one item, cached for the Snapshot's generation, coalesced across
// identical concurrent misses and bounded server-wide (quote_evaluations.go),
// behind a per-Account allowance. Either way the answer is a request-owned
// copy, the cache holds no Account data, and the personal half below is
// applied to that copy alone -- nothing is
// published into the Snapshot, so quoting an item never changes what a later
// Recommendation can draw from, and nothing is written to the journal, so a
// Quote never creates a Recommendation. A usable Snapshot for the Horizon is
// required in both cases: a Quote is priced against the same market state
// Recommendations are.
//
// Null versus zero (kept from the shipped Quote contract): a null buy, sell,
// qty, net_unit, e_profit, score and full_qty mean the market proposed no
// plan at all; qty, e_profit and score of zero beside a non-null full_qty
// mean a plan exists but this Account has no capacity for it (no free Slot,
// no gold, no remaining buy limit, a held or open item, or a cap that leaves
// the Account's min_profit floor unmet), which live_capped reports.

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

const quoteQueryDetail = "GET /api/quote/{item_id} takes exactly one each of horizon, gold, slots and active_offers as query parameters, and no others."

// quoteRequest is a validated request.
type quoteRequest struct {
	itemID       int64
	tier         int
	gold         int64
	slots        int
	activeOffers []activeOffer
}

// quoteResponse is the exact 200 body. Every field is always present;
// nullable ones appear as null.
type quoteResponse struct {
	UserID             auth.UserID `json:"user_id" binding:"required"`
	ScoreGeneratedAtMs int64       `json:"score_generated_at_ms" binding:"required"`
	ItemID             int64       `json:"item_id" binding:"required"`
	Name               string      `json:"name" binding:"required"`
	Buy                *int64      `json:"buy" binding:"required" extensions:"x-nullable"`
	Sell               *int64      `json:"sell" binding:"required" extensions:"x-nullable"`
	Qty                *int64      `json:"qty" binding:"required" extensions:"x-nullable"`
	NetUnit            *float64    `json:"net_unit" binding:"required" extensions:"x-nullable"`
	EProfit            *float64    `json:"e_profit" binding:"required" extensions:"x-nullable"`
	Score              *float64    `json:"score" binding:"required" extensions:"x-nullable"`
	FullQty            *int64      `json:"full_qty" binding:"required" extensions:"x-nullable"`
	LiveCapped         bool        `json:"live_capped" binding:"required"`
	CapacityReasons    []string    `json:"capacity_reasons" binding:"required"`
	Rejected           *string     `json:"rejected" binding:"required" extensions:"x-nullable"`
	InstaBuy           *int64      `json:"insta_buy" binding:"required" extensions:"x-nullable"`
	InstaSell          *int64      `json:"insta_sell" binding:"required" extensions:"x-nullable"`
	LastBuyPrice       *int64      `json:"last_buy_price" binding:"required" extensions:"x-nullable"`
	LastSellPrice      *int64      `json:"last_sell_price" binding:"required" extensions:"x-nullable"`
	RemainingGold      int64       `json:"remaining_gold" binding:"required"`
	RemainingSlots     int         `json:"remaining_slots" binding:"required"`
	OpenOffers         int         `json:"open_offers" binding:"required"`
	RemainingBuyLimit  int64       `json:"remaining_buy_limit" binding:"required"`
}

// @Summary      Quote one item for the caller
// @Description  Verified Browser or Plugin bearer with recommendations:read; owner comes only from the Principal. A missing scope is 403 insufficient_scope; a request presenting both a cookie and a bearer token is 400. Required query: horizon (configured tier), gold (spendable safe integer >=0), slots (free 0-8), active_offers (URL-encoded JSON array: complete BUYING/SELLING snapshot; explicit [] means none). Each active Offer is exactly slot (distinct 0-7), item_id (positive safe integer), is_buy (boolean). Missing, null, repeated, unknown or malformed input, or any body, returns 422. The Plugin waits for a complete game-state read. Personal context matches recommendations: use client gold and free Slots directly, derive active count and exclusions only from the snapshot, derive unsold holdings and last prices from this Account's shared reconciled cumulative Offer evidence. Collection, departure, logout and omission on a device do not erase purchases; sales reduce them without double-counting retries or paired Offers. remaining_buy_limit is the trailing-four-hour purchase estimate. The market proposal and prices remain visible for held/open items, whose new-buy qty is zero. capacity_reasons names personal constraints independently of rejected (market/profile check): held_item, open_offer, gold, slots, buy_limit_estimate, min_profit. Null plan fields mean no market proposal; a non-null full_qty with zero qty means a proposal with zero capacity. A usable Horizon Snapshot is required (503 otherwise); Snapshot misses are evaluated on demand, coalesced and cached as market facts only. An on-demand request spends the Account's allowance of 30/minute, burst 10 (429 with Retry-After). No Recommendation or journal row is written. Unknown item is 404; failed evaluation 503; other failures generic 500. Every response is Cache-Control: no-store.
// @Tags         quote
// @Produce      json
// @Security     BrowserSession
// @Security     PluginBearer
// @Param        item_id  path   int  true  "Item id (positive integer)"
// @Param        horizon  query  int  true  "Trade-horizon tier in minutes (one of the configured trade_horizon_minutes); never defaulted"
// @Param        gold     query  int  true  "Spendable gold, 0 through 9007199254740991"
// @Param        slots    query  int  true  "Free Slots, 0 through 8"
// @Param        active_offers query string true "URL-encoded complete active Offer JSON array; [] for none"
// @Success      200  {object}  quoteResponse
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      404  {object}  errorBody  "unknown item id"
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody  "Quote allowance exhausted for this Account; Retry-After gives the whole seconds to wait"
// @Failure      500  {object}  errorBody
// @Failure      503  {object}  errorBody  "no usable Market Snapshot for the Horizon, or the item cannot be evaluated right now"
// @Router       /api/quote/{item_id} [get]
func (s *Server) handleQuote(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	j, ok := s.ownedJournal(w, r, "could not quote the item")
	if !ok {
		return
	}
	req, detail, ok := s.decodeQuoteRequest(r)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, detail)
		return
	}
	if s.market == nil || s.cfg == nil {
		writeError(w, http.StatusServiceUnavailable, "Quotes are not available: no market is configured.")
		return
	}

	snap, err := s.snapshots.Lookup(req.tier)
	if err != nil {
		var unavailable *snapshot.UnavailableError
		if errors.As(err, &unavailable) {
			writeError(w, http.StatusServiceUnavailable, fmt.Sprintf(
				"No usable market snapshot for the %d-minute horizon (%s); retry after the next scheduler tick.",
				req.tier, unavailable.Reason))
			return
		}
		s.logger.Printf("flip web: look up market snapshot: %v", err)
		writeError(w, http.StatusInternalServerError, "could not quote the item")
		return
	}

	// The item's market half, global-profile and request-owned: from the
	// Snapshot when it holds the item, else scored for this request alone.
	ev, measurement, held := snap.Item(req.itemID)
	scoredAtMs := snap.GeneratedAtMs()
	if !held {
		if res := s.limits.quotes.Take(string(j.UserID()), time.Now()); !res.Allowed {
			writeRetryAfter(w, res.RetryAfter)
			return
		}
		score, err := s.quoteEvals.get(r.Context(), snap.Generation(), req.tier, req.itemID)
		if err != nil {
			if r.Context().Err() != nil {
				return // client left while waiting; its answer has nowhere to go
			}
			s.logRecommendationFailure("evaluate item on demand", err)
			writeError(w, http.StatusServiceUnavailable, "The item cannot be evaluated right now; retry shortly.")
			return
		}
		if score == nil {
			writeError(w, http.StatusNotFound, "Unknown item id: "+strconv.FormatInt(req.itemID, 10))
			return
		}
		ev, measurement, scoredAtMs = score.Evaluation, score.Measurement, score.ScoredAtMs
	}

	stored, err := j.Preferences().Get(r.Context())
	if err != nil {
		var corrupt *journal.CorruptPreferencesError
		switch {
		case errors.Is(err, journal.ErrPreferencesMissing):
			s.logger.Printf("flip web: integrity error: Account has no preferences row")
		case errors.As(err, &corrupt):
			s.logger.Printf("flip web: integrity error: %v", corrupt)
		default:
			s.logger.Printf("flip web: read preferences for quote: %v", err)
		}
		writeError(w, http.StatusInternalServerError, "could not quote the item")
		return
	}
	profile, err := evaluate.PersonalProfile(stored.Preferences)
	if err != nil {
		s.logger.Printf("flip web: integrity error: stored preferences do not form a profile")
		writeError(w, http.StatusInternalServerError, "could not quote the item")
		return
	}

	offers := j.Offers()
	all, err := offers.AllOffers()
	if err != nil {
		s.logger.Printf("flip web: read Portfolio Offers for quote: %v", err)
		writeError(w, http.StatusInternalServerError, "could not quote the item")
		return
	}
	lastBuy, err := offers.LastBuyPrice(ev.Item.ID)
	if err != nil {
		s.logger.Printf("flip web: read last buy price for quote: %v", err)
		writeError(w, http.StatusInternalServerError, "could not quote the item")
		return
	}
	lastSell, err := offers.LastSellPrice(ev.Item.ID)
	if err != nil {
		s.logger.Printf("flip web: read last sell price for quote: %v", err)
		writeError(w, http.StatusInternalServerError, "could not quote the item")
		return
	}

	portfolio, err := personalContext(offers, all, req.activeOffers, nowMS())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not quote the item")
		return
	}
	slots := req.slots
	remainingBuyLimit := evaluate.RemainingBuyLimit(ev.Item.Limit, portfolio.recentBuys[ev.Item.ID])
	personal := evaluate.ApplyPersonalProfile(ev, measurement, profile)
	_, heldItem := portfolio.holding[ev.Item.ID]
	_, openItem := portfolio.openItems[ev.Item.ID]

	response := quoteResponse{
		UserID: j.UserID(), ScoreGeneratedAtMs: scoredAtMs,
		ItemID: ev.Item.ID, Name: ev.Item.Name,
		Rejected: personal.Rejected(), InstaBuy: ev.LatestHigh, InstaSell: ev.LatestLow,
		LastBuyPrice: lastBuy, LastSellPrice: lastSell,
		RemainingGold: req.gold, RemainingSlots: slots,
		OpenOffers: portfolio.openOffers, RemainingBuyLimit: remainingBuyLimit,
	}
	response.CapacityReasons = capacityReasons(personal, profile, req.gold, slots, remainingBuyLimit, heldItem, openItem)
	response.applyPlan(personal, profile, req.gold, slots, remainingBuyLimit, heldItem || openItem)
	writeJSON(w, http.StatusOK, response)
}

// applyPlan fills the response's market proposal and its sizing for this
// Account. No Best Quote leaves every plan field null. Otherwise the
// proposal's own buy, sell, net_unit and full_qty are always reported, and
// qty, e_profit and score are the plan capped to the free Slots, gold,
// remaining buy limit and item exclusion (evaluate.CapQuoteToBudget
// re-checks the Account's min_profit floor after a budget cap): zero when
// nothing fits, and live_capped whenever quantity differs from the full one.
func (q *quoteResponse) applyPlan(ev evaluate.Evaluation, profile evaluate.Profile, gold int64, slots int, remainingBuyLimit int64, excluded bool) {
	b := ev.Best
	if b == nil {
		return
	}
	buy, sell, netUnit, fullQty := int64(b.Buy), int64(b.Sell), b.NetUnit, int64(b.Qty)
	q.Buy, q.Sell, q.NetUnit, q.FullQty = &buy, &sell, &netUnit, &fullQty

	qty, eProfit, score := int64(0), 0.0, 0.0
	if slots > 0 && !excluded {
		if capped := evaluate.CapQuoteToBudget(ev, *b, gold, profile, &remainingBuyLimit); capped != nil {
			qty, eProfit, score = int64(capped.Qty), capped.EProfit(), capped.Score()
		}
	}
	q.Qty, q.EProfit, q.Score = &qty, &eProfit, &score
	q.LiveCapped = qty != fullQty
}

// decodeQuoteRequest validates the whole request before anything personal is
// read, returning the 422 detail for the first violation: a positive integer
// item id, exactly one each of horizon, gold, slots and active_offers and no other query
// member, and no body.
func (s *Server) decodeQuoteRequest(r *http.Request) (quoteRequest, string, bool) {
	var req quoteRequest
	id, ok := parseCanonicalInt(r.PathValue("item_id"))
	if !ok || id < 1 {
		return req, "item_id must be a positive integer.", false
	}
	req.itemID = id
	if requestHasBody(r) {
		return req, "GET /api/quote/{item_id} accepts no request body.", false
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return req, quoteQueryDetail, false
	}
	for name, values := range query {
		if len(values) != 1 || !slices.Contains([]string{"horizon", "gold", "slots", "active_offers"}, name) {
			return req, quoteQueryDetail, false
		}
	}
	horizon, ok := parseCanonicalInt(query.Get("horizon"))
	if !ok || !slices.Contains(s.horizonTiers(), int(horizon)) || int64(int(horizon)) != horizon {
		return req, "horizon is required and must be one of " + config.FormatTiers(s.horizonTiers()) + " (minutes).", false
	}
	gold, ok := parseCanonicalInt(query.Get("gold"))
	if !ok || gold < 0 || gold > journal.MaxSafeInteger {
		return req, "gold is required and must be an integer from 0 to 9007199254740991.", false
	}
	slots, ok := parseCanonicalInt(query.Get("slots"))
	if !ok || slots < 0 || slots > maxFreeSlots {
		return req, "slots is required and must be an integer from 0 to 8.", false
	}
	req.activeOffers, ok = parseActiveOffers([]byte(query.Get("active_offers")))
	if !ok {
		return req, activeOffersDetail, false
	}
	req.tier, req.gold, req.slots = int(horizon), gold, int(slots)
	return req, "", true
}

// parseCanonicalInt reads a plain decimal integer: an optional minus sign
// and digits with no leading zero, no plus sign, no space and no other
// spelling of a number. Anything else -- the empty string a missing
// parameter reads as included -- is false, so one value has one spelling.
func parseCanonicalInt(raw string) (int64, bool) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != raw {
		return 0, false
	}
	return n, true
}

// Stable reasons explain personal capacity independently of market rejection.
func capacityReasons(ev evaluate.Evaluation, profile evaluate.Profile, gold int64, slots int, limit int64, held, open bool) []string {
	reasons := []string{}
	if held {
		reasons = append(reasons, "held_item")
	}
	if open {
		reasons = append(reasons, "open_offer")
	}
	if slots == 0 {
		reasons = append(reasons, "slots")
	}
	if ev.Best != nil {
		if gold/int64(ev.Best.Buy) < int64(ev.Best.Qty) {
			reasons = append(reasons, "gold")
		}
		if limit < int64(ev.Best.Qty) {
			reasons = append(reasons, "buy_limit_estimate")
		}
		if slots > 0 && !held && !open && gold >= int64(ev.Best.Buy) && limit > 0 && evaluate.CapQuoteToBudget(ev, *ev.Best, gold, profile, &limit) == nil {
			reasons = append(reasons, "min_profit")
		}
	}
	return reasons
}
