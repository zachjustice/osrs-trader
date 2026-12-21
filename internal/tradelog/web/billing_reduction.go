package web

import (
	"encoding/json"
	"errors"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"net/http"
	"strings"
)

type reductionRequest struct {
	Characters       int      `json:"characters"`
	KeptCharacterIDs []string `json:"kept_character_ids"`
	Revision         int64    `json:"revision,omitempty"`
	MutationKey      string   `json:"mutation_key,omitempty"`
}

type reductionCharacter struct {
	CharacterID  string `json:"character_id"`
	DisplayLabel string `json:"display_label"`
}

type reductionPreview struct {
	Revision           int64                `json:"revision"`
	EffectiveAtMs      int64                `json:"effective_at_ms"`
	CurrentCapacity    int                  `json:"current_capacity"`
	CurrentAmountCents int64                `json:"current_amount_cents"`
	FutureCapacity     int                  `json:"future_capacity"`
	FutureAmountCents  int64                `json:"future_amount_cents"`
	FutureInterval     billing.Interval     `json:"future_interval"`
	Renew              bool                 `json:"renew"`
	KeptCharacters     []reductionCharacter `json:"kept_characters"`
}

func (s *Server) previewReduction(r *http.Request, j *journal.UserJournal, req reductionRequest) (reductionPreview, error) {
	state, err := j.Billing().RenewalState(r.Context())
	if err != nil {
		return reductionPreview{}, err
	}
	a := state.Account
	if a.SubscriptionID == "" || a.Capacity == 0 || a.PeriodEndMs <= nowMS() {
		return reductionPreview{}, journal.ErrBillingFutureUnavailable
	}
	futureCapacity := a.Capacity
	futureInterval := a.Interval
	renew := true
	if state.Future.SubscriptionID == a.SubscriptionID {
		futureCapacity = billing.CapacityForQuantity(state.Future.Quantity)
		futureInterval = state.Future.Interval
		renew = state.Future.Renew
	}
	if req.Characters != 0 {
		futureCapacity = req.Characters
	} else {
		futureCapacity = a.Capacity
	}
	current, _ := billing.ParsePlan(a.Capacity, string(a.Interval))
	future, err := billing.ParsePlan(futureCapacity, string(futureInterval))
	if err != nil {
		return reductionPreview{}, journal.ErrBillingInvalidReduction
	}
	if req.Characters != 0 && req.Characters >= a.Capacity {
		return reductionPreview{}, journal.ErrBillingInvalidReduction
	}
	if len(req.KeptCharacterIDs) > futureCapacity {
		return reductionPreview{}, journal.ErrBillingInvalidReduction
	}
	listed, err := j.Characters().List(r.Context(), nowMS())
	if err != nil {
		return reductionPreview{}, err
	}
	names := make(map[string]string, len(listed.Characters))
	for _, ch := range listed.Characters {
		names[ch.CharacterID] = ch.Label()
	}
	selected := make([]reductionCharacter, 0, len(req.KeptCharacterIDs))
	seen := map[string]bool{}
	for _, id := range req.KeptCharacterIDs {
		name, ok := names[id]
		if !ok {
			return reductionPreview{}, journal.ErrCharacterNotFound
		}
		if seen[id] {
			return reductionPreview{}, journal.ErrBillingInvalidReduction
		}
		seen[id] = true
		selected = append(selected, reductionCharacter{CharacterID: id, DisplayLabel: name})
	}
	if req.Characters == 0 && len(req.KeptCharacterIDs) != 0 {
		return reductionPreview{}, journal.ErrBillingInvalidReduction
	}
	return reductionPreview{Revision: state.Revision, EffectiveAtMs: a.PeriodEndMs, CurrentCapacity: a.Capacity, CurrentAmountCents: current.AmountCents(), FutureCapacity: futureCapacity, FutureAmountCents: future.AmountCents(), FutureInterval: futureInterval, Renew: renew, KeptCharacters: selected}, nil
}

func (s *Server) writeReductionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, journal.ErrCharacterNotFound):
		writeErrorCode(w, http.StatusNotFound, "not_found", "Character not found.")
	case errors.Is(err, journal.ErrBillingInvalidReduction):
		writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_reduction", "Choose a lower capacity and owned Characters that fit.")
	case errors.Is(err, journal.ErrBillingFutureUnavailable):
		writeErrorCode(w, http.StatusConflict, "no_paid_period", "No active paid period to change.")
	case errors.Is(err, journal.ErrBillingFutureChanged):
		writeErrorCode(w, http.StatusConflict, "stale_preview", "Refresh the plan and try again.")
	case errors.Is(err, journal.ErrBillingMutationConflict):
		writeErrorCode(w, http.StatusConflict, "mutation_conflict", "Mutation key has different input.")
	default:
		s.writeBillingFailure(w, err)
	}
}

// @Summary Preview a next-period Character capacity reduction
// @Description Verified Browser with CSRF. Returns named kept Characters, current and future price and capacity, effective date, and the conditional revision.
// @Tags billing
// @Accept json
// @Produce json
// @Param body body reductionRequest true "Lower capacity and kept Characters; zero clears the reduction"
// @Success 200 {object} reductionPreview
// @Security BrowserSession
// @Router /api/billing/reductions/preview [post]
func (s *Server) handleReductionPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
	j, ok := s.ownedJournal(w, r, "could not preview reduction")
	if !ok {
		return
	}
	if r.URL.RawQuery != "" || !hasJSONContentType(r) {
		writeError(w, http.StatusUnprocessableEntity, "choose a lower capacity")
		return
	}
	var req reductionRequest
	if !decodeExactJSONObject(w, r, 1<<12, "Choose capacity and kept Characters.", &req) {
		return
	}
	if req.Revision != 0 || req.MutationKey != "" {
		writeError(w, http.StatusUnprocessableEntity, "choose capacity and kept Characters")
		return
	}
	p, err := s.previewReduction(r, j, req)
	if err != nil {
		s.writeReductionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// @Summary Schedule or clear a next-period Character capacity reduction
// @Description Verified Browser with CSRF, Account-scoped idempotency, and a conditional future revision. A matching mutation key returns its original response even after a billing boundary or later edit. The current paid capacity remains unchanged.
// @Tags billing
// @Accept json
// @Produce json
// @Param body body reductionRequest true "Capacity, selected Characters, preview revision, mutation key"
// @Success 200 {object} reductionPreview
// @Security BrowserSession
// @Router /api/billing/reductions [post]
func (s *Server) handleReduction(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
	j, ok := s.ownedJournal(w, r, "could not schedule reduction")
	if !ok || !s.acceptAccountMutation(w, r, j, "POST /api/billing/reductions") {
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return
	}
	var req reductionRequest
	if !decodeExactJSONObject(w, r, 1<<12, "Choose capacity, Characters, revision and mutation_key.", &req) {
		return
	}
	if req.Revision < 0 || len(req.MutationKey) < 8 || len(req.MutationKey) > 128 || strings.TrimSpace(req.MutationKey) != req.MutationKey || strings.ContainsAny(req.MutationKey, "\r\n") {
		writeError(w, http.StatusUnprocessableEntity, "choose capacity and mutation key")
		return
	}
	switch req.Characters {
	case 0, 1, 3, 5, 7:
	default:
		s.writeReductionError(w, journal.ErrBillingInvalidReduction)
		return
	}
	quantity := int64(0)
	if req.Characters > 0 {
		quantity = int64((req.Characters + 1) / 2)
	}
	replay, found, err := j.Billing().ReductionReplay(r.Context(), req.MutationKey, req.Revision, quantity, req.KeptCharacterIDs)
	if err != nil {
		s.writeReductionError(w, err)
		return
	}
	if found {
		s.writeReductionReplay(w, r, j, replay)
		return
	}
	p, err := s.previewReduction(r, j, req)
	if err != nil {
		s.writeReductionError(w, err)
		return
	}
	p.Revision = req.Revision + 1
	encoded, err := json.Marshal(p)
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	// SetReduction repeats current-state validation under its write transaction.
	_, replay, err = j.Billing().SetReductionWithResponse(r.Context(), req.MutationKey, req.Revision, quantity, req.KeptCharacterIDs, string(encoded), nowMS())
	if err != nil {
		s.writeReductionError(w, err)
		return
	}
	if replay != "" {
		s.writeReductionReplay(w, r, j, replay)
		return
	}
	if err := s.syncBillingFuture(r.Context(), j); err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) writeReductionReplay(w http.ResponseWriter, r *http.Request, j *journal.UserJournal, stored string) {
	if err := s.syncBillingFuture(r.Context(), j); err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	var p reductionPreview
	if stored != "" {
		if err := json.Unmarshal([]byte(stored), &p); err != nil {
			s.writeBillingFailure(w, err)
			return
		}
	} else {
		var err error
		p, err = s.previewScheduledReduction(r, j)
		if err != nil {
			s.writeReductionError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) previewScheduledReduction(r *http.Request, j *journal.UserJournal) (reductionPreview, error) {
	state, err := j.Billing().RenewalState(r.Context())
	if err != nil {
		return reductionPreview{}, err
	}
	req := reductionRequest{}
	if state.Future.SubscriptionID == state.Account.SubscriptionID {
		req.Characters = billing.CapacityForQuantity(state.Future.Quantity)
		req.KeptCharacterIDs = state.Future.KeptCharacterIDs
	}
	// The summary may hold a future equal to current capacity because renewal changed.
	if req.Characters >= state.Account.Capacity {
		req.Characters = 0
		req.KeptCharacterIDs = nil
	}
	return s.previewReduction(r, j, req)
}
