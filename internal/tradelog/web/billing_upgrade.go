package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/billing"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

type increaseRequest struct {
	Characters        int    `json:"characters"`
	MutationKey       string `json:"mutation_key,omitempty"`
	TargetCharacterID string `json:"target_character_id,omitempty"`
	ProrationDate     int64  `json:"proration_date,omitempty"`
}
type increasePreview struct {
	AmountCents             int64                `json:"amount_cents"`
	Currency                string               `json:"currency"`
	Effective               string               `json:"effective"`
	CurrentCapacity         int                  `json:"current_capacity"`
	ResultingCapacity       int                  `json:"resulting_capacity"`
	PeriodEndMs             int64                `json:"period_end_ms"`
	Interval                billing.Interval     `json:"interval"`
	ScheduledFuture         *int                 `json:"scheduled_future"`
	ScheduledKeptCharacters []reductionCharacter `json:"scheduled_kept_characters"`
	ProrationDate           int64                `json:"proration_date"`
}
type increaseResponse struct {
	IncreaseID        string `json:"increase_id"`
	Status            string `json:"status"`
	CurrentCapacity   int    `json:"current_capacity"`
	ResultingCapacity int    `json:"resulting_capacity"`
}

// @Summary Preview an increase in purchased Character capacity
// @Description Verified Browser with CSRF. Stripe prices only the increase proration after applicable credits, excluding pending renewal lines. Submit proration_date unchanged with the increase so its invoice uses the same date. Capacity is granted only after invoice settlement.
// @Tags billing
// @Accept json
// @Produce json
// @Param body body increaseRequest true "Resulting capacity"
// @Success 200 {object} increasePreview
// @Security BrowserSession
// @Router /api/billing/increases/preview [post]
func (s *Server) handleIncreasePreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
	j, ok := s.ownedJournal(w, r, "could not preview increase")
	if !ok {
		return
	}
	if r.URL.RawQuery != "" || !hasJSONContentType(r) {
		writeError(w, http.StatusUnprocessableEntity, "choose more Character capacity")
		return
	}
	var req increaseRequest
	if !decodeExactJSONObject(w, r, 1<<10, "Choose more Character capacity.", &req) {
		return
	}
	account, err := j.Billing().Snapshot(r.Context())
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	plan, err := billing.ParsePlan(req.Characters, string(account.Interval))
	if err != nil || account.SubscriptionID == "" || account.Capacity == 0 || req.Characters <= account.Capacity || req.MutationKey != "" || req.TargetCharacterID != "" {
		writeError(w, http.StatusUnprocessableEntity, "choose more Character capacity")
		return
	}
	quote, err := s.billing.PreviewIncrease(r.Context(), account.SubscriptionID, plan.Quantity())
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	future, err := j.Billing().Future(r.Context())
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	var scheduled *int
	if future.SubscriptionID == account.SubscriptionID {
		capacity := billing.CapacityForQuantity(future.Quantity)
		scheduled = &capacity
	}
	kept := make([]reductionCharacter, 0, len(future.KeptCharacterIDs))
	if scheduled != nil {
		listed, err := j.Characters().List(r.Context(), nowMS())
		if err != nil {
			s.writeBillingFailure(w, err)
			return
		}
		for _, id := range future.KeptCharacterIDs {
			for _, ch := range listed.Characters {
				if ch.CharacterID == id {
					kept = append(kept, reductionCharacter{CharacterID: id, DisplayLabel: ch.Label()})
					break
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, increasePreview{ScheduledKeptCharacters: kept, AmountCents: quote.AmountCents, Currency: billing.Currency, Effective: "after payment confirmation", CurrentCapacity: account.Capacity, ResultingCapacity: req.Characters, PeriodEndMs: account.PeriodEndMs, Interval: account.Interval, ScheduledFuture: scheduled, ProrationDate: quote.ProrationDate})
}

// @Summary Increase purchased Character capacity
// @Description Verified Browser with CSRF. The Account-scoped mutation key fixes the target capacity, optional Character, and proration_date from the preview. The current plan remains active while Stripe settles the proration invoice. While a renewal is unpaid the answer is 409 payment_overdue.
// @Tags billing
// @Accept json
// @Produce json
// @Param body body increaseRequest true "Increase"
// @Success 200 {object} increaseResponse
// @Security BrowserSession
// @Router /api/billing/increases [post]
func (s *Server) handleIncrease(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
	j, ok := s.ownedJournal(w, r, "could not increase capacity")
	if !ok || !s.acceptAccountMutation(w, r, j, "POST /api/billing/increases") {
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return
	}
	var req increaseRequest
	if !decodeExactJSONObject(w, r, 1<<10, "Choose capacity and mutation_key.", &req) {
		return
	}
	account, err := j.Billing().Snapshot(r.Context())
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	plan, planErr := billing.ParsePlan(req.Characters, string(account.Interval))
	if planErr != nil || len(req.MutationKey) < 8 || len(req.MutationKey) > 128 || strings.TrimSpace(req.MutationKey) != req.MutationKey || strings.ContainsAny(req.MutationKey, "\r\n") {
		writeError(w, http.StatusUnprocessableEntity, "choose a valid capacity and mutation key")
		return
	}
	inc, err := j.Billing().StartIncrease(r.Context(), req.MutationKey, req.Characters, req.TargetCharacterID, req.ProrationDate, nowMS())
	switch {
	case errors.Is(err, journal.ErrCharacterNotFound):
		writeErrorCode(w, http.StatusNotFound, "not_found", "Character not found.")
		return
	case errors.Is(err, journal.ErrBillingTargetAssigned):
		writeErrorCode(w, http.StatusConflict, "target_assigned", "Character already has an active slot.")
		return
	case errors.Is(err, journal.ErrBillingProrationDate):
		writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_increase", "Refresh the proration quote and try again.")
		return
	case errors.Is(err, journal.ErrBillingMutationConflict):
		writeErrorCode(w, http.StatusConflict, "mutation_conflict", "Mutation key has different input.")
		return
	case errors.Is(err, journal.ErrBillingPurchasePending):
		writeErrorCode(w, http.StatusConflict, "purchase_pending", "A capacity change is already pending.")
		return
	case errors.Is(err, journal.ErrBillingPaymentOverdue):
		writeErrorCode(w, http.StatusConflict, "payment_overdue", "Update your payment method to pay the overdue renewal.")
		return
	case errors.Is(err, journal.ErrBillingAlreadyPaid):
		writeErrorCode(w, http.StatusConflict, "invalid_increase", "Choose more capacity on an active subscription.")
		return
	case err != nil:
		s.writeBillingFailure(w, err)
		return
	}
	if inc.InvoiceID == "" && inc.Status == "pending" {
		invoiceID, err := s.billing.Increase(r.Context(), inc.SubscriptionID, inc.ID, plan.Quantity(), inc.ProrationDate)
		if err != nil {
			s.writeBillingFailure(w, err)
			return
		}
		if err := j.Billing().SetIncreaseInvoice(r.Context(), inc.ID, invoiceID); err != nil {
			s.writeBillingFailure(w, err)
			return
		}
		if err := s.reconcileBilling(r.Context(), j, ""); err != nil {
			s.writeBillingFailure(w, err)
			return
		}
	}
	account, err = j.Billing().Snapshot(r.Context())
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	increases, err := j.Billing().Increases(r.Context())
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	for _, x := range increases {
		if x.ID == inc.ID {
			inc = x
			break
		}
	}
	writeJSON(w, http.StatusOK, increaseResponse{IncreaseID: inc.ID, Status: inc.Status, CurrentCapacity: account.Capacity, ResultingCapacity: inc.Characters})
}
