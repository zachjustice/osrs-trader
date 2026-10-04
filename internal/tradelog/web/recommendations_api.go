package web

// recommendations_api.go is issue #158's POST /api/recommendations: one
// Account's Recommendations, derived from the shared Market Snapshot for a
// tier and filtered and sized by that Account's own Personal preferences
// and live inputs, saved before they are sent.
//
// The Account comes only from the Principal the policy layer resolved (a
// verified Browser plus CSRF, or a Plugin bearer holding
// recommendations:read). The request path is cheap by construction: it
// reads one preferences row and the caller's Portfolio through its scoped
// repository, takes a request-owned copy of a published snapshot, applies
// the named personal checks and joint live allocation
// (snapshot.Snapshot.Recommend), and writes one transaction. No
// market fetch, Prefilter rerun, Fill-ladder rebuild or model fit happens
// here.
//
// Success is sent only after the Recommendation, exactly the returned
// Suggestions and the serialized response have committed together
// (journal.UserJournal.ServeRecommendation), and what is sent is the
// stored bytes themselves. Any failure is a generic 500 that leaves no row.
//
// Issue #159 makes the route safe to retry and fair to share. Every request
// carries an Idempotency-Key UUID, scoped by Account, and is identified by a
// hash of its normalized inputs plus the Personal preferences version
// applied (recommendationRequestHash). A key already committed with the
// same hash is answered from the stored bytes -- no snapshot, no limiter, no
// allocation -- and with another hash is a 409. Only a new logical request
// spends the Account's allowance (60/min, burst 10, shared by every Browser
// and Plugin session). The journal's BEGIN IMMEDIATE key check precedes all
// new-request work, so concurrent duplicates across processes replay without
// inspecting a snapshot or spending allowance.
//
// Issue #160 applies the Account's recent buys, acquired inventory, current
// open Offers and occupied Slots before allocation, then reports its own last
// prices on the returned Suggestions. A detached Offer still contributes
// history but does not occupy a Slot or count as open.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/preferences"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

const (
	// maxRecommendationsBodyBytes caps a request. The largest valid body is
	// two 1,000-entry id arrays of 16-digit ids, well under this.
	maxRecommendationsBodyBytes = 64 << 10
	// maxRecommendationExclusions is the most ids skip or holding may
	// each carry.
	maxRecommendationExclusions = 1000
	// maxFreeSlots is the Grand Exchange's Slot count: the most free Slots
	// a request can claim.
	maxFreeSlots = 8
)

const recommendationsBodyMalformedDetail = "Body must be exactly one JSON object with gold and slots, " +
	"optionally skip, holding and horizon_minutes, and no other fields."

// idempotencyKeyHeader names the one request header that identifies a
// logical request (issue #159).
const idempotencyKeyHeader = "Idempotency-Key"

// recommendationRequest is a validated request body.
type recommendationRequest struct {
	gold  int64
	slots int
	// skip and holding are the request's id sets, ascending; an omitted
	// array is empty.
	skip, holding []int64
	// exclude is skip and holding merged.
	exclude map[int64]struct{}
	// horizon is the requested tier, or nil for the saved default.
	horizon *int
}

// recommendationResponse is the exact 200 body. Every field is always
// present; nullable ones appear as null.
type recommendationResponse struct {
	UserID             auth.UserID          `json:"user_id" binding:"required"`
	RecommendationID   int64                `json:"recommendation_id" binding:"required"`
	ScoreGeneratedAtMs int64                `json:"score_generated_at_ms" binding:"required"`
	RequestedAtMs      int64                `json:"requested_at_ms" binding:"required"`
	HorizonMinutes     int                  `json:"horizon_minutes" binding:"required"`
	PreferencesVersion int64                `json:"preferences_version" binding:"required"`
	Items              []recommendationItem `json:"items" binding:"required"`
	RemainingGold      int64                `json:"remaining_gold" binding:"required"`
	RemainingSlots     int                  `json:"remaining_slots" binding:"required"`
	OpenOffers         int                  `json:"open_offers" binding:"required"`
}

// recommendationItem is one returned Suggestion. buy, sell, qty, net_unit,
// e_profit and score are the final, capped values that were saved;
// full_qty is the uncapped order the snapshot priced. insta_buy and
// insta_sell are the market's latest instant prices, null when unknown.
type recommendationItem struct {
	ItemID            int64   `json:"item_id" binding:"required"`
	Name              string  `json:"name" binding:"required"`
	Buy               int64   `json:"buy" binding:"required"`
	Sell              int64   `json:"sell" binding:"required"`
	Qty               int64   `json:"qty" binding:"required"`
	NetUnit           float64 `json:"net_unit" binding:"required"`
	EProfit           float64 `json:"e_profit" binding:"required"`
	Score             float64 `json:"score" binding:"required"`
	InstaBuy          *int64  `json:"insta_buy" binding:"required" extensions:"x-nullable"`
	InstaSell         *int64  `json:"insta_sell" binding:"required" extensions:"x-nullable"`
	LastBuyPrice      *int64  `json:"last_buy_price" binding:"required" extensions:"x-nullable"`
	LastSellPrice     *int64  `json:"last_sell_price" binding:"required" extensions:"x-nullable"`
	FullQty           int64   `json:"full_qty" binding:"required"`
	RemainingBuyLimit int64   `json:"remaining_buy_limit" binding:"required"`
}

// @Summary      Create personal Recommendations
// @Description  Verified Browser with X-CSRF-Token, or a Plugin bearer token whose scope includes recommendations:read (no CSRF; a missing scope is 403 insufficient_scope; a request presenting both a cookie and a bearer token is 400). The Account comes only from that credential: the body names no owner. No query parameters. Content-Type must be application/json. The body is exactly: gold (required; a nonnegative JSON safe integer, current spendable gold already net of commitments), slots (required; integer 0 through 8, the currently free Slots), skip and holding (optional; arrays of at most 1000 distinct positive integer item ids each, never suggested), horizon_minutes (optional; one of the configured trade-horizon tiers, default the Account's saved default Horizon). An unknown, repeated, missing, null, wrongly typed, fractional, unsafe or unconfigured value, or trailing JSON, is a 422 and saves nothing. The Account's Personal preferences are read once (preferences_version names the version applied) and applied to the shared Market Snapshot for the tier: members, blacklist, min_net_margin, and min_profit re-checked after each cap. The joint allocation walks the gp/slot-hr ranking, so the sum of buy times qty never exceeds gold and the item count never exceeds slots; zero gold or zero slots gives an empty items array, and an excluded item never comes back even when nothing is left. A missing, stale, partial or failed snapshot is a 503 and saves nothing; score_generated_at_ms is the snapshot's own score time, requested_at_ms the server's request time. The Recommendation, exactly the returned Suggestions and this response are saved in one transaction before the 200 is sent; any failure is a 500 that saves nothing. remaining_gold echoes validated spendable gold. remaining_slots is the requested net-free Slots capped to eight minus the number of occupied physical Slots; a plausible claim is used as sent. Current non-departed open Offers and acquired inventory from counted Offers are excluded alongside skip and request holding ids; departed historical Offers still contribute fills and prices. The Account's trailing four-hour buys reduce remaining_buy_limit and cap each quantity before ranking, with profit and score recomputed. open_offers counts current non-departed Offers, and last_buy_price and last_sell_price come from this Account's Offer history. No market fetch or model fit happens. Every request carries one Idempotency-Key UUID, scoped by Account. The request is identified by a hash of its normalized inputs -- gold, slots, skip and holding as sets, the resolved horizon_minutes -- and the Personal preferences version applied, so member order, whitespace, id order, an omitted versus empty array, and an omitted versus explicit default Horizon do not change it. A key already answered with the same hash returns the stored 200 body byte for byte (the original recommendation_id, times and items), even after Portfolio changes, scheduler ticks, time passing or a restart, without reading the snapshot or allocating; the same key with any other gold, slots, exclusions, Horizon or preferences version is a 409. Concurrent first attempts with one key commit exactly one Recommendation and all receive it. New requests are limited per Account to 60 per minute with burst 10, shared by its Browser and Plugin sessions; a limited request is a 429 with Retry-After that saves nothing. Every response is Cache-Control: no-store.
// @Tags         recommendations
// @Accept       json
// @Produce      json
// @Security     BrowserSession
// @Security     PluginBearer
// @Param        Idempotency-Key  header  string                    true   "exactly one UUID (8-4-4-4-12 hex, any case) naming this logical request within the Account; missing, repeated or malformed is 422"
// @Param        X-CSRF-Token     header  string                    false  "Browser only: token issued by GET /api/auth/csrf. A Plugin bearer sends none."
// @Param        body             body    RecommendationRequestDoc  true   "live inputs"
// @Success      200  {object}  recommendationResponse
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      409  {object}  errorBody  "the Idempotency-Key already answered a different request for this Account (code idempotency_key_reused); nothing is saved"
// @Failure      413  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody  "more than 60 new requests per minute (burst 10) for this Account across all of its sessions; Retry-After gives the whole seconds to wait, nothing is saved, and a retry of an already answered key is never limited"
// @Failure      500  {object}  errorBody
// @Failure      503  {object}  errorBody  "no usable Market Snapshot for the tier (not ready, missing tier, scheduler error, partial tick, or stale)"
// @Router       /api/recommendations [post]
func (s *Server) handleRecommendations(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	requestedAtMs := nowMS()
	j, ok := s.ownedJournal(w, r, "could not create recommendations")
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/recommendations accepts no query parameters")
		return
	}
	if !hasJSONContentType(r) {
		writeError(w, http.StatusUnprocessableEntity, "Content-Type must be application/json.")
		return
	}
	key, ok := idempotencyKey(r)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "Idempotency-Key must be exactly one UUID.")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRecommendationsBodyBytes))
	if err != nil {
		status, detail := decodeErrorResponse(err, recommendationsBodyMalformedDetail)
		writeError(w, status, detail)
		return
	}
	req, detail, ok := s.decodeRecommendationRequest(body)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, detail)
		return
	}

	// One key at a time per Account in this process: a concurrent duplicate
	// waits here and then replays the first attempt's commit below.
	unlock := s.recommendationKeys.lock(string(j.UserID()) + "/" + key)
	defer unlock()

	stored, err := j.Preferences().Get(r.Context())
	if err != nil {
		var corrupt *journal.CorruptPreferencesError
		switch {
		case errors.Is(err, journal.ErrPreferencesMissing):
			s.logger.Printf("flip web: integrity error: Account has no preferences row")
		case errors.As(err, &corrupt):
			s.logger.Printf("flip web: integrity error: %v", corrupt)
		default:
			s.logger.Printf("flip web: read preferences for recommendations: %v", err)
		}
		writeError(w, http.StatusInternalServerError, "could not create recommendations")
		return
	}
	tier := stored.DefaultHorizonMinutes
	if req.horizon != nil {
		tier = *req.horizon
	}
	hash := recommendationRequestHash(req, tier, stored.Version)

	// The callback runs only after BEGIN IMMEDIATE confirms that no process
	// has committed this key. No snapshot or allowance is consulted for a
	// replay, including one committed while this process waited on the lock.
	var reject func()
	served, err := j.ServeRecommendation(r.Context(), key, hash, func() (journal.ServedRecommendationDraft, error) {
		if s.recommendationAbsent != nil {
			s.recommendationAbsent() // test seam for a first request holding the journal lock
		}
		profile, err := evaluate.PersonalProfile(stored.Preferences)
		if err != nil {
			s.logger.Printf("flip web: integrity error: stored preferences do not form a profile")
			return journal.ServedRecommendationDraft{}, err
		}
		snap, err := s.snapshots.Lookup(tier)
		if err != nil {
			var unavailable *snapshot.UnavailableError
			if errors.As(err, &unavailable) {
				reject = func() {
					writeError(w, http.StatusServiceUnavailable, fmt.Sprintf(
						"No usable market snapshot for the %d-minute horizon (%s); retry after the next scheduler tick.",
						tier, unavailable.Reason))
				}
			} else {
				s.logger.Printf("flip web: look up market snapshot: %v", err)
			}
			return journal.ServedRecommendationDraft{}, err
		}
		tierCfg, err := snapshot.MarketConfig(s.cfg, tier)
		if err != nil {
			s.logger.Printf("flip web: tier %d configuration: %v", tier, err)
			return journal.ServedRecommendationDraft{}, err
		}
		if result := s.limits.recommend.Take(string(j.UserID()), time.Now()); !result.Allowed {
			reject = func() { writeRetryAfter(w, result.RetryAfter) }
			return journal.ServedRecommendationDraft{}, errRecommendationLimited
		}
		offers := j.Offers()
		all, err := offers.AllOffers()
		if err != nil {
			return journal.ServedRecommendationDraft{}, fmt.Errorf("read Portfolio Offers: %w", err)
		}
		occupants, err := offers.SlotOccupants()
		if err != nil {
			return journal.ServedRecommendationDraft{}, fmt.Errorf("read Portfolio Slot occupancy: %w", err)
		}
		portfolio := recommendationPortfolio(all, occupants, requestedAtMs)
		slots := compatibleFreeSlots(req.slots, portfolio.occupied)
		exclude := make(map[int64]struct{}, len(req.exclude)+len(portfolio.holding)+len(portfolio.openItems))
		for id := range req.exclude {
			exclude[id] = struct{}{}
		}
		for id := range portfolio.holding {
			exclude[id] = struct{}{}
		}
		for id := range portfolio.openItems {
			exclude[id] = struct{}{}
		}
		picks := snap.Recommend(snapshot.Live{
			Profile: profile, Exclude: exclude, Gold: req.gold, Slots: slots, RecentBuys: portfolio.recentBuys,
		})
		items, err := recommendationItems(picks, offers, portfolio.recentBuys)
		if err != nil {
			return journal.ServedRecommendationDraft{}, fmt.Errorf("read Portfolio last prices: %w", err)
		}
		response := recommendationResponse{
			UserID:             j.UserID(),
			ScoreGeneratedAtMs: snap.GeneratedAtMs(),
			RequestedAtMs:      requestedAtMs,
			HorizonMinutes:     tier,
			PreferencesVersion: stored.Version,
			Items:              items,
			RemainingGold:      req.gold,
			RemainingSlots:     slots,
			OpenOffers:         portfolio.openOffers,
		}
		appliedReq := req
		appliedReq.slots = slots
		scoreMs, version := snap.GeneratedAtMs(), stored.Version
		return journal.ServedRecommendationDraft{
			Record: journal.RecommendationRecord{
				CreatedAtMs: requestedAtMs, ScoreGeneratedAtMs: &scoreMs,
				// Served rows are their own stratum (issue #165), whatever
				// Config.Semantics the legacy scheduler stamps.
				Source: journal.SourceRecommendation, GitSHA: s.gitSHA, Semantics: journal.SemanticsServedRecommendation,
				Config: appliedConfig(tierCfg, stored.Preferences, appliedReq), PreferencesVersion: &version,
			},
			Suggestions: suggestionRows(picks),
			Render: func(recommendationID int64) ([]byte, error) {
				response.RecommendationID = recommendationID
				return json.Marshal(response)
			},
		}, nil
	})
	if reject != nil {
		reject()
		return
	}
	if errors.Is(err, journal.ErrRequestKeyConflict) {
		writeIdempotencyConflict(w)
		return
	}
	if err != nil {
		s.logRecommendationFailure("save recommendation", err)
		writeError(w, http.StatusInternalServerError, "could not create recommendations")
		return
	}
	writeStoredRecommendation(w, served.Response)
}

var errRecommendationLimited = errors.New("recommendation allowance exhausted")

// idempotencyKey returns the request's one Idempotency-Key in canonical
// lowercase form, or false when it is missing, repeated or not a UUID.
func idempotencyKey(r *http.Request) (string, bool) {
	values := r.Header.Values(idempotencyKeyHeader)
	if len(values) != 1 {
		return "", false
	}
	return canonicalUUID(values[0])
}

// recommendationRequestHash is the stable identity of one logical request:
// a SHA-256 over a canonical encoding of the validated inputs and the
// Personal preferences version they were applied with. The decoded values,
// not the bytes, are hashed, so member order, whitespace and number
// spelling cannot change it; skip and holding are hashed as ascending sets,
// an omitted array as an empty one, and the Horizon as the tier actually
// resolved, so an omitted horizon_minutes and the saved default spelled out
// are one request under one preferences version. Any change to gold, Slots,
// either exclusion set, the Horizon or the version is a different request.
// The format tag lets a later encoding change never collide with this one.
func recommendationRequestHash(req recommendationRequest, tier int, preferencesVersion int64) string {
	canonical, err := json.Marshal(struct {
		Format             string  `json:"format"`
		Gold               int64   `json:"gold"`
		Slots              int     `json:"slots"`
		Skip               []int64 `json:"skip"`
		Holding            []int64 `json:"holding"`
		HorizonMinutes     int     `json:"horizon_minutes"`
		PreferencesVersion int64   `json:"preferences_version"`
	}{
		Format: "recommendation-request/v1",
		Gold:   req.gold, Slots: req.slots,
		Skip: sortedIDs(req.skip), Holding: sortedIDs(req.holding),
		HorizonMinutes: tier, PreferencesVersion: preferencesVersion,
	})
	if err != nil {
		// Unreachable: every member is a plain integer or integer slice.
		panic(fmt.Sprintf("flip web: encode recommendation request: %v", err))
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func sortedIDs(ids []int64) []int64 {
	out := append([]int64{}, ids...)
	slices.Sort(out)
	return out
}

// answerServedRecommendation answers a key this Account already committed:
// the stored bytes when the hash matches, otherwise the 409.
func (s *Server) answerServedRecommendation(w http.ResponseWriter, prior journal.ServedRecommendation, hash string) {
	if prior.RequestHash != hash {
		writeIdempotencyConflict(w)
		return
	}
	writeStoredRecommendation(w, prior.Response)
}

func writeIdempotencyConflict(w http.ResponseWriter) {
	writeErrorCode(w, http.StatusConflict, "idempotency_key_reused",
		"This Idempotency-Key already answered a different request; use a new key for new inputs.")
}

// writeStoredRecommendation sends committed response bytes unchanged.
func writeStoredRecommendation(w http.ResponseWriter, response []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(response)
}

func (s *Server) logRecommendationFailure(what string, err error) {
	if !errors.Is(err, context.Canceled) {
		s.logger.Printf("flip web: %s: %v", what, err)
	}
}

// takeRecommendationBudget charges one new logical request against the
// Account's allowance (issue #159), answering 429 with Retry-After when it
// is spent. It runs only after a retry has had its chance to be answered
// from the journal, so a replay is never limited, and before anything is
// allocated or written, so a limited request saves nothing.
func (s *Server) takeRecommendationBudget(w http.ResponseWriter, userID auth.UserID, now time.Time) bool {
	if res := s.limits.recommend.Take(string(userID), now); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return false
	}
	return true
}

// requestKeyLocks serializes requests that share one Account's
// Idempotency-Key within this process. An entry lives only while a request
// holds or waits for it, so the map is bounded by in-flight requests.
type requestKeyLocks struct {
	mu   sync.Mutex
	held map[string]*requestKeyLock
}

type requestKeyLock struct {
	mu   sync.Mutex
	refs int
}

// lock blocks until no other request holds key, and returns its release.
func (l *requestKeyLocks) lock(key string) (unlock func()) {
	l.mu.Lock()
	if l.held == nil {
		l.held = map[string]*requestKeyLock{}
	}
	entry := l.held[key]
	if entry == nil {
		entry = &requestKeyLock{}
		l.held[key] = entry
	}
	entry.refs++
	l.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.held, key)
		}
		l.mu.Unlock()
	}
}

// len is the number of keys currently held or awaited.
func (l *requestKeyLocks) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.held)
}

// decodeRecommendationRequest validates body completely before anything
// personal is read, returning the 422 detail for the first violation.
func (s *Server) decodeRecommendationRequest(body []byte) (recommendationRequest, string, bool) {
	var req recommendationRequest
	if !singleJSONValue(body) {
		return req, recommendationsBodyMalformedDetail, false
	}
	var rawGold, rawSlots, rawSkip, rawHolding, rawHorizon json.RawMessage
	if err := decodeClosedObject(body, map[string]*json.RawMessage{
		"gold": &rawGold, "slots": &rawSlots, "skip": &rawSkip, "holding": &rawHolding, "horizon_minutes": &rawHorizon,
	}); err != nil {
		return req, recommendationsBodyMalformedDetail, false
	}

	gold, ok := parseExactInt(rawGold)
	if rawGold == nil || !ok || gold < 0 || gold > journal.MaxSafeInteger {
		return req, "gold is required and must be an integer from 0 to 9007199254740991.", false
	}
	slots, ok := parseExactInt(rawSlots)
	if rawSlots == nil || !ok || slots < 0 || slots > maxFreeSlots {
		return req, "slots is required and must be an integer from 0 to 8.", false
	}
	req.gold, req.slots = gold, int(slots)

	req.exclude = map[int64]struct{}{}
	for _, field := range []struct {
		name string
		raw  json.RawMessage
	}{{"skip", rawSkip}, {"holding", rawHolding}} {
		if field.raw == nil {
			continue
		}
		ids, ok := parseItemIDSet(field.raw)
		if !ok {
			return req, field.name + " must be an array of at most 1000 distinct positive integer item ids.", false
		}
		for _, id := range ids {
			req.exclude[id] = struct{}{}
		}
		if field.name == "skip" {
			req.skip = ids
		} else {
			req.holding = ids
		}
	}

	if rawHorizon != nil {
		horizon, ok := parseExactInt(rawHorizon)
		if !ok || !slices.Contains(s.horizonTiers(), int(horizon)) || int64(int(horizon)) != horizon {
			return req, "horizon_minutes must be one of " + config.FormatTiers(s.horizonTiers()) + ".", false
		}
		h := int(horizon)
		req.horizon = &h
	}
	return req, "", true
}

// parseItemIDSet reads one JSON array of distinct positive safe-integer
// item ids, at most maxRecommendationExclusions long.
func parseItemIDSet(raw json.RawMessage) ([]int64, bool) {
	if len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || len(items) > maxRecommendationExclusions {
		return nil, false
	}
	ids := make([]int64, 0, len(items))
	seen := make(map[int64]struct{}, len(items))
	for _, item := range items {
		id, ok := parseExactInt(item)
		if !ok || id < 1 || id > journal.MaxSafeInteger {
			return nil, false
		}
		if _, dup := seen[id]; dup {
			return nil, false
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids, true
}

// recommendationItems is the response's items, always a non-nil array.
// Prices are read through this caller's Account-scoped Offer repository.
func recommendationItems(picks []evaluate.Pick, offers *journal.Offers, recentBuys map[int64]int64) ([]recommendationItem, error) {
	items := make([]recommendationItem, 0, len(picks))
	for _, p := range picks {
		q := p.Quote
		lastBuy, err := offers.LastBuyPrice(p.Eval.Item.ID)
		if err != nil {
			return nil, err
		}
		lastSell, err := offers.LastSellPrice(p.Eval.Item.ID)
		if err != nil {
			return nil, err
		}
		items = append(items, recommendationItem{
			ItemID: p.Eval.Item.ID, Name: p.Eval.Item.Name,
			Buy: int64(q.Buy), Sell: int64(q.Sell), Qty: int64(q.Qty),
			NetUnit: q.NetUnit, EProfit: q.EProfit(), Score: q.Score(),
			InstaBuy: p.Eval.LatestHigh, InstaSell: p.Eval.LatestLow,
			LastBuyPrice: lastBuy, LastSellPrice: lastSell,
			FullQty:           int64(p.Eval.Best.Qty),
			RemainingBuyLimit: evaluate.RemainingBuyLimit(p.Eval.Item.Limit, recentBuys[p.Eval.Item.ID]),
		})
	}
	return items, nil
}

type recommendationPortfolioState struct {
	recentBuys map[int64]int64
	holding    map[int64]struct{}
	openItems  map[int64]struct{}
	openOffers int
	occupied   int
}

// recommendationPortfolio derives live facts only from counted Offers. A
// Departure removes an open Offer from the current set and frees its Slot,
// but its acquired units remain in inventory and its recent fills still
// consume the buy limit. Occupancy counts physical Slots, not Offer rows:
// missing Departure evidence can leave multiple rows in one Slot.
func recommendationPortfolio(all []journal.Offer, occupants [][]journal.Offer, nowMs int64) recommendationPortfolioState {
	p := recommendationPortfolioState{
		recentBuys: map[int64]int64{}, holding: map[int64]struct{}{}, openItems: map[int64]struct{}{},
	}
	for _, slot := range occupants {
		if len(slot) != 0 {
			p.occupied++
		}
	}
	balance := map[int64]*big.Int{}
	sinceMs := nowMs - int64(evaluate.BuyLimitWindowHours*60*60*1000)
	for _, o := range all {
		if o.QtyFilled > 0 {
			b := balance[o.ItemID]
			if b == nil {
				b = new(big.Int)
				balance[o.ItemID] = b
			}
			qty := big.NewInt(o.QtyFilled)
			if o.IsBuy {
				b.Add(b, qty)
			} else {
				b.Sub(b, qty)
			}
			if o.IsBuy && offerEffectiveAtMs(o) >= sinceMs {
				previous := p.recentBuys[o.ItemID]
				if o.QtyFilled >= journal.MaxSafeInteger-previous {
					p.recentBuys[o.ItemID] = journal.MaxSafeInteger
				} else {
					p.recentBuys[o.ItemID] = previous + o.QtyFilled
				}
			}
		}
		if !o.Departed && (o.State == "BUYING" || o.State == "SELLING") {
			p.openOffers++
			p.openItems[o.ItemID] = struct{}{}
		}
	}
	for id, qty := range balance {
		if qty.Sign() > 0 {
			p.holding[id] = struct{}{}
		}
	}
	return p
}

func offerEffectiveAtMs(o journal.Offer) int64 {
	if o.CompletedAtMs != nil {
		return *o.CompletedAtMs
	}
	if o.PostedAtMs != nil {
		return *o.PostedAtMs
	}
	return 0
}

// compatibleFreeSlots trusts a plausible claim because slots is already
// net of occupancy; it only caps a claim that exceeds known free capacity.
func compatibleFreeSlots(claim, occupied int) int {
	capacity := maxFreeSlots - occupied
	if capacity < 0 {
		capacity = 0
	}
	if claim < 0 {
		return 0
	}
	return min(claim, capacity)
}

// suggestionRows are the saved Suggestions: exactly the returned picks, at
// their final capped buy, sell and quantity, with the capped Quote's own
// profit, probabilities, sizing and windows.
func suggestionRows(picks []evaluate.Pick) []journal.Suggestion {
	rows := make([]journal.Suggestion, 0, len(picks))
	for _, p := range picks {
		q := p.Quote
		pBuyLCB, pSellLCB := q.PBuy.LCB(), q.RT.Est.LCB()
		essBuy, essSell := q.PBuy.NEff, q.RT.Est.NEff
		sellWindow := q.SellWindowH
		rows = append(rows, journal.Suggestion{
			ItemID: p.Eval.Item.ID, Name: p.Eval.Item.Name,
			BuyPrice: int64(q.Buy), SellPrice: int64(q.Sell), Qty: int64(q.Qty),
			NetUnit: q.NetUnit, EProfit: q.EProfit(),
			PBuy: q.PBuy.P, PSell: q.RT.Est.P,
			PBuyLCB: &pBuyLCB, PSellLCB: &pSellLCB,
			EssBuy: &essBuy, EssSell: &essSell,
			Q: q.Q, HorizonHours: q.HorizonH,
			SellWindowHours: &sellWindow, ExpectedHoldH: q.RT.HoldH,
			ExpectedBuyWaitH: q.BuyWaitH,
		})
	}
	return rows
}

// appliedConfig is the configuration a saved Recommendation records: the
// tier's Account-free market configuration with the values this request
// actually applied -- the Account's Personal preferences and its live gold
// and Slots -- written over the cleared ones, so the row says what produced
// it.
func appliedConfig(tierCfg *config.Config, p preferences.Preferences, req recommendationRequest) map[string]any {
	applied := *tierCfg
	applied.AvailableGold = req.gold
	applied.NSlots = req.slots
	applied.Members = p.Members
	applied.BlacklistIDs = slices.Clone(p.BlacklistIDs)
	applied.MinNetMargin = p.MinNetMargin
	applied.MinProfitPerSlot = p.MinProfitPerSlot
	return config.ToJSONMap(&applied)
}
