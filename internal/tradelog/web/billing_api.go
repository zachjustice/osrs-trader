package web

// billing_api.go is GET /api/billing: the Account's plan and its free-slot
// allowance in the current Usage window. It is the website's
// billing destination and grows purchase state when Checkout arrives.

import (
	"net/http"

	"github.com/zachjustice/osrs-trader/internal/access"
	"github.com/zachjustice/osrs-trader/internal/billing"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// billingResponse is the exact 200 body.
type billingResponse struct {
	// free while the Account holds no purchased Character slot.
	Plan          string                `json:"plan" binding:"required" enums:"free,paid"`
	BillingNotice *access.BillingNotice `json:"billing_notice" binding:"required" extensions:"x-nullable"`
	// The Account's free-slot allowance, including when it holds paid capacity.
	Allowance         *access.Allowance      `json:"allowance" binding:"required" extensions:"x-nullable"`
	Capacity          int                    `json:"capacity,omitempty"`
	Interval          string                 `json:"interval,omitempty"`
	AmountCents       int64                  `json:"amount_cents,omitempty"`
	PeriodEndMs       int64                  `json:"period_end_ms,omitempty"`
	PendingPurchaseID string                 `json:"pending_purchase_id,omitempty"`
	PendingIncreaseID string                 `json:"pending_increase_id,omitempty"`
	PendingCapacity   int                    `json:"pending_capacity,omitempty"`
	Future            *billingFutureResponse `json:"future,omitempty"`
	FutureRevision    int64                  `json:"future_revision,omitempty"`
}

type billingFutureResponse struct {
	Capacity       int                  `json:"capacity"`
	Interval       billing.Interval     `json:"interval"`
	Renew          bool                 `json:"renew"`
	EffectiveAtMs  int64                `json:"effective_at_ms"`
	KeptCharacters []reductionCharacter `json:"kept_characters"`
}

// @Summary      Read the Account's billing summary
// @Description  Verified Browser. No query or body. plan is free while the Account holds no purchased Character slot, otherwise paid. allowance is the Account-wide Free allowance consumed by advice for the Character on the free slot, on either plan: uses (acted-on ideas charged to the current Usage window), limit, and window_end_ms, when the window resets; window_end_ms is null and uses 0 while no window is open, and the next advice request from the Character on the free slot opens one ending exactly 24 hours later. Advice for Characters on purchased slots is unmetered. billing_notice is null until billing exists. The Account comes only from the Principal. Every response is Cache-Control: no-store.
// @Tags         billing
// @Produce      json
// @Success      200  {object}  billingResponse
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Security     BrowserSession
// @Router       /api/billing [get]
func (s *Server) handleBilling(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if rejectQueryAndBody(w, r, "GET /api/billing") {
		return
	}
	j, ok := s.ownedJournal(w, r, "could not read billing")
	if !ok {
		return
	}
	listed, err := j.Characters().List(r.Context(), nowMS())
	if err != nil {
		s.logger.Printf("flip web: read billing: %v", err)
		writeError(w, http.StatusInternalServerError, "could not read billing")
		return
	}
	response := billingResponse{Plan: "free", Allowance: allowanceOf(&listed.FreeUsage)}
	if s.billing != nil {
		account, err := j.Billing().Snapshot(r.Context())
		if err != nil {
			s.logger.Printf("flip web: read billing state: %v", err)
			writeError(w, http.StatusInternalServerError, "could not read billing")
			return
		}
		response.Capacity = account.Capacity
		response.Interval = string(account.Interval)
		response.PeriodEndMs = account.PeriodEndMs
		revision, err := j.Billing().FutureRevision(r.Context())
		if err != nil {
			s.writeBillingFailure(w, err)
			return
		}
		response.FutureRevision = revision
		future, err := j.Billing().Future(r.Context())
		if err != nil {
			s.writeBillingFailure(w, err)
			return
		}
		if future.SubscriptionID == account.SubscriptionID && future.SubscriptionID != "" {
			kept := make([]reductionCharacter, 0, len(future.KeptCharacterIDs))
			for _, id := range future.KeptCharacterIDs {
				for _, ch := range listed.Characters {
					if ch.CharacterID == id {
						kept = append(kept, reductionCharacter{CharacterID: id, DisplayLabel: ch.Label()})
						break
					}
				}
			}
			response.Future = &billingFutureResponse{Capacity: billing.CapacityForQuantity(future.Quantity), Interval: future.Interval, Renew: future.Renew, EffectiveAtMs: future.EffectiveAtMs, KeptCharacters: kept}
		}
		if account.Capacity > 0 {
			plan, err := billing.ParsePlan(account.Capacity, string(account.Interval))
			if err == nil {
				response.AmountCents = plan.AmountCents()
			}
		}
		for i := len(account.Purchases) - 1; i >= 0; i-- {
			p := account.Purchases[i]
			if p.Status == "pending" {
				response.PendingPurchaseID = p.ID
				response.BillingNotice = &access.BillingNotice{Kind: "payment_pending"}
				break
			}
			if p.Status == "failed" {
				response.BillingNotice = &access.BillingNotice{Kind: "payment_failed"}
				break
			}
			if p.Status == "completed" {
				break
			}
		}
		increases, err := j.Billing().Increases(r.Context())
		if err != nil {
			s.logger.Printf("flip web: read increases: %v", err)
			writeError(w, http.StatusInternalServerError, "could not read billing")
			return
		}
		for i := len(increases) - 1; i >= 0; i-- {
			if increases[i].Status == "pending" {
				response.PendingIncreaseID = increases[i].ID
				response.PendingCapacity = increases[i].Characters
				response.BillingNotice = &access.BillingNotice{Kind: "payment_pending"}
				break
			}
			if increases[i].Status == "failed" {
				response.BillingNotice = &access.BillingNotice{Kind: "payment_failed"}
				break
			}
			if increases[i].Status == "completed" {
				break
			}
		}
	}
	for _, slot := range listed.Slots {
		if slot.Kind == journal.SlotPurchased {
			response.Plan = "paid"
			break
		}
	}
	writeJSON(w, http.StatusOK, response)
}
