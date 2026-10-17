package web

// preferences_api.go is issue #139's read side of Personal preferences,
// GET /api/preferences, and issue #140's write side, PUT /api/preferences
// (preferences_put.go). The Account comes only from the authenticated
// Principal; GET accepts no query and no body, and PUT accepts no query, so
// HTTP input cannot select an owner. It reads one journal row and the server's configured tier
// list and nothing else: no market fetch, scheduler wake-up, evaluator call or
// recommendation run happens here (issue #9 is what makes recommendations
// consume preferences). Preference values are never logged.
import (
	"errors"
	"net/http"
	"slices"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/preferences"
)

// preferencesResponse is the complete write shape plus the row's server-owned
// metadata and a copy of the tier list a write may choose from.
// available_horizons is never stored in the row.
type preferencesResponse struct {
	preferences.Preferences
	Version           int64 `json:"version"`
	UpdatedAtMs       int64 `json:"updated_at_ms"`
	AvailableHorizons []int `json:"available_horizons"`
}

// horizonTiers is a copy of the server's configured trade_horizon_minutes.
func (s *Server) horizonTiers() []int {
	if s.cfg != nil {
		return slices.Clone(s.cfg.TradeHorizonMinutes)
	}
	return slices.Clone(config.Default().TradeHorizonMinutes)
}

// @Summary      Read the caller's Personal preferences
// @Description  Verified Browser, or a Plugin bearer token whose scope includes recommendations:read (a missing scope is 403 insufficient_scope; a request presenting both a cookie and a bearer token is 400). Writes remain Browser-only. No query parameters or body. Returns the authenticated Account's one preferences record: the complete write shape (default_horizon_minutes, blacklist_ids in stored order, min_profit_per_slot, min_net_margin, display {theme, timezone}, notifications {fills, sound}) plus the server-owned version and updated_at_ms and available_horizons, a copy of the server's configured trade-horizon tiers that is never stored. Character membership and world restrictions come from current game input on advice requests. The read creates nothing and triggers no market fetch or recommendation run; an Account with no row, or a corrupt stored row, is a 500. Every response is Cache-Control: no-store.
// @Tags         preferences
// @Produce      json
// @Security     BrowserSession
// @Security     PluginBearer
// @Success      200  {object}  PreferencesDoc
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Router       /api/preferences [get]
func (s *Server) handlePreferences(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if rejectQueryAndBody(w, r, "GET /api/preferences") {
		return
	}
	j, ok := s.ownedJournal(w, r, "could not read preferences")
	if !ok {
		return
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
			s.logger.Printf("flip web: read preferences: %v", err)
		}
		writeError(w, http.StatusInternalServerError, "could not read preferences")
		return
	}
	writeJSON(w, http.StatusOK, preferencesResponse{
		Preferences:       stored.Preferences,
		Version:           stored.Version,
		UpdatedAtMs:       stored.UpdatedAtMS,
		AvailableHorizons: s.horizonTiers(),
	})
}
