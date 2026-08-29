package web

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/tradelog/offers"
)

// -- GET /api/recommendations ------------------------------------------------
//
// handleRecommendations answers the RuneLite plugin's real question --
// "given what I actually have right now, what should I trade next?" -- by
// re-running allocation fresh on every request against the CALLER's own
// gold (required, never guessed -- see parseGoldQuery) and skip/holding
// sets, instead of against whatever the server itself last thought was
// available. Allocation is a running walk that deducts each pick's cost
// from a shared balance (AllocateLive's own doc comment), so item 3's size
// depends on whether items 1 and 2 got bought -- something only the
// plugin's own session state (its skip list, its already-holding list, its
// live inventory count) knows. The server can't derive that on its own, so
// a caller that wants a portfolio sized to what's ACTUALLY still available
// must supply its own numbers on every call.
//
// It deliberately does not re-fetch or re-score: RunPipelineTick already
// paid for the wiki fetch and the evaluate() pass and cached the passing
// subset as s.liveShortlistPicks. This handler only re-runs the cheap
// allocation walk over that cache -- the same re-fit refreshLiveBudget
// performs after every offer push, just parameterised by the CALLER's
// gold/slots instead of a value the server cached itself. run_id/
// generated_at, by contrast, DO come from that cache (s.liveShortlists) --
// they name which scored evaluated set this response was allocated from,
// so the caller can tell how old the underlying scores are.
//
// @Summary      Get the current live shortlist, sized against the caller's gold/slots
// @Description  Never re-fetches or re-scores on its own -- only the scheduler's periodic tick does that. Drops items the caller reports as skipped/held and re-sizes the rest against the caller's own gold/slot numbers.
// @Tags         shortlist
// @Produce      json
// @Param        gold     query     int     true   "Caller's current gold, non-negative"
// @Param        slots    query     int     false  "Override for remaining GE slots (defaults to live-computed value)"
// @Param        skip     query     string  false  "Comma-separated item ids to exclude"
// @Param        holding  query     string  false  "Comma-separated item ids to exclude (merged with skip)"
// @Param        horizon  query     int     false  "Trade-horizon tier in minutes, covering both legs (config's trade_horizon_minutes; shipped list 30, 60, 240, 480). Absent means the configured default tier; a value that is not a configured tier is a 422, never snapped to the nearest." Enums(30, 60, 240, 480)
// @Success      200  {object}  liveShortlistState
// @Failure      422  {object}  ErrorDetail
// @Failure      500  {object}  ErrorDetail
// @Failure      503  {object}  ErrorDetail  "no evaluate() pipeline available"
// @Router       /api/recommendations [get]
func (s *Server) handleRecommendations(w http.ResponseWriter, r *http.Request) {
	if s.hooks == nil {
		writeError(w, http.StatusServiceUnavailable, "Server started without a config; no evaluate() pipeline available")
		return
	}

	q := r.URL.Query()

	gold, ok := parseGoldQuery(q.Get("gold"))
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "gold must be a non-negative integer")
		return
	}

	// Optional here, unlike /api/quote: the plugin's no-param case is a
	// legitimate "whatever you normally recommend", and the default tier is
	// a deliberate operator choice rather than a guess.
	tier, ok := s.parseHorizonQuery(q.Get("horizon"), true)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, s.horizonErrorMessage())
		return
	}

	var slotsOverride *int
	if raw := q.Get("slots"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, "slots must be an integer")
			return
		}
		slotsOverride = &n
	}

	exclude := parseIDSet(q.Get("skip"))
	for id := range parseIDSet(q.Get("holding")) {
		exclude[id] = true
	}

	s.mu.Lock()
	passed := s.liveShortlistPicks[tier]
	cached := s.liveShortlists[tier]
	runID := cached.RunID
	generatedAt := cached.GeneratedAt
	s.mu.Unlock()

	ctx := r.Context()
	_, hookSlots, summary, err := s.hooks.LiveRemaining(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slots := hookSlots
	if slotsOverride != nil {
		slots = *slotsOverride
	}

	evals := filterEvaluated(passed, exclude)

	tierCfg, err := s.cfg.TierConfig(tier)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, s.horizonErrorMessage())
		return
	}
	picks := evaluate.AllocateLive(evals, tierCfg, gold, slots, summary.RecentBuys)

	store, err := offers.NewOfferStore(s.journalPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	items, err := serializeShortlist(picks, store, summary.RecentBuys)
	store.Close()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	openOffers := summary.OpenOffers
	writeJSON(w, http.StatusOK, liveShortlistState{
		RunID: runID, GeneratedAt: generatedAt, Items: items,
		RemainingGold: &gold, RemainingSlots: &slots, OpenOffers: &openOffers,
	})
}

// filterEvaluated drops every pick whose item id is in exclude (the
// request's merged skip+holding sets), then re-checks the empty case: if
// removing those items would empty the whole set, the filter is ignored
// entirely and every evaluated item is returned instead. An empty panel is
// worse than a repeated suggestion -- the operator would rather see an item
// they already said no to than see nothing at all.
func filterEvaluated(passed []pickWithEval, exclude map[int64]bool) []evaluate.Evaluation {
	evals := make([]evaluate.Evaluation, 0, len(passed))
	if len(exclude) == 0 {
		for _, p := range passed {
			evals = append(evals, p.Eval)
		}
		return evals
	}
	for _, p := range passed {
		if !exclude[p.Eval.Item.ID] {
			evals = append(evals, p.Eval)
		}
	}
	if len(evals) == 0 && len(passed) > 0 {
		evals = evals[:0]
		for _, p := range passed {
			evals = append(evals, p.Eval)
		}
	}
	return evals
}

// parseGoldQuery parses the required "gold" query parameter: a
// non-negative integer, never guessed. An absent or malformed value
// returns ok=false so the caller can 422 rather than silently falling back
// to a stale or config-derived figure.
func parseGoldQuery(raw string) (int64, bool) {
	if raw == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// parseIDSet parses a comma-separated list of item ids (the skip/holding
// query params) into a set. A malformed token is dropped rather than
// failing the whole request -- these lists are built by the plugin from its
// own item ids, so a bad token here is a plugin bug, not something the
// operator should see as a hard error on every recommendation request.
func parseIDSet(raw string) map[int64]bool {
	out := make(map[int64]bool)
	if raw == "" {
		return out
	}
	for _, tok := range strings.Split(raw, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if id, err := strconv.ParseInt(tok, 10, 64); err == nil {
			out[id] = true
		}
	}
	return out
}
