package web

import (
	"context"
	"time"
)

// StartBillingReconciler recovers open purchases and ended periods even when
// no browser or Plugin is connected. Stripe reads remain outside journal
// transactions. A nil billing deployment starts no worker.
func (s *Server) StartBillingReconciler(ctx context.Context) func() {
	if s.billing == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.reconcileAllBilling(ctx)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.reconcileAllBilling(ctx)
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (s *Server) reconcileAllBilling(ctx context.Context) {
	raw, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: billing sweep open journal: %v", err)
		return
	}
	ids, err := raw.BillingAccountsDue(ctx)
	if err != nil {
		s.logger.Printf("flip web: billing sweep list: %v", err)
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		account, err := raw.ForUser(id)
		if err != nil {
			s.logger.Printf("flip web: billing sweep scope: %v", err)
			continue
		}
		if err := s.reconcileBilling(ctx, account, ""); err != nil && ctx.Err() == nil {
			s.logger.Printf("flip web: billing sweep reconcile: %v", err)
		}
	}
}
