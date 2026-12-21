package web

// GET /api/characters/{character_id}/quote/{item_id} prices one item for
// an explicit horizon and applies operator filters and the Character's live
// inputs and Portfolio. The item may be one the Prefilter never admitted.
//
// The Account comes only from the Principal the policy layer resolved (a
// verified Browser, or a Plugin bearer holding recommendations:read); the
// request names no owner and reads only the caller's Portfolio. A Quote is advice, so the Character's
// current assignment is read on every request before any Snapshot or cached
// answer is consulted.
//
// The market half is the Horizon's published Market Snapshot when it holds
// the item, otherwise Market.EvaluateItem: the same fetch and model pass for
// that one item, cached for the Snapshot's generation, coalesced across
// identical concurrent misses and bounded server-wide (quote_evaluations.go),
// behind a per-Account allowance, beside the Prefilter measurement that same
// generation made of the item, so no Quote reads market.db. Either way the answer is a request-owned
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

	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
)

const quoteQueryDetail = "GET /api/quote/{item_id} takes exactly one each of horizon, gold, slots, membership, f2p_world and active_offers as query parameters, and no others."

// quoteRequest is a validated request.
type quoteRequest struct {
	itemID       int64
	tier         int
	gold         int64
	slots        int
	activeOffers []activeOffer
	game         gameContext
}

// quoteResponse is the exact 200 body. Every field is always present;
// nullable ones appear as null.
type quoteResponse struct {
	AccessDecision     access.Decision       `json:"access_decision" binding:"required"`
	BillingNotice      *access.BillingNotice `json:"billing_notice" binding:"required" extensions:"x-nullable"`
	Allowance          *access.Allowance     `json:"allowance" binding:"required" extensions:"x-nullable"`
	CharacterID        string                `json:"character_id,omitempty" binding:"required"`
	UserID             auth.UserID           `json:"user_id" binding:"required"`
	ScoreGeneratedAtMs int64                 `json:"score_generated_at_ms" binding:"required"`
	ItemID             int64                 `json:"item_id" binding:"required"`
	Name               string                `json:"name" binding:"required"`
	Buy                *int64                `json:"buy" binding:"required" extensions:"x-nullable"`
	Sell               *int64                `json:"sell" binding:"required" extensions:"x-nullable"`
	Qty                *int64                `json:"qty" binding:"required" extensions:"x-nullable"`
	NetUnit            *float64              `json:"net_unit" binding:"required" extensions:"x-nullable"`
	EProfit            *float64              `json:"e_profit" binding:"required" extensions:"x-nullable"`
	Score              *float64              `json:"score" binding:"required" extensions:"x-nullable"`
	FullQty            *int64                `json:"full_qty" binding:"required" extensions:"x-nullable"`
	LiveCapped         bool                  `json:"live_capped" binding:"required"`
	CapacityReasons    []capacityReason      `json:"capacity_reasons" binding:"required"`
	Rejected           *string               `json:"rejected" binding:"required" extensions:"x-nullable"`
	InstaBuy           *int64                `json:"insta_buy" binding:"required" extensions:"x-nullable"`
	InstaSell          *int64                `json:"insta_sell" binding:"required" extensions:"x-nullable"`
	LastBuyPrice       *int64                `json:"last_buy_price" binding:"required" extensions:"x-nullable"`
	LastSellPrice      *int64                `json:"last_sell_price" binding:"required" extensions:"x-nullable"`
	RemainingGold      int64                 `json:"remaining_gold" binding:"required"`
	RemainingSlots     int                   `json:"remaining_slots" binding:"required"`
	OpenOffers         int                   `json:"open_offers" binding:"required"`
	RemainingBuyLimit  int64                 `json:"remaining_buy_limit" binding:"required"`
	SellGuidance       *sellGuidance         `json:"sell_guidance" binding:"required" extensions:"x-nullable"`
}

// @Summary      Quote one item for the caller
// @Description  Verified Browser or Plugin bearer with recommendations:read; owner comes only from the Principal. The Character comes from the path and is resolved inside the caller's Account before the query, any other path record or the body is read: an unknown Character and another Account's get the same 404 not_found. The response names it as character_id. The current Character access decision is checked before advice, including a cached Quote; a linked inactive Character receives 403 character_inactive, whose character member is that Character as detection shows it now. The response carries access_decision, billing_notice and allowance. A missing scope is 403 insufficient_scope; a request presenting both a cookie and a bearer token is 400. Required query: horizon (configured tier), gold (spendable safe integer >=0), slots (free 0-8), membership (current game signal: member or f2p), f2p_world (current world restriction), active_offers (URL-encoded JSON array: complete BUYING/SELLING snapshot; explicit [] means none). Each active Offer is exactly slot (distinct 0-7), item_id (positive safe integer), is_buy (boolean). slots plus the number of active Offers must not exceed the usable Slots (8 for a member Character, otherwise 3). Missing, null, repeated, unknown or malformed input, or any body, returns 422. The Plugin waits for a complete game-state read. Personal context matches recommendations: use client gold and free Slots directly, derive active count and exclusions only from the snapshot, derive unsold holdings and last prices from this Character's shared reconciled cumulative Offer evidence. Collection, departure, logout and omission on a device do not erase purchases; sales reduce them without double-counting retries or paired Offers. remaining_buy_limit is the trailing-four-hour purchase estimate. The market proposal and prices remain visible for held/open items, whose new-buy qty is zero. capacity_reasons names personal constraints independently of rejected (market/profile check): held_item, open_offer, slots, gold, buy_limit_estimate; a cap that drops the plan below min_profit is explained by the gold or buy_limit_estimate reason that caused it. Null plan fields mean no market proposal; a non-null full_qty with zero qty means a proposal with zero capacity. A usable Horizon Snapshot is required (503 otherwise); Snapshot misses are evaluated on demand, coalesced and cached as market facts only. An on-demand request spends the Account's allowance of 90/minute, burst 30 (429 with Retry-After). No Recommendation is written. For the Character on the free slot, the Quote meters the Free tier in one transaction: it opens the Account's Usage window when none is current (100 recommendations per week, ending exactly 168 hours later; later requests never extend it), and a buy plan (unrejected, qty > 0) records an idea for this Character and item in that window, the same idea however often it is quoted there. The response's allowance is read after that write, and its access decision in the same transaction. If the state changes before delivery, the response is 409 access_changed. A free_exhausted Character (100 or more uses in the current window) gets no plan: buy, qty, net_unit, e_profit, score, full_qty, rejected and insta_buy are null, capacity_reasons is [], remaining_buy_limit is 0 and no idea is recorded. For an item whose allocated buys still need action (see the Recommendation route), sell is the proposed sell price and sell_guidance carries that item's entry; any other item also gets null insta_sell and null sell_guidance. sell_guidance is null whenever buy advice is allowed. Unknown item is 404; failed evaluation 503; other failures generic 500. Every response is Cache-Control: no-store.
// @Tags         quote
// @Produce      json
// @Security     BrowserSession
// @Security     PluginBearer
// @Param        character_id  path  string  true  "Opaque id of one of the caller's Characters"
// @Param        item_id  path   int  true  "Item id (positive integer)"
// @Param        horizon  query  int  true  "Trade-horizon tier in minutes (one of the configured trade_horizon_minutes); never defaulted"
// @Param        gold     query  int  true  "Spendable gold, 0 through 9007199254740991"
// @Param        slots    query  int  true  "Free Slots, 0 through 8"
// @Param        active_offers query string true "URL-encoded complete active Offer JSON array; [] for none"
// @Param        membership query string true "Current game membership signal: member or f2p" Enums(member, f2p)
// @Param        f2p_world query bool true "Whether this world restricts trading to F2P"
// @Success      200  {object}  quoteResponse
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  adviceForbiddenBody  "inactive Character (character_inactive, carrying the Character with its current access_decision, billing_notice, allowance and slot_capacity), or insufficient scope (insufficient_scope, the plain error body)"
// @Failure      404  {object}  errorBody  "unknown or foreign Character, or unknown item id"
// @Failure      409  {object}  errorBody  "the Character's access state or assignment changed while serving the Quote (access_changed); request fresh advice"
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody  "Quote allowance exhausted for this Account; Retry-After gives the whole seconds to wait"
// @Failure      500  {object}  errorBody
// @Failure      503  {object}  errorBody  "no usable Market Snapshot for the Horizon, or the item cannot be evaluated right now"
// @Router       /api/characters/{character_id}/quote/{item_id} [get]
func (s *Server) handleQuote(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	j, pf, ok := s.ownedPortfolio(w, r, "could not quote the item")
	if !ok {
		return
	}
	decision, assignmentID, allowed := s.adviceDecision(w, r, j, pf)
	if !allowed {
		return
	}
	if s.adviceAfterPreflight != nil {
		s.adviceAfterPreflight()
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

	view := s.snapshots.View()
	snap, err := view.Lookup(req.tier)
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
		// The item's Prefilter evidence is the generation's own; a listed
		// item that generation did not measure cannot be checked against
		// this Account's profile, so it answers as a failed fetch does.
		measured, ok := view.Measurement(req.itemID)
		if !ok {
			s.logger.Printf("flip web: generation %d holds no Prefilter measurement for listed item %d", view.Generation(), req.itemID)
			writeError(w, http.StatusServiceUnavailable, "The item cannot be evaluated right now; retry shortly.")
			return
		}
		ev, measurement, scoredAtMs = score.Evaluation, measured, score.ScoredAtMs
	}

	offers := pf.Offers()
	portfolio, err := readPersonalContext(r.Context(), offers, req.activeOffers, req.game, nowMS())
	if err != nil {
		s.logger.Printf("flip web: read personal context for quote: %v", err)
		writeError(w, http.StatusInternalServerError, "could not quote the item")
		return
	}
	lastBuy, lastSell := portfolio.lastPrices(ev.Item.ID)
	_, heldItem := portfolio.holding[ev.Item.ID]
	_, openItem := portfolio.openItems[ev.Item.ID]
	capacity := personalCapacity{
		gold: req.gold, slots: req.slots,
		buyLimit: evaluate.RemainingBuyLimit(ev.Item.Limit, portfolio.recentBuys[ev.Item.ID]),
		held:     heldItem, open: openItem,
	}
	profileCfg := *s.cfg
	profileCfg.Members = req.game.effectiveMembers()
	profile := evaluate.ConfigProfile(&profileCfg)
	personal := evaluate.ApplyPersonalProfile(ev, measurement, profile)

	var response quoteResponse
	usage, err := pf.ServeAdvice(r.Context(), nowMS, func(gate journal.AdviceGate) ([]int64, error) {
		served, err := gatedDecision(decision, assignmentID, gate)
		if err != nil {
			return nil, err
		}
		response = quoteResponse{
			AccessDecision: served.AccessDecision,
			BillingNotice:  served.BillingNotice,
			CharacterID:    pf.CharacterID(), UserID: j.UserID(), ScoreGeneratedAtMs: scoredAtMs,
			ItemID: ev.Item.ID, Name: ev.Item.Name,
			Rejected: personal.Rejected(), InstaBuy: ev.LatestHigh, InstaSell: ev.LatestLow,
			LastBuyPrice: lastBuy, LastSellPrice: lastSell,
			RemainingGold: req.gold, RemainingSlots: req.slots,
			OpenOffers: portfolio.openOffers, RemainingBuyLimit: capacity.buyLimit,
		}
		if !served.OffersNewBuys() {
			holdings, err := offers.AllocatedHoldings(liveOffers(req.activeOffers))
			if err != nil {
				return nil, fmt.Errorf("read allocated Holdings: %w", err)
			}
			response.applySellGuidanceOnly(personal, holdings[ev.Item.ID])
			return nil, response.checkVariant()
		}
		response.applyPlan(personal, profile, capacity)
		if err := response.checkVariant(); err != nil {
			return nil, err
		}
		if response.offersNewBuy() {
			return []int64{ev.Item.ID}, nil
		}
		return nil, nil
	})
	if errors.Is(err, journal.ErrAdviceAssignmentChanged) {
		s.settleAssignmentChanged(w, r, j, pf)
		return
	}
	if err != nil {
		s.logRecommendationFailure("serve quote", err)
		writeError(w, http.StatusInternalServerError, "could not quote the item")
		return
	}
	response.Allowance = allowanceOf(usage)
	if s.adviceAfterServe != nil {
		s.adviceAfterServe()
	}
	// The Account may have released or reassigned this Character while the
	// Quote waited for the journal.
	current, currentAssignmentID, ok := s.adviceDecision(w, r, j, pf)
	if !ok {
		return
	}
	if currentAssignmentID != assignmentID || response.AccessDecision.State != current.AccessDecision.State {
		writeErrorCode(w, http.StatusConflict, "access_changed", "Character access changed; request fresh advice.")
		return
	}
	writeJSON(w, http.StatusOK, response)
}

// applySellGuidanceOnly is an exhausted Character's Quote: no plan, buy
// price, buy quantity or rejection at all, and, only for an item whose
// allocated buys still need action, the market's sell price with that
// item's sell guidance. Any other item gets no advice, not even market
// prices, so exhaustion cannot be worked around one Quote at a time.
func (q *quoteResponse) applySellGuidanceOnly(ev evaluate.Evaluation, h journal.AllocatedHolding) {
	q.CapacityReasons = []capacityReason{}
	q.Rejected = nil
	q.InstaBuy = nil
	q.RemainingBuyLimit = 0
	if !needsAction(h) {
		q.InstaSell = nil
		return
	}
	if ev.Best != nil {
		sell := int64(ev.Best.Sell)
		q.Sell = &sell
	}
	guidance := guidanceFor(h, q.Sell)
	q.SellGuidance = &guidance
}

// personalCapacity is what this Account can put into one new buy: the
// client's spendable gold and free Slots, the estimated remaining buy limit,
// and whether the item is already held or in an active Offer.
type personalCapacity struct {
	gold     int64
	slots    int
	buyLimit int64
	held     bool
	open     bool
}

// capacityReason names one personal constraint on a Quote's quantity. It is
// separate from rejected, which names a market or profile check: a reason
// explains why this Account cannot take the whole proposal, not whether the
// proposal is good.
type capacityReason string

const (
	reasonHeldItem         capacityReason = "held_item"
	reasonOpenOffer        capacityReason = "open_offer"
	reasonSlots            capacityReason = "slots"
	reasonGold             capacityReason = "gold"
	reasonBuyLimitEstimate capacityReason = "buy_limit_estimate"
)

// applyPlan fills the response's market proposal, its sizing for this
// Account and the reasons that sizing is below the proposal. No Best Quote
// leaves every plan field null and names no reason. Otherwise the proposal's
// own buy, sell, net_unit and full_qty are always reported, and qty, e_profit
// and score are the plan capped to the free Slots, gold, remaining buy limit
// and item exclusion: zero when nothing fits, and live_capped whenever
// quantity differs from the full one. evaluate.CapQuoteToBudget re-checks the
// min_profit floor only after a gold or buy-limit cap, so a cap that drops the
// plan below it is already explained by gold or buy_limit_estimate; an
// uncapped min_profit failure is a rejection, not a reason.
func (q *quoteResponse) applyPlan(ev evaluate.Evaluation, profile evaluate.Profile, c personalCapacity) {
	q.CapacityReasons = []capacityReason{}
	if c.held {
		q.CapacityReasons = append(q.CapacityReasons, reasonHeldItem)
	}
	if c.open {
		q.CapacityReasons = append(q.CapacityReasons, reasonOpenOffer)
	}
	if c.slots == 0 {
		q.CapacityReasons = append(q.CapacityReasons, reasonSlots)
	}
	b := ev.Best
	if b == nil {
		return
	}
	buy, sell, netUnit, fullQty := int64(b.Buy), int64(b.Sell), b.NetUnit, int64(b.Qty)
	q.Buy, q.Sell, q.NetUnit, q.FullQty = &buy, &sell, &netUnit, &fullQty
	if c.gold/buy < fullQty {
		q.CapacityReasons = append(q.CapacityReasons, reasonGold)
	}
	if c.buyLimit < fullQty {
		q.CapacityReasons = append(q.CapacityReasons, reasonBuyLimitEstimate)
	}

	qty, eProfit, score := int64(0), 0.0, 0.0
	if c.slots > 0 && !c.held && !c.open {
		limit := c.buyLimit
		if capped := evaluate.CapQuoteToBudget(ev, *b, c.gold, profile, &limit); capped != nil {
			qty, eProfit, score = int64(capped.Qty), capped.EProfit(), capped.Score()
		}
	}
	q.Qty, q.EProfit, q.Score = &qty, &eProfit, &score
	q.LiveCapped = qty != fullQty
}

// offersNewBuy reports whether the Quote is a buy plan: an unrejected proposal
// with quantity this Character can buy now. A held item or one in an active
// Offer of the game read is sized to zero, so it is never one.
func (q *quoteResponse) offersNewBuy() bool {
	return q.Rejected == nil && q.Qty != nil && *q.Qty > 0
}

// checkVariant reports a response that is not exactly one Quote variant, so
// a mixed payload is a server failure rather than advice:
//
//   - sell-only (an access decision that offers no new buys): no buy price,
//     plan quantity, net_unit, e_profit, score, full_qty, rejection,
//     insta_buy, capacity reason or remaining buy limit; sell, insta_sell
//     and sell_guidance only for an item whose allocated buys need action,
//     with the guidance carrying the Quote's own sell price;
//   - no proposal: every plan member null and not live_capped;
//   - a proposal: every plan member present, 0 <= qty <= full_qty, live_capped
//     exactly when qty differs from full_qty, and zero e_profit and score
//     when nothing fits (a capped proposal of zero quantity).
//
// Neither buy variant carries sell_guidance. A proposal may still name a
// rejection: the market priced it but a check failed.
func (q *quoteResponse) checkVariant() error {
	if !q.AccessDecision.OffersNewBuys() {
		switch {
		case q.Buy != nil || q.Qty != nil || q.NetUnit != nil || q.EProfit != nil || q.Score != nil || q.FullQty != nil:
			return errors.New("sell-only Quote carries a buy plan")
		case q.Rejected != nil || q.InstaBuy != nil || q.LiveCapped || len(q.CapacityReasons) != 0 || q.RemainingBuyLimit != 0:
			return errors.New("sell-only Quote carries buy advice")
		case q.SellGuidance == nil && (q.Sell != nil || q.InstaSell != nil):
			return errors.New("sell-only Quote prices an item without sell guidance")
		case q.SellGuidance != nil && !equalPtr(q.SellGuidance.Sell, q.Sell):
			return errors.New("sell-only Quote's guidance disagrees with its sell price")
		}
		return nil
	}
	if q.SellGuidance != nil {
		return errors.New("buy Quote carries sell guidance")
	}
	present := 0
	for _, member := range []bool{q.Buy != nil, q.Sell != nil, q.Qty != nil, q.NetUnit != nil, q.EProfit != nil, q.Score != nil, q.FullQty != nil} {
		if member {
			present++
		}
	}
	switch {
	case present == 0:
		if q.LiveCapped {
			return errors.New("quote without a proposal is live_capped")
		}
		return nil
	case present != 7:
		return errors.New("quote carries part of a proposal")
	case *q.Qty < 0 || *q.Qty > *q.FullQty:
		return fmt.Errorf("quote qty %d is outside its full_qty %d", *q.Qty, *q.FullQty)
	case q.LiveCapped != (*q.Qty != *q.FullQty):
		return errors.New("quote live_capped disagrees with its quantities")
	case *q.Qty == 0 && (*q.EProfit != 0 || *q.Score != 0):
		return errors.New("zero-quantity Quote carries a profit or score")
	}
	return nil
}

func equalPtr[T comparable](a, b *T) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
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
		if len(values) != 1 || !slices.Contains([]string{"horizon", "gold", "slots", "active_offers", "membership", "f2p_world"}, name) {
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
	membership := []byte(`"` + query.Get("membership") + `"`)
	req.game, ok = parseGameContext(membership, []byte(query.Get("f2p_world")))
	if !ok {
		return req, "membership and f2p_world are required current game inputs.", false
	}
	if !slotsFit(int(slots), req.activeOffers, req.game.usableSlots()) {
		return req, slotsFitDetail, false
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
