package web

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

func (s *Server) syncBillingFuture(ctx context.Context, j *journal.UserJournal) error {
	unlock := s.renewalLocks.lock(string(j.UserID()))
	defer unlock()
	return s.syncBillingFutureLocked(ctx, j)
}

// A provider update may deliver its webhook before its HTTP response returns.
// The update's caller finishes reconciliation after that response arrives.
func (s *Server) trySyncBillingFuture(ctx context.Context, j *journal.UserJournal) error {
	unlock, ok := s.renewalLocks.tryLock(string(j.UserID()))
	if !ok {
		return nil
	}
	defer unlock()
	return s.syncBillingFutureLocked(ctx, j)
}

func (s *Server) syncBillingFutureLocked(ctx context.Context, j *journal.UserJournal) error {
	for attempts := 0; attempts < 8; attempts++ {
		state, err := j.Billing().RenewalState(ctx)
		if err != nil {
			return err
		}
		a := state.Account
		if state.Revision == 0 || a.Capacity == 0 || a.SubscriptionID == "" || a.PeriodEndMs <= nowMS() {
			return nil
		}
		future := billing.FutureState{Renew: true, Interval: a.Interval, Quantity: int64((a.Capacity + 1) / 2)}
		if state.Future.SubscriptionID == a.SubscriptionID {
			future = billing.FutureState{Renew: state.Future.Renew, Interval: state.Future.Interval, Quantity: state.Future.Quantity}
		}
		observed, err := s.billing.FutureState(ctx, a.SubscriptionID)
		if err != nil {
			return err
		}
		// Stripe refuses changes to an ended Subscription's schedule;
		// reconciliation observes the cancellation instead.
		if observed.Ended {
			return nil
		}
		latest, err := j.Billing().RenewalState(ctx)
		if err != nil {
			return err
		}
		if latest.Revision != state.Revision || latest.Account.SubscriptionID != a.SubscriptionID {
			continue
		}
		if !sameFutureState(observed, future) {
			// Each corrective write needs a fresh key: Stripe may have cached an
			// earlier response for this journal revision before a delayed write.
			if err := s.billing.SetFuture(ctx, a.SubscriptionID, future, uuid.NewString()); err != nil {
				return err
			}
			observed, err = s.billing.FutureState(ctx, a.SubscriptionID)
			if err != nil {
				return err
			}
		}
		latest, err = j.Billing().RenewalState(ctx)
		if err != nil {
			return err
		}
		if latest.Revision == state.Revision && latest.Account.SubscriptionID == a.SubscriptionID && sameFutureState(observed, future) {
			return nil
		}
	}
	return journal.ErrBillingFutureChanged
}

func sameFutureState(observed, wanted billing.FutureState) bool {
	return observed.Renew == wanted.Renew && (!wanted.Renew || observed.Interval == wanted.Interval && observed.Quantity == wanted.Quantity)
}

type renewalRequest struct {
	Renew       *bool  `json:"renew"`
	Interval    string `json:"interval,omitempty"`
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
	FutureAmountCents  int64            `json:"future_amount_cents"`
	Currency           string           `json:"currency"`
	Renew              bool             `json:"renew"`
}

func (s *Server) renewalPreview(r *http.Request, j *journal.UserJournal, renew *bool, interval billing.Interval) (renewalPreview, error) {
	state, err := j.Billing().RenewalState(r.Context())
	if err != nil {
		return renewalPreview{}, err
	}
	a := state.Account
	if a.Capacity == 0 || a.SubscriptionID == "" || a.PeriodEndMs <= nowMS() {
		return renewalPreview{}, journal.ErrBillingFutureUnavailable
	}
	f := state.Future
	plan, _ := billing.ParsePlan(a.Capacity, string(a.Interval))
	p := renewalPreview{Revision: state.Revision, EffectiveAtMs: a.PeriodEndMs, CurrentCapacity: a.Capacity, CurrentInterval: a.Interval, CurrentAmountCents: plan.AmountCents(), FutureCapacity: a.Capacity, FutureInterval: a.Interval, Renew: true}
	if f.SubscriptionID == a.SubscriptionID {
		p.FutureCapacity = billing.CapacityForQuantity(f.Quantity)
		p.FutureInterval = f.Interval
		p.Renew = f.Renew
	}
	if renew != nil {
		p.Renew = *renew
	}
	if interval != "" {
		p.FutureInterval = interval
	}
	futurePlan, _ := billing.ParsePlan(p.FutureCapacity, string(p.FutureInterval))
	p.FutureAmountCents = futurePlan.AmountCents()
	p.Currency = billing.Currency
	return p, nil
}

// @Summary Preview a change to next-period renewal
// @Description Verified Browser with CSRF. Returns current price, interval, capacity, one combined future, its effective date and a revision for conditional writes.
// @Tags billing
// @Accept json
// @Produce json
// @Param body body renewalRequest true "Renewal choice"
// @Success 200 {object} renewalPreview
// @Failure 409 {object} errorBody
// @Failure 503 {object} errorBody
// @Security BrowserSession
// @Router /api/billing/renewal/preview [post]
func (s *Server) handleRenewalPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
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
	if (req.Renew == nil) == (req.Interval == "") || req.MutationKey != "" || req.Revision != 0 || (req.Interval != "" && req.Interval != string(billing.Monthly) && req.Interval != string(billing.Annual)) {
		writeError(w, http.StatusUnprocessableEntity, "choose renewal on or off")
		return
	}
	p, err := s.renewalPreview(r, j, req.Renew, billing.Interval(req.Interval))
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
// @Failure 409 {object} errorBody
// @Failure 503 {object} errorBody
// @Security BrowserSession
// @Router /api/billing/renewal [post]
func (s *Server) handleRenewal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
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
	if (req.Renew == nil) == (req.Interval == "") || req.Revision < 0 || len(req.MutationKey) < 8 || len(req.MutationKey) > 128 || strings.TrimSpace(req.MutationKey) != req.MutationKey || strings.ContainsAny(req.MutationKey, "\r\n") || (req.Interval != "" && req.Interval != string(billing.Monthly) && req.Interval != string(billing.Annual)) {
		writeError(w, http.StatusUnprocessableEntity, "choose renewal, revision and mutation key")
		return
	}
	var err error
	if req.Renew != nil {
		_, err = j.Billing().SetRenewal(r.Context(), req.MutationKey, req.Revision, *req.Renew, nowMS())
	} else {
		_, err = j.Billing().SetFutureInterval(r.Context(), req.MutationKey, req.Revision, billing.Interval(req.Interval), nowMS())
	}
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
	p, err := s.renewalPreview(r, j, nil, "")
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}
