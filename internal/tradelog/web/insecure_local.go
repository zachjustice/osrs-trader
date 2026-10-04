package web

// This file is a temporary localhost compatibility adapter for the current
// RuneLite plugin. The shared-service server must continue to use
// SecureHandler; InsecureLocalHandler deliberately supplies one configured
// Account as the Principal, restores the plugin's removed read-shaped
// recommendation route, and serves its own copies of the quote and decisions
// routes (insecure_local_quote.go, insecure_local_decisions.go) so the shared
// handlers can be rewritten without touching the shipped Plugin.
//
// TODO(#6,#9,#11): delete this file and FLIP_WEB_LOCAL_USER_ID after Plugin
// bearer credentials, personal POST recommendations, and RuneLite login are
// implemented. Do not extend this adapter to support remote or multi-Account
// use.

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// InsecureLocalHandler serves the legacy RuneLite HTTP surface without
// authentication, scoped to Config.UserID. Its caller must bind it only to a
// loopback address and must validate that UserID before starting the listener.
// Production callers use SecureHandler instead.
func (s *Server) InsecureLocalHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/recommendations", s.handleLegacyRecommendations)
	mux.HandleFunc("GET /api/quote/{item_id}", s.handleLegacyQuote)
	mux.HandleFunc("POST /api/decisions", s.handleLegacyDecisions)
	mux.Handle("/", s.Handler())

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.userID == "" {
			writeError(w, http.StatusInternalServerError, "local compatibility mode has no Account owner")
			return
		}
		// This Principal is process configuration, never request input. It lets
		// already-ported handlers (for example GET /api/last-buy/{item_id}) use
		// the same Account as legacy handlers that still use journalHandle.
		u := &journal.User{
			UserID:        s.userID,
			Status:        auth.StatusActive,
			Role:          auth.RoleUser,
			EmailVerified: true,
		}
		mux.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), u)))
	})
}

// handleLegacyRecommendations preserves the current plugin's GET contract.
// The target shared-service contract is POST /api/recommendations; this
// compatibility handler must not be registered in routes() or exposed through
// SecureHandler.
func (s *Server) handleLegacyRecommendations(w http.ResponseWriter, r *http.Request) {
	if s.hooks == nil || s.cfg == nil {
		writeError(w, http.StatusServiceUnavailable, "Server started without a config; no evaluate() pipeline available")
		return
	}

	q := r.URL.Query()
	gold, ok := parseLegacyGold(q.Get("gold"))
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "gold must be a non-negative integer")
		return
	}
	tier, ok := s.parseHorizonQuery(q.Get("horizon"))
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

	exclude := parseLegacyIDSet(q.Get("skip"))
	for id := range parseLegacyIDSet(q.Get("holding")) {
		exclude[id] = true
	}

	s.mu.Lock()
	passed := append([]pickWithEval(nil), s.liveShortlistPicks[tier]...)
	cached := s.liveShortlists[tier]
	s.mu.Unlock()

	j, err := s.journalHandle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, slots, summary, err := s.hooks.LiveRemaining(r.Context(), j)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if slotsOverride != nil {
		slots = *slotsOverride
	}

	evals := filterLegacyEvaluated(passed, exclude)
	tierCfg, err := s.cfg.TierConfig(tier)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, s.horizonErrorMessage())
		return
	}
	picks := evaluate.AllocateLive(evals, tierCfg, evaluate.ConfigProfile(tierCfg), gold, slots, summary.RecentBuys)
	items, err := serializeShortlist(picks, j.Offers(), summary.RecentBuys)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	openOffers := summary.OpenOffers
	writeJSON(w, http.StatusOK, liveShortlistState{
		RecommendationID: cached.RecommendationID, GeneratedAt: cached.GeneratedAt, Items: items,
		RemainingGold: &gold, RemainingSlots: &slots, OpenOffers: &openOffers,
	})
}

func parseLegacyGold(raw string) (int64, bool) {
	if raw == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil && n >= 0
}

func parseLegacyIDSet(raw string) map[int64]bool {
	out := make(map[int64]bool)
	for _, token := range strings.Split(raw, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		if id, err := strconv.ParseInt(token, 10, 64); err == nil {
			out[id] = true
		}
	}
	return out
}

// filterLegacyEvaluated preserves the legacy plugin behavior: exclusions are
// soft when they would empty the entire candidate set.
func filterLegacyEvaluated(passed []pickWithEval, exclude map[int64]bool) []evaluate.Evaluation {
	evals := make([]evaluate.Evaluation, 0, len(passed))
	for _, p := range passed {
		if !exclude[p.Eval.Item.ID] {
			evals = append(evals, p.Eval)
		}
	}
	if len(evals) == 0 && len(passed) > 0 {
		for _, p := range passed {
			evals = append(evals, p.Eval)
		}
	}
	return evals
}
