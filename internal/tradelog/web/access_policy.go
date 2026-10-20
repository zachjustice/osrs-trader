package web

import (
	"net/http"

	"github.com/zachjustice/osrs-trader/internal/access"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// decisionForCharacter uses the same policy for lists, detection and advice.
// Journal state is always read within the Principal's Account first.
func decisionForCharacter(c journal.Character) access.Contract {
	return access.Decide(access.Input{
		Assignment:             access.Assignment(c.SlotKind),
		InactiveReason:         access.Reason(c.Access),
		ReassignmentDeadlineMs: c.ReassignmentDeadlineMs,
		Allowance:              allowanceOf(c.FreeUsage),
		BillingNotice:          graceNotice(c.RenewalGrace),
	})
}

// graceNotice is the remedy a failed renewal needs: fixing the payment
// method before the deadline, or paying the overdue invoice after the
// fallback to restore the paid plan.
func graceNotice(grace *journal.RenewalGrace) *access.BillingNotice {
	if grace == nil {
		return nil
	}
	if grace.ExpiredAtMs != nil {
		return &access.BillingNotice{Kind: "payment_failed"}
	}
	deadline := grace.DeadlineMs
	return &access.BillingNotice{Kind: "renewal_grace", DeadlineMs: &deadline}
}

// allowanceOf is the Free allowance a client shows for usage; nil usage is
// unmetered.
func allowanceOf(usage *journal.FreeUsage) *access.Allowance {
	if usage == nil {
		return nil
	}
	return &access.Allowance{Uses: usage.Uses, Limit: access.FreeAllowanceLimit, WindowEndMs: usage.WindowEndMs}
}

func (s *Server) adviceDecision(w http.ResponseWriter, r *http.Request, j *journal.UserJournal, pf *journal.Portfolio) (access.Contract, bool) {
	if !s.settleRenewalGrace(w, r, j, "could not check Character access") {
		return access.Contract{}, false
	}
	listed, err := j.Characters().List(r.Context(), nowMS())
	if err != nil {
		s.logger.Printf("flip web: check character access: %v", err)
		writeError(w, http.StatusInternalServerError, "could not check Character access")
		return access.Contract{}, false
	}
	for _, c := range listed.Characters {
		if c.CharacterID == pf.CharacterID() {
			decision := decisionForCharacter(c)
			if !decision.AllowsAdvice() {
				writeErrorCode(w, http.StatusForbidden, "character_inactive", "This Character needs an assignment to receive advice.")
				return decision, false
			}
			return decision, true
		}
	}
	// ownedPortfolio already resolved this Character. A missing row here means
	// it was deleted while this request was being served.
	writeErrorCode(w, http.StatusNotFound, "not_found", "Not found.")
	return access.Contract{}, false
}

// gatedDecision is the decision advice is served under. For the free slot it
// follows the usage the serving transaction read, so no use can land between
// deciding and serving; for any other Character it is the request's check,
// which the handler repeats once the advice is committed.
func gatedDecision(checked access.Contract, gate journal.AdviceGate) access.Contract {
	if gate.FreeUsage == nil {
		return checked
	}
	return access.Decide(access.Input{
		Assignment: access.AssignmentFree, Allowance: allowanceOf(gate.FreeUsage), BillingNotice: checked.BillingNotice,
	})
}
