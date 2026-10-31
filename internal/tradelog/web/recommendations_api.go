package web

// recommendations_api.go is POST /api/recommendations: one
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
// The route is safe to retry and fair to share. Every request
// carries an Idempotency-Key UUID, scoped by Account and Character, and is
// identified by a hash of its normalized inputs plus the Personal preferences
// version applied (recommendationRequestHash). A key already committed with
// the same hash is answered from the stored bytes -- no snapshot, no limiter,
// no allocation -- and with another hash is a 409. Stored bytes are still
// advice, so the Character's current assignment is read before every request,
// replays included: losing a slot stops advice on the very next request. Only a new logical request
// spends the Account's allowance (60/min, burst 24, shared by every Browser
// and Plugin session). A bounded preflight lane covers authentication and
// replay checks. Allowance is checked there without spending it; the request
// then leaves the preflight lane to wait for a work slot, and the token is
// taken once it holds one.
// Scoring and the allowance run outside the journal's write lock. The write lock covers only the key's second
// check and the commit: a
// concurrent duplicate in this process waits on its key and replays without
// inspecting a snapshot or spending allowance, and one in another process
// may build and spend too, but commits nothing and replays the first commit.
//
// Personal advice trusts the client's spendable gold, free Slots and complete
// active Offer snapshot. Shared monotonic, deduplicated history supplies unsold
// holdings, the trailing-four-hour buy-limit estimate and this Account's prices.
// Neither journal occupancy nor stale open states can override live input.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/zachjustice/osrs-trader/internal/access"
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
	"required active_offers, optionally skip, holding and horizon_minutes, and no other fields."

// idempotencyKeyHeader names the one request header that identifies a
// logical request.
const idempotencyKeyHeader = "Idempotency-Key"

// recommendationRequest is a validated request body.
type recommendationRequest struct {
	gold  int64
	slots int
	game  gameContext
	// skip and holding are the request's id sets, ascending; an omitted
	// array is empty.
	skip, holding []int64
	activeOffers  []activeOffer
	// exclude is skip and holding merged.
	exclude map[int64]struct{}
	// horizon is the requested tier, or nil for the saved default.
	horizon *int
}

// recommendationResponse is the exact 200 body. Every field is always
// present; nullable ones appear as null.
type recommendationResponse struct {
	AccessDecision     access.Decision       `json:"access_decision" binding:"required"`
	BillingNotice      *access.BillingNotice `json:"billing_notice" binding:"required" extensions:"x-nullable"`
	Allowance          *access.Allowance     `json:"allowance" binding:"required" extensions:"x-nullable"`
	CharacterID        string                `json:"character_id,omitempty" binding:"required"`
	UserID             auth.UserID           `json:"user_id" binding:"required"`
	RecommendationID   int64                 `json:"recommendation_id" binding:"required"`
	ScoreGeneratedAtMs int64                 `json:"score_generated_at_ms" binding:"required"`
	RequestedAtMs      int64                 `json:"requested_at_ms" binding:"required"`
	HorizonMinutes     int                   `json:"horizon_minutes" binding:"required"`
	PreferencesVersion int64                 `json:"preferences_version" binding:"required"`
	Items              []recommendationItem  `json:"items" binding:"required"`
	SellGuidance       []sellGuidance        `json:"sell_guidance" binding:"required"`
	RemainingGold      int64                 `json:"remaining_gold" binding:"required"`
	RemainingSlots     int                   `json:"remaining_slots" binding:"required"`
	OpenOffers         int                   `json:"open_offers" binding:"required"`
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
// @Description  Verified Browser with X-CSRF-Token, or Plugin bearer with recommendations:read. The Character comes from the path and is resolved inside the caller's Account before the query, any other path record or the body is read: an unknown Character and another Account's get the same 404 not_found. The response names it as character_id. The current Character access decision is checked before new or replayed advice; a linked inactive Character receives 403 character_inactive, whose character member is that Character as detection shows it now. The response carries access_decision, billing_notice and allowance. Owner comes only from the Principal. A missing scope is 403 insufficient_scope; a request presenting both a cookie and a bearer token is 400. No query. JSON body: required gold (spendable, nonnegative safe integer), slots (free, 0-8), membership (current game signal: member or f2p), f2p_world (current world restriction), active_offers (complete current BUYING and SELLING snapshot, explicit [] for none); optional skip and holding (manual additional exclusion sets, at most 1000 distinct positive safe item ids), horizon_minutes (configured tier, defaults to saved preference). Each active Offer is exactly slot (0-7, distinct), item_id (positive safe integer), is_buy (boolean); terminal or cancelled Offers awaiting collection are inactive but consume the client's free Slots. slots plus the number of active Offers must not exceed the usable Slots (8 for a member Character, otherwise 3). Missing, null, repeated, unknown or malformed fields return 422. The Plugin waits for its first complete game-state read; it sends no historical holding set. Gold and free Slots are used directly. Active count and excluded item ids come from that snapshot alone; stale journal Offers never add exclusions. Shared counted cumulative Offer evidence derives unsold holdings, including prior devices and partial fills; sales consume earlier purchases. Departures, collection and logout never erase held units. The Character's trailing-four-hour buys cap the estimated remaining buy limit; its recorded history supplies last prices. Personal preferences and joint allocation apply to a usable Market Snapshot (503 otherwise); zero gold or Slots yields []. Saved config includes effective personal context and preferences. One Idempotency-Key UUID per logical request, scoped by Account and Character. Normalized gold, slots, membership, f2p_world, active_offers sorted by Slot, skip/holding sets, resolved Horizon and preferences version define its hash. History changes do not change the request hash. Same key and hash replays the committed response bytes, including original id and times, without snapshot work, but only while the current access decision's state matches the one in the stored bytes; a missing recorded state or different inputs return 409. Recommendation, Suggestions and response commit atomically before 200. For the Character on the free slot, the same transaction opens the Account's Usage window when none is current (ending exactly 24 hours later; later requests never extend it) and records each Suggestion as an idea for this Character and item in that window, one idea however often it is served there; allowance is the Account's usage after that write. A replay meters nothing. The access decision a new response is served under is read in that same transaction: once the Account's current window holds ten or more uses (ideas served earlier may still be acted on, so the count can exceed ten), the state is free_exhausted and the response has empty items, saves no Suggestions and records no idea. Its sell_guidance lists this Character's allocated Holdings needing action, by item: units of allocated buys that FIFO matching of recorded sales has not sold, less the unsold remainder of active sell Offers in active_offers (an active sell the server has not yet recorded covers every unit of its item), and active_buy_offers, the allocated buy Offers still active in active_offers; sell is the Snapshot's proposed sell price or null. It never carries a buy price, buy quantity or buy plan and continues across later windows until the units are sold. sell_guidance is [] for every other response. New requests are limited to 60/minute, burst 24 per Account, with Retry-After on 429. Every response is Cache-Control: no-store.
// @Tags         recommendations
// @Accept       json
// @Produce      json
// @Security     BrowserSession
// @Security     PluginBearer
// @Param        character_id  path  string  true  "Opaque id of one of the caller's Characters"
// @Param        Idempotency-Key  header  string                    true   "exactly one UUID (8-4-4-4-12 hex, any case) naming this logical request within the Account and Character; missing, repeated or malformed is 422"
// @Param        X-CSRF-Token     header  string                    false  "Browser only: token issued by GET /api/auth/csrf. A Plugin bearer sends none."
// @Param        body             body    RecommendationRequestDoc  true   "live inputs"
// @Success      200  {object}  recommendationResponse
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  adviceForbiddenBody  "inactive Character (character_inactive, carrying the Character with its current access_decision, billing_notice, allowance and slot_capacity), or insufficient scope (insufficient_scope, the plain error body)"
// @Failure      404  {object}  errorBody  "unknown or foreign Character (indistinguishable)"
// @Failure      409  {object}  errorBody  "the Idempotency-Key already answered a different request for this Account and Character (code idempotency_key_reused; nothing is saved), or the Character's access decision changed since the stored response was committed (code access_changed); start a new logical request under a fresh Idempotency-Key"
// @Failure      413  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody  "more than 60 new requests per minute (burst 24) for this Account across all of its sessions; allowance is checked without charge before the work queue and charged after admission, where a concurrent request can win the last token; Retry-After gives the whole seconds to wait, nothing is saved, and a retry of an already answered key is never limited"
// @Failure      500  {object}  errorBody
// @Failure      503  {object}  errorBody  "no usable Market Snapshot for the tier (not ready, missing tier, scheduler error, partial tick, or stale), or server_busy when either the bounded preflight lane or work queue is full (spending no allowance) or the response has not begun 20 seconds after the request arrived (it may have saved the Recommendation, which a retry with the same Idempotency-Key replays)"
// @Router       /api/characters/{character_id}/recommendations [post]
func (s *Server) handleRecommendations(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	requestedAtMs := nowMS()
	j, pf, ok := s.ownedPortfolio(w, r, "could not create recommendations")
	if !ok {
		return
	}
	decision, allowed := s.adviceDecision(w, r, j, pf)
	if !allowed {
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

	// One key at a time per Account and Character in this process: a
	// concurrent duplicate waits here and then replays the first attempt's
	// commit below.
	unlock := s.recommendationKeys.lock(string(j.UserID()) + "/" + pf.CharacterID() + "/" + key)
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
	hash := recommendationRequestHash(pf.CharacterID(), req, tier, stored.Version)

	// The callback runs outside the journal write lock, only after the key
	// read absent, so a request beyond the allowance is refused without
	// waiting for that lock or a work slot. No snapshot or allowance is consulted for a
	// key already committed. The journal may call it again when the
	// AdviceGate moved before the commit; the allowance is charged once.
	var reject func()
	charged := false
	workAcquired := false
	defer func() {
		if workAcquired {
			s.inFlight.release()
		}
	}()
	served, err := pf.ServeRecommendation(r.Context(), key, hash, nowMS, func(gate journal.AdviceGate) (journal.ServedRecommendationDraft, error) {
		decision := gatedDecision(decision, gate)
		if s.recommendationAbsent != nil {
			s.recommendationAbsent() // test seam after the unlocked gate read, before commit rechecks it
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
		if !charged && !workAcquired {
			if result := s.limits.recommend.Check(string(j.UserID()), time.Now()); !result.Allowed {
				reject = func() { writeRetryAfter(w, result.RetryAfter) }
				return journal.ServedRecommendationDraft{}, errRecommendationLimited
			}
		}
		if !workAcquired {
			// Wait for work outside preflight: an admitted request queued
			// behind scoring would otherwise keep other Accounts' replays and
			// 429s out of the lane (#468).
			releaseRecommendationPreflight(r)
			waitStart := time.Now()
			admitted := s.inFlight.acquire(r.Context().Done())
			recordWorkWait(r, time.Since(waitStart))
			if !admitted {
				reject = func() { writeServerBusy(w) }
				return journal.ServedRecommendationDraft{}, errRecommendationBusy
			}
			workAcquired = true
		}
		if !charged {
			if result := s.limits.recommend.Take(string(j.UserID()), time.Now()); !result.Allowed {
				reject = func() { writeRetryAfter(w, result.RetryAfter) }
				return journal.ServedRecommendationDraft{}, errRecommendationLimited
			}
			charged = true
		}
		tierCfg, err := snapshot.MarketConfig(s.cfg, tier)
		if err != nil {
			s.logger.Printf("flip web: tier %d configuration: %v", tier, err)
			return journal.ServedRecommendationDraft{}, err
		}
		offers := pf.Offers()
		all, err := offers.AllOffers()
		if err != nil {
			return journal.ServedRecommendationDraft{}, fmt.Errorf("read Portfolio Offers: %w", err)
		}
		portfolio, err := readPersonalContext(stored, offers, all, req.activeOffers, req.game, requestedAtMs)
		if err != nil {
			return journal.ServedRecommendationDraft{}, fmt.Errorf("read personal context: %w", err)
		}
		profile, err := portfolio.profile()
		if err != nil {
			return journal.ServedRecommendationDraft{}, err
		}
		personalPrefs := portfolio.preferences.Preferences
		personalPrefs.Members = req.game.effectiveMembers()
		slots := req.slots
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
		var picks []evaluate.Pick
		guidance := []sellGuidance{}
		if decision.OffersNewBuys() {
			picks = snap.Recommend(snapshot.Live{
				Profile: profile, Exclude: exclude, Gold: req.gold, Slots: slots, RecentBuys: portfolio.recentBuys,
			})
		} else {
			holdings, err := offers.AllocatedHoldings(liveOffers(req.activeOffers))
			if err != nil {
				return journal.ServedRecommendationDraft{}, fmt.Errorf("read allocated Holdings: %w", err)
			}
			guidance = recommendationSellGuidance(holdings, snap)
		}
		items, err := recommendationItems(picks, portfolio)
		if err != nil {
			return journal.ServedRecommendationDraft{}, fmt.Errorf("read Portfolio last prices: %w", err)
		}
		response := recommendationResponse{
			AccessDecision:     decision.AccessDecision,
			BillingNotice:      decision.BillingNotice,
			CharacterID:        pf.CharacterID(),
			UserID:             j.UserID(),
			ScoreGeneratedAtMs: snap.GeneratedAtMs(),
			RequestedAtMs:      requestedAtMs,
			HorizonMinutes:     tier,
			PreferencesVersion: stored.Version,
			Items:              items,
			SellGuidance:       guidance,
			RemainingGold:      req.gold,
			RemainingSlots:     slots,
			OpenOffers:         portfolio.openOffers,
		}
		appliedReq := req
		appliedReq.slots = slots
		scoreMs, version := snap.GeneratedAtMs(), stored.Version
		appliedConfig := appliedPersonalConfig(tierCfg, personalPrefs, appliedReq, portfolio)
		appliedConfig["access_decision"] = decision.AccessDecision
		ideas := make([]int64, 0, len(picks))
		for _, p := range picks {
			ideas = append(ideas, p.Eval.Item.ID)
		}
		return journal.ServedRecommendationDraft{
			Record: journal.RecommendationRecord{
				CreatedAtMs: requestedAtMs, ScoreGeneratedAtMs: &scoreMs,
				// Served rows are their own stratum.
				Source: journal.SourceRecommendation, GitSHA: s.gitSHA, Semantics: journal.SemanticsServedRecommendation,
				Config: appliedConfig, PreferencesVersion: &version,
			},
			Suggestions: suggestionRows(picks),
			Meter:       &journal.AdviceMeter{ServedAtMs: gate.ServedAtMs, Ideas: ideas},
			Render: func(recommendationID int64, usage *journal.FreeUsage) ([]byte, error) {
				response.RecommendationID = recommendationID
				response.Allowance = allowanceOf(usage)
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
	// The transaction and any cross-process replay may have waited while the
	// Account released or reassigned this Character.
	current, ok := s.adviceDecision(w, r, j, pf)
	if !ok {
		return
	}
	var committed struct {
		AccessDecision access.Decision `json:"access_decision"`
	}
	if err := json.Unmarshal(served.Response, &committed); err != nil {
		s.logRecommendationFailure("decode saved access decision", err)
		writeError(w, http.StatusInternalServerError, "could not create recommendations")
		return
	}
	if committed.AccessDecision.State == "" || committed.AccessDecision.State != current.AccessDecision.State {
		writeErrorCode(w, http.StatusConflict, "access_changed", "Character access changed; request fresh advice.")
		return
	}
	writeStoredRecommendation(w, served.Response)
}

var errRecommendationLimited = errors.New("recommendation allowance exhausted")
var errRecommendationBusy = errors.New("recommendation work queue full")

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
// an omitted optional set as an empty one, active Offers by ascending Slot,
// and the Horizon as the tier actually
// resolved, so an omitted horizon_minutes and the saved default spelled out
// are one request under one preferences version. Any change to gold, Slots,
// active Offers, either exclusion set, the Horizon or the version is a different request.
// The Character the path named is part of the request too, so a key first
// answered for one route never replays bytes that name another Character; it
// is omitted for an unscoped route, whose hashes are unchanged.
// The format tag lets a later encoding change never collide with this one.
func recommendationRequestHash(characterID string, req recommendationRequest, tier int, preferencesVersion int64) string {
	canonical, err := json.Marshal(struct {
		Format             string        `json:"format"`
		CharacterID        string        `json:"character_id,omitempty"`
		Gold               int64         `json:"gold"`
		Slots              int           `json:"slots"`
		Skip               []int64       `json:"skip"`
		ActiveOffers       []activeOffer `json:"active_offers"`
		Game               gameContext   `json:"game"`
		Holding            []int64       `json:"holding"`
		HorizonMinutes     int           `json:"horizon_minutes"`
		PreferencesVersion int64         `json:"preferences_version"`
	}{
		Format: "recommendation-request/v3", CharacterID: characterID, Game: req.game,
		Gold: req.gold, Slots: req.slots,
		Skip: sortedIDs(req.skip), ActiveOffers: req.activeOffers, Holding: sortedIDs(req.holding),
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
// Account's allowance, answering 429 with Retry-After when it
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

// requestKeyLocks serializes requests that share one Account and Character's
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

// tryLock leaves a key undisturbed when another caller is already using it.
func (l *requestKeyLocks) tryLock(key string) (unlock func(), ok bool) {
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
	if !entry.mu.TryLock() {
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.held, key)
		}
		l.mu.Unlock()
		return nil, false
	}
	return func() {
		entry.mu.Unlock()
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.held, key)
		}
		l.mu.Unlock()
	}, true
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
	var rawGold, rawSlots, rawSkip, rawHolding, rawActive, rawHorizon, rawMembership, rawF2PWorld json.RawMessage
	if err := decodeClosedObject(body, map[string]*json.RawMessage{
		"gold": &rawGold, "slots": &rawSlots, "skip": &rawSkip, "active_offers": &rawActive, "holding": &rawHolding, "horizon_minutes": &rawHorizon,
		"membership": &rawMembership, "f2p_world": &rawF2PWorld,
	}); err != nil {
		return req, recommendationsBodyMalformedDetail, false
	}
	var gameOK bool
	req.game, gameOK = parseGameContext(rawMembership, rawF2PWorld)
	if !gameOK {
		return req, "membership and f2p_world are required current game inputs.", false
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

	req.activeOffers, ok = parseActiveOffers(rawActive)
	if !ok {
		return req, activeOffersDetail, false
	}
	if !slotsFit(req.slots, req.activeOffers, req.game.usableSlots()) {
		return req, slotsFitDetail, false
	}
	req.exclude = map[int64]struct{}{}
	if rawSkip != nil {
		req.skip, ok = parseItemIDSet(rawSkip)
		if !ok {
			return req, "skip must be an array of at most 1000 distinct positive integer item ids.", false
		}
		for _, id := range req.skip {
			req.exclude[id] = struct{}{}
		}
	}

	if rawHolding != nil {
		req.holding, ok = parseItemIDSet(rawHolding)
		if !ok {
			return req, "holding must be an array of at most 1000 distinct positive integer item ids.", false
		}
		for _, id := range req.holding {
			req.exclude[id] = struct{}{}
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
func recommendationItems(picks []evaluate.Pick, personal personalContext) ([]recommendationItem, error) {
	items := make([]recommendationItem, 0, len(picks))
	for _, p := range picks {
		q := p.Quote
		lastBuy, lastSell, err := personal.lastPrices(p.Eval.Item.ID)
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
			RemainingBuyLimit: evaluate.RemainingBuyLimit(p.Eval.Item.Limit, personal.recentBuys[p.Eval.Item.ID]),
		})
	}
	return items, nil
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
