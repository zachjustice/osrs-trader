package web

import (
	"context"
	"time"

	"github.com/zachjustice/osrs-trader/internal/billing"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// A retry older than this has no promise that Stripe still remembers its
// idempotency key. The stored proration date remains fixed on every attempt.
const increaseReplayWindow = 5 * time.Minute

func (s *Server) replayIncrease(ctx context.Context, repo *journal.BillingRepository, inc journal.BillingIncrease, interval billing.Interval) error {
	plan, err := billing.ParsePlan(inc.Characters, string(interval))
	if err != nil {
		return err
	}
	quantity := plan.Quantity()
	state, err := s.billing.ReadIncreaseState(ctx, inc.SubscriptionID)
	if err != nil {
		return err
	}
	// The update may have reached Stripe before SetIncreaseInvoice committed.
	if state.Quantity == quantity {
		return nil
	}
	if state.PendingQuantity == quantity && state.PendingInvoiceID != "" {
		return repo.SetIncreaseInvoice(ctx, inc.ID, state.PendingInvoiceID)
	}
	if nowMS()-inc.CreatedAtMs > increaseReplayWindow.Milliseconds() || inc.ProrationDate < state.PeriodStart {
		return repo.FailUnsentIncrease(ctx, inc.ID)
	}
	invoiceID, err := s.billing.Increase(ctx, inc.SubscriptionID, inc.ID, quantity, inc.ProrationDate)
	if err == nil {
		return repo.SetIncreaseInvoice(ctx, inc.ID, invoiceID)
	}
	if !billing.InvalidIncreaseProrationDate(err) {
		return err
	}
	// A concurrent Stripe update could have applied after the first read.
	state, readErr := s.billing.ReadIncreaseState(ctx, inc.SubscriptionID)
	if readErr != nil {
		return readErr
	}
	if state.Quantity == quantity {
		return nil
	}
	if state.PendingQuantity == quantity && state.PendingInvoiceID != "" {
		return repo.SetIncreaseInvoice(ctx, inc.ID, state.PendingInvoiceID)
	}
	return repo.FailUnsentIncrease(ctx, inc.ID)
}
