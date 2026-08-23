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
// "given what I actually have right now, what should I trade next?" --
// without paying the pipeline's cost to answer it. /api/live-shortlist
// answers a DIFFERENT question: what did the last scheduler tick score
// against ITS OWN idea of remaining gold/slots (resolveRemainingGold /
// Hooks.LiveRemaining at tick time). Allocation is a running walk that
// deducts each pick's cost from a shared balance (AllocateLive's own doc
// comment), so item 3's size depends on whether items 1 and 2 got bought --
// something only the plugin's own session state (its skip list, its
// already-holding list, its live inventory count) knows. The server can't
// see any of that from a cached tick alone, so a caller that wants a
// portfolio sized to what's ACTUALLY still available must re-run
// allocation with its own numbers.
//
// It deliberately does not re-fetch or re-score: RunPipelineTick already
// paid for the wiki fetch and the evaluate() pass and cached the passing
// subset as s.liveShortlistPicks. This handler only re-runs the cheap
// walk over that cache -- the same re-fit refreshLiveBudget performs after
// every offer push, just parameterised by the CALLER's gold/slots instead
// of the server's own liveGold/LiveRemaining figures. Do not read
// s.liveGold or call s.resolveRemainingGold here: liveGold is a
// known-stale, never-expiring number (see resolveRemainingGold's doc
// comment) that this endpoint exists specifically to stop depending on --
// the plugin now sends its live coin count on every request instead.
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
	passed := s.liveShortlistPicks
	runID := s.liveShortlist.RunID
	generatedAt := s.liveShortlist.GeneratedAt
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

	picks := evaluate.AllocateLive(evals, s.cfg, gold, slots, summary.RecentBuys)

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
