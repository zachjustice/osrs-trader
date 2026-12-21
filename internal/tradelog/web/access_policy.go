package web

import (
	"net/http"

	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// decisionForCharacter uses the same policy for lists, detection and advice.
// Journal state is always read within the Principal's Account first. An
// error means the journal projected facts no access phase has.
func decisionForCharacter(c journal.Character) (access.Contract, error) {
	in := access.Input{
		Assignment:             access.Assignment(c.SlotKind),
		ReassignmentDeadlineMs: c.ReassignmentDeadlineMs,
		Allowance:              allowanceOf(c.FreeUsage),
		BillingNotice:          billingNotice(c.Payment, c.RenewalGrace),
	}
	if c.Access != journal.AccessActive {
		in.InactiveReason = access.Reason(c.Access)
	}
	return access.Decide(in)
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
		return &access.BillingNotice{Kind: access.NoticePaymentPending}
	case journal.PaymentFailed:
		return &access.BillingNotice{Kind: access.NoticePaymentFailed}
	}
	return nil
}

// graceNotice is the remedy a failed renewal needs: fixing the payment
// method before the deadline, or paying the overdue invoice after the
// fallback to restore the paid plan.
func graceNotice(grace *journal.RenewalGrace) *access.BillingNotice {
	if grace.ExpiredAtMs != nil {
		return &access.BillingNotice{Kind: access.NoticePaymentFailed}
	}
	deadline := grace.DeadlineMs
	return &access.BillingNotice{Kind: access.NoticeRenewalGrace, DeadlineMs: &deadline}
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
func (s *Server) adviceDecision(w http.ResponseWriter, r *http.Request, j *journal.UserJournal, pf *journal.Portfolio) (access.Contract, string, bool) {
	c, err := j.Characters().Find(r.Context(), pf.CharacterID(), nowMS())
	if err != nil {
		s.logger.Printf("flip web: check character access: %v", err)
		writeError(w, http.StatusInternalServerError, "could not check Character access")
		return access.Contract{}, "", false
	}
	if c == nil {
		// ownedPortfolio already resolved this Character, so it was deleted
		// while this request was being served.
		writeErrorCode(w, http.StatusNotFound, "not_found", "Not found.")
		return access.Contract{}, "", false
	}
	decision, err := decisionForCharacter(*c)
	if err != nil {
		s.logger.Printf("flip web: check character access: %v", err)
		writeError(w, http.StatusInternalServerError, "could not check Character access")
		return access.Contract{}, "", false
	}
	if !decision.AllowsAdvice() {
		character, _ := toCharacterJSON(*c) // the same facts were just decided
		writeJSON(w, http.StatusForbidden, characterInactiveBody{
			Detail: "This Character needs an assignment to receive advice.", Code: "character_inactive",
			Character: character,
		})
		return decision, "", false
	}
	return decision, c.AssignmentID, true
}

// gatedDecision is the decision advice is served under. The serving
// transaction's assignment must be the one the request checked, or the
// request settles with journal.ErrAdviceAssignmentChanged. For the free slot
// it follows the usage the serving transaction read, so no use can land
// between deciding and serving; for a purchased slot it is the request's
// check, which the handler repeats once the advice is committed.
func gatedDecision(checked access.Contract, assignmentID string, gate journal.AdviceGate) (access.Contract, error) {
	if assignmentID == "" || assignmentID != gate.Assignment.ID {
		return access.Contract{}, journal.ErrAdviceAssignmentChanged
	}
	switch checked.AccessDecision.State {
	case access.StateFree, access.StateFreeExhausted:
		if gate.Assignment.State != journal.AdviceFree {
			return access.Contract{}, journal.ErrAdviceAssignmentChanged
		}
		return access.Decide(access.Input{
			Assignment: access.AssignmentFree, Allowance: allowanceOf(gate.FreeUsage), BillingNotice: checked.BillingNotice,
		})
	case access.StatePaid:
		if gate.Assignment.State != journal.AdvicePaid {
			return access.Contract{}, journal.ErrAdviceAssignmentChanged
		}
		return checked, nil
	}
	return access.Contract{}, journal.ErrAdviceAssignmentChanged
}

// settleAssignmentChanged answers advice whose assignment changed before it
// was saved: with the Character's current refusal, or 409 when its new
// assignment still allows advice.
func (s *Server) settleAssignmentChanged(w http.ResponseWriter, r *http.Request, j *journal.UserJournal, pf *journal.Portfolio) {
	if _, _, ok := s.adviceDecision(w, r, j, pf); ok {
		writeErrorCode(w, http.StatusConflict, "access_changed", "Character access changed; request fresh advice.")
	}
}
