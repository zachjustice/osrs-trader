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
		BillingNotice:          billingNotice(c.Payment, c.RenewalGrace),
	})
}

// billingNotice is the Account's billing state a client offers a remedy
// for, whatever any one Character's access: a pending payment needs no
// second purchase, and a failed one needs its payment fixed. An unpaid
// renewal outranks earlier purchase outcomes: it is the one that changes
// access next.
func billingNotice(payment journal.PaymentStatus, grace *journal.RenewalGrace) *access.BillingNotice {
	if grace != nil {
		return graceNotice(grace)
	}
	switch payment {
	case journal.PaymentPending:
		return &access.BillingNotice{Kind: "payment_pending"}
	case journal.PaymentFailed:
		return &access.BillingNotice{Kind: "payment_failed"}
	}
	return nil
}

// graceNotice is the remedy a failed renewal needs: fixing the payment
// method before the deadline, or paying the overdue invoice after the
// fallback to restore the paid plan.
func graceNotice(grace *journal.RenewalGrace) *access.BillingNotice {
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

// characterInactiveBody is an advice route's 403 for a Character without an
// assignment. It carries the Character as the detection and list routes
// would show it now, so a client already holding advice learns why it
// stopped, and what remedies it, from the same request.
type characterInactiveBody struct {
	Detail    string         `json:"detail" binding:"required"`
	Code      string         `json:"code" binding:"required" enums:"character_inactive"`
	Character *characterJSON `json:"character" binding:"required"`
}

// adviceForbiddenBody covers both an inactive Character and an insufficient
// Plugin scope. Only character_inactive carries the current Character.
type adviceForbiddenBody struct {
	Detail    string         `json:"detail" binding:"required"`
	Code      string         `json:"code" binding:"required" enums:"character_inactive,insufficient_scope"`
	Character *characterJSON `json:"character,omitempty"`
}

// adviceDecision is the Character's current access decision, after any
// expired renewal grace is settled. It writes the refusal itself: 403 for an
// inactive Character, 404 for one deleted while the request was served.
func (s *Server) adviceDecision(w http.ResponseWriter, r *http.Request, j *journal.UserJournal, pf *journal.Portfolio) (access.Contract, bool) {
	c, err := j.Characters().Find(r.Context(), pf.CharacterID(), nowMS())
	if err != nil {
		s.logger.Printf("flip web: check character access: %v", err)
		writeError(w, http.StatusInternalServerError, "could not check Character access")
		return access.Contract{}, false
	}
	if c == nil {
		// ownedPortfolio already resolved this Character, so it was deleted
		// while this request was being served.
		writeErrorCode(w, http.StatusNotFound, "not_found", "Not found.")
		return access.Contract{}, false
	}
	decision := decisionForCharacter(*c)
	if !decision.AllowsAdvice() {
		writeJSON(w, http.StatusForbidden, characterInactiveBody{
			Detail: "This Character needs an assignment to receive advice.", Code: "character_inactive",
			Character: toCharacterJSON(*c),
		})
		return decision, false
	}
	return decision, true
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
