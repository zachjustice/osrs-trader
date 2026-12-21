package web

import (
	"context"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// A retry older than this has no promise that Stripe still remembers its
// idempotency key. The stored proration date remains fixed on every attempt.
const increaseReplayWindow = 5 * time.Minute

func (s *Server) replayIncrease(ctx context.Context, repo *journal.BillingRepository, inc journal.BillingIncrease, interval billing.Interval, skipBusy bool) error {
	var unlock func()
	if skipBusy {
		var ok bool
		unlock, ok = s.increaseLocks.tryLock(inc.ID)
		if !ok {
			// Stripe may deliver a webhook before its update response returns.
			return nil
		}
	} else {
		unlock = s.increaseLocks.lock(inc.ID)
	}
	defer unlock()

	// The caller may have read this intent before another replay recorded its
	// invoice or failed it. Decide what to do only from the state under the lock.
	increases, err := repo.Increases(ctx)
	if err != nil {
		return err
	}
	found := false
	for _, current := range increases {
		if current.ID == inc.ID {
			inc = current
			found = true
			break
		}
	}
	if !found || inc.Status != "pending" || inc.InvoiceID != "" {
		return nil
	}
	// A read error may be transient, so the intent stays pending for the next
	// sweep. Only Stripe's report of a terminal Subscription settles it.
	state, err := s.billing.ReadIncreaseState(ctx, inc.SubscriptionID)
	if err != nil {
		return err
	}
	if state.Ended {
		return repo.FailUnsentIncrease(ctx, inc.ID)
	}
	// An ended Account has no interval, so the plan is parsed only after the
	// Subscription is known to be live.
	plan, err := billing.ParsePlan(inc.Characters, string(interval))
	if err != nil {
		return err
	}
	quantity := plan.Quantity()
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
	if state.Ended {
		return repo.FailUnsentIncrease(ctx, inc.ID)
	}
	if state.Quantity == quantity {
		return nil
	}
	if state.PendingQuantity == quantity && state.PendingInvoiceID != "" {
		return repo.SetIncreaseInvoice(ctx, inc.ID, state.PendingInvoiceID)
	}
	return repo.FailUnsentIncrease(ctx, inc.ID)
}
