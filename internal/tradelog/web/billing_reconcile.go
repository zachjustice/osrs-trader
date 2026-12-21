package web

import (
	"context"
	"net/http"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// StartBillingReconciler recovers open purchases and ended periods even when
// no browser or Plugin is connected, and retries deleted Accounts'
// cancellations until Stripe confirms them. Stripe reads remain outside journal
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

// settleRenewalGrace applies a grace deadline that has passed before a
// request reads or changes access, so advice, Character lists and
// assignment changes observe the fallback on their next request without
// waiting for the sweep or a webhook.
func (s *Server) settleRenewalGrace(w http.ResponseWriter, r *http.Request, j *journal.UserJournal, detail string) bool {
	return s.settleRenewalGraceAt(w, r, j, detail, nowMS())
}

func (s *Server) settleRenewalGraceAt(w http.ResponseWriter, r *http.Request, j *journal.UserJournal, detail string, nowMs int64) bool {
	if _, err := j.Billing().ExpireGrace(r.Context(), nowMs); err != nil {
		s.logger.Printf("flip web: expire renewal grace: %v", err)
		writeError(w, http.StatusInternalServerError, detail)
		return false
	}
	return true
}

func (s *Server) reconcileAllBilling(ctx context.Context) {
	s.cancelRetainedBilling(ctx)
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
		// The deadline needs no Stripe read, so an unreachable Stripe cannot
		// hold an Account in grace past it.
		if _, err := account.Billing().ExpireGrace(ctx, nowMS()); err != nil {
			s.logger.Printf("flip web: billing sweep expire grace: %v", err)
		}
		if err := s.reconcileBilling(ctx, account, ""); err != nil && ctx.Err() == nil {
			s.logger.Printf("flip web: billing sweep reconcile: %v", err)
		}
	}
}
