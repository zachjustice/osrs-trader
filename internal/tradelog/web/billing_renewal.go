package web

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/billing"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

func (s *Server) syncBillingFuture(ctx context.Context, j *journal.UserJournal) error {
	for attempts := 0; attempts < 3; attempts++ {
		a, err := j.Billing().Snapshot(ctx)
		if err != nil {
			return err
		}
		revision, err := j.Billing().FutureRevision(ctx)
		if err != nil {
			return err
		}
		if revision == 0 || a.SubscriptionID == "" || a.PeriodEndMs <= nowMS() {
			return nil
		}
		f, err := j.Billing().Future(ctx)
		if err != nil {
			return err
		}
		renew := f.SubscriptionID == "" || f.SubscriptionID != a.SubscriptionID || f.Renew
		if err := s.billing.SetRenewal(ctx, a.SubscriptionID, renew, revision); err != nil {
			return err
		}
		current, err := j.Billing().FutureRevision(ctx)
		if err != nil {
			return err
		}
		if current == revision {
			return nil
		}
	}
	return journal.ErrBillingFutureChanged
}

type renewalRequest struct {
	Renew       *bool  `json:"renew"`
	Revision    int64  `json:"revision,omitempty"`
	MutationKey string `json:"mutation_key,omitempty"`
}

type renewalPreview struct {
	Revision           int64            `json:"revision"`
	EffectiveAtMs      int64            `json:"effective_at_ms"`
	CurrentCapacity    int              `json:"current_capacity"`
	CurrentInterval    billing.Interval `json:"current_interval"`
	CurrentAmountCents int64            `json:"current_amount_cents"`
	FutureCapacity     int              `json:"future_capacity"`
	FutureInterval     billing.Interval `json:"future_interval"`
	Renew              bool             `json:"renew"`
}

func (s *Server) renewalPreview(r *http.Request, j *journal.UserJournal, renew *bool) (renewalPreview, error) {
	a, err := j.Billing().Snapshot(r.Context())
	if err != nil {
		return renewalPreview{}, err
	}
	if a.Capacity == 0 || a.SubscriptionID == "" || a.PeriodEndMs <= nowMS() {
		return renewalPreview{}, journal.ErrBillingFutureUnavailable
	}
	revision, err := j.Billing().FutureRevision(r.Context())
	if err != nil {
		return renewalPreview{}, err
	}
	f, err := j.Billing().Future(r.Context())
	if err != nil {
		return renewalPreview{}, err
	}
	plan, _ := billing.ParsePlan(a.Capacity, string(a.Interval))
	p := renewalPreview{Revision: revision, EffectiveAtMs: a.PeriodEndMs, CurrentCapacity: a.Capacity, CurrentInterval: a.Interval, CurrentAmountCents: plan.AmountCents(), FutureCapacity: a.Capacity, FutureInterval: a.Interval, Renew: true}
	if f.SubscriptionID == a.SubscriptionID {
		p.FutureCapacity = billing.CapacityForQuantity(f.Quantity)
		p.FutureInterval = f.Interval
		p.Renew = f.Renew
	}
	if renew != nil {
		p.Renew = *renew
	}
	return p, nil
}

// @Summary Preview a change to next-period renewal
// @Description Verified Browser with CSRF. Returns current price, interval, capacity, one combined future, its effective date and a revision for conditional writes.
// @Tags billing
// @Accept json
// @Produce json
// @Param body body renewalRequest true "Renewal choice"
// @Success 200 {object} renewalPreview
// @Security BrowserSession
// @Router /api/billing/renewal/preview [post]
func (s *Server) handleRenewalPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	j, ok := s.ownedJournal(w, r, "could not preview renewal")
	if !ok {
		return
	}
	if r.URL.RawQuery != "" || !hasJSONContentType(r) {
		writeError(w, http.StatusUnprocessableEntity, "choose renewal on or off")
		return
	}
	var req renewalRequest
	if !decodeExactJSONObject(w, r, 1<<10, "Choose renewal on or off.", &req) {
		return
	}
	if req.Renew == nil || req.MutationKey != "" || req.Revision != 0 {
		writeError(w, http.StatusUnprocessableEntity, "choose renewal on or off")
		return
	}
	p, err := s.renewalPreview(r, j, req.Renew)
	if errors.Is(err, journal.ErrBillingFutureUnavailable) {
		writeErrorCode(w, http.StatusConflict, "no_paid_period", "No active paid period to change.")
		return
	}
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// @Summary Set next-period renewal
// @Description Verified Browser with CSRF and Account-scoped idempotency. A stale revision fails; retrying the same key with changed input fails.
// @Tags billing
// @Accept json
// @Produce json
// @Param body body renewalRequest true "Renewal choice, preview revision and mutation key"
// @Success 200 {object} renewalPreview
// @Security BrowserSession
// @Router /api/billing/renewal [post]
func (s *Server) handleRenewal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	j, ok := s.ownedJournal(w, r, "could not change renewal")
	if !ok || !s.acceptAccountMutation(w, r, j, "POST /api/billing/renewal") {
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return
	}
	var req renewalRequest
	if !decodeExactJSONObject(w, r, 1<<10, "Choose renewal, revision and mutation_key.", &req) {
		return
	}
	if req.Renew == nil || req.Revision < 0 || len(req.MutationKey) < 8 || len(req.MutationKey) > 128 || strings.TrimSpace(req.MutationKey) != req.MutationKey || strings.ContainsAny(req.MutationKey, "\r\n") {
		writeError(w, http.StatusUnprocessableEntity, "choose renewal, revision and mutation key")
		return
	}
	_, err := j.Billing().SetRenewal(r.Context(), req.MutationKey, req.Revision, *req.Renew, nowMS())
	switch {
	case errors.Is(err, journal.ErrBillingMutationConflict):
		writeErrorCode(w, http.StatusConflict, "mutation_conflict", "Mutation key has different input.")
		return
	case errors.Is(err, journal.ErrBillingFutureChanged):
		writeErrorCode(w, http.StatusConflict, "stale_preview", "Refresh the plan and try again.")
		return
	case errors.Is(err, journal.ErrBillingFutureUnavailable):
		writeErrorCode(w, http.StatusConflict, "no_paid_period", "No active paid period to change.")
		return
	case err != nil:
		s.writeBillingFailure(w, err)
		return
	}
	if err := s.syncBillingFuture(r.Context(), j); err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	p, err := s.renewalPreview(r, j, nil)
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}
