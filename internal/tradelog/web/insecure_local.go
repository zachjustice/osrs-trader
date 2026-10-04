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
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/preferences"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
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

	view := s.snapshots.View()
	snap, err := view.Lookup(tier)
	if err != nil {
		var unavailable *snapshot.UnavailableError
		if errors.As(err, &unavailable) && unavailable.Reason == snapshot.ReasonNotReady {
			j, openErr := s.journalHandle()
			if openErr != nil {
				writeError(w, http.StatusInternalServerError, openErr.Error())
				return
			}
			_, slots, summary, remainingErr := s.hooks.LiveRemaining(r.Context(), j)
			if remainingErr != nil {
				writeError(w, http.StatusInternalServerError, remainingErr.Error())
				return
			}
			if slotsOverride != nil {
				slots = *slotsOverride
			}
			openOffers := summary.OpenOffers
			writeJSON(w, http.StatusOK, liveShortlistState{Items: []shortlistItem{}, RemainingGold: &gold, RemainingSlots: &slots, OpenOffers: &openOffers})
			return
		}
		writeError(w, http.StatusServiceUnavailable, "Market snapshot unavailable")
		return
	}

	j, err := s.journalHandle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	stored, err := j.Preferences().Get(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	profile, err := evaluate.PersonalProfile(stored.Preferences)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	evaluated := snap.ForProfile(profile)
	passed := make([]evaluate.Pick, 0, len(evaluated))
	for _, ev := range evaluated {
		if ev.Rejected() == nil {
			passed = append(passed, evaluate.Pick{Eval: ev})
		}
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
	picks := evaluate.AllocateLive(evals, tierCfg, profile, gold, slots, summary.RecentBuys)
	items, err := serializeShortlist(picks, j.Offers(), summary.RecentBuys)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	runID, err := s.localRunID(j, view.Generation(), snap.GeneratedAtMs(), tier, stored.Preferences, passed)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	openOffers := summary.OpenOffers
	generatedAt := float64(snap.GeneratedAtMs()) / 1000
	writeJSON(w, http.StatusOK, liveShortlistState{
		RecommendationID: runID, GeneratedAt: &generatedAt, Items: items,
		RemainingGold: &gold, RemainingSlots: &slots, OpenOffers: &openOffers,
	})
}

// localRunID serializes first requests for a generation and tier. The score
// rows are independent of this request's gold, slots, and soft exclusions.
func (s *Server) localRunID(j *journal.UserJournal, generation uint64, scoreAtMs int64, tier int, personal preferences.Preferences, passed []evaluate.Pick) (*int64, error) {
	s.localRunMu.Lock()
	defer s.localRunMu.Unlock()
	if generation > s.localRunGen {
		s.localRunGen = generation
		s.localRuns = make(map[int]*int64)
	}
	if generation < s.localRunGen {
		return nil, errors.New("snapshot generation superseded during request")
	}
	if id := s.localRuns[tier]; id != nil {
		return id, nil
	}
	id, err := s.journalScoreRun(j, int64(clock.Now()*1000), scoreAtMs, tier, personal, passed)
	if err != nil {
		return nil, err
	}
	s.localRuns[tier] = &id
	return &id, nil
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
func filterLegacyEvaluated(passed []evaluate.Pick, exclude map[int64]bool) []evaluate.Evaluation {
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
