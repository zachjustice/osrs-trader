package web

import (
	"context"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// endAccessForDeletion is the billing half of Account deletion: the journal
// boundary ends access and retains the cancellation obligation, then one
// cancellation is attempted at once. A failed attempt leaves the obligation
// for the billing sweep, so the caller's deletion still succeeds. The caller
// must already have warned that remaining paid access is lost.
func (s *Server) endAccessForDeletion(ctx context.Context, j *journal.UserJournal) error {
	if err := j.Billing().EndAccessForDeletion(ctx, nowMS()); err != nil {
		return err
	}
	if s.billing != nil {
		s.cancelRetainedBilling(ctx)
	}
	return nil
}

// cancelRetainedBilling attempts every obligation whose retry is due.
func (s *Server) cancelRetainedBilling(ctx context.Context) {
	raw, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: billing cancellation open journal: %v", err)
		return
	}
	due, err := raw.BillingCancellationsDue(ctx, nowMS())
	if err != nil {
		s.logger.Printf("flip web: billing cancellation list: %v", err)
		return
	}
	for _, c := range due {
		if ctx.Err() != nil {
			return
		}
		s.cancelRetainedDue(ctx, raw, c)
	}
}

// cancelRetainedDue claims only a current due listing.
func (s *Server) cancelRetainedDue(ctx context.Context, raw *journal.Journal, c journal.BillingCancellation) {
	a, ok, err := raw.ClaimDueBillingCancellation(ctx, c, nowMS())
	s.cancelClaimedRetained(ctx, raw, a, ok, err)
}

// cancelRetainedForEvent intentionally brings a retry forward after a signed event.
func (s *Server) cancelRetainedForEvent(ctx context.Context, raw *journal.Journal, c journal.BillingCancellation) {
	a, ok, err := raw.ClaimEventBillingCancellation(ctx, c, nowMS())
	s.cancelClaimedRetained(ctx, raw, a, ok, err)
}

// cancelClaimedRetained runs outside any journal transaction. Only Stripe's
// confirmation settles the obligation; every failure reschedules it.
func (s *Server) cancelClaimedRetained(ctx context.Context, raw *journal.Journal, a journal.BillingCancellationAttempt, ok bool, err error) {
	if err != nil {
		s.logger.Printf("flip web: billing cancellation begin: %v", err)
		return
	}
	if !ok {
		return
	}
	if err := s.billing.CancelCustomer(ctx, a.CustomerID, a.SubscriptionID); err != nil {
		s.logger.Printf("flip web: billing cancellation attempt %d: %v", a.Attempts, err)
		if err := raw.DeferBillingCancellation(context.WithoutCancel(ctx), a, nowMS()); err != nil {
			s.logger.Printf("flip web: billing cancellation defer: %v", err)
		}
		return
	}
	if _, err := raw.ConfirmBillingCancellation(ctx, a); err != nil {
		s.logger.Printf("flip web: billing cancellation confirm: %v", err)
	}
}
