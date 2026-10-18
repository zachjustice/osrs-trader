// Package access decides whether an owned Character may receive advice. The
// caller resolves ownership and supplies current journal facts; the policy
// neither reads storage nor calls a billing provider.
package access

const (
	FreeAllowanceLimit       = 10
	UsageWindowMs      int64 = 24 * 60 * 60 * 1000
	RenewalGraceMs     int64 = 7 * 24 * 60 * 60 * 1000
)

type State string

const (
	StateFree     State = "free"
	StatePaid     State = "paid"
	StateInactive State = "inactive"
	// StateFreeExhausted is the free slot once its Account's current Usage
	// window holds FreeAllowanceLimit uses. Ideas served earlier may still be
	// acted on, so the count can pass the limit; the Character keeps sell
	// guidance for its allocated buys but receives no new-buy advice.
	StateFreeExhausted State = "free_exhausted"
)

type Reason string

const (
	ReasonUnassigned Reason = "unassigned"
	ReasonNoCapacity Reason = "no_capacity"
	ReasonCooldown   Reason = "cooldown"
)

type Assignment string

const (
	AssignmentFree      Assignment = "free"
	AssignmentPurchased Assignment = "purchased"
)

// Allowance and BillingNotice are separate facts so later policy inputs can
// include metering and subscription state without changing advice callers.
type Allowance struct {
	Uses        int    `json:"uses" binding:"required"`
	Limit       int    `json:"limit" binding:"required"`
	WindowEndMs *int64 `json:"window_end_ms" binding:"required" extensions:"x-nullable"`
}

type BillingNotice struct {
	Kind       string `json:"kind" binding:"required" enums:"payment_pending,payment_failed,renewal_grace"`
	DeadlineMs *int64 `json:"deadline_ms" binding:"required" extensions:"x-nullable"`
}

type Input struct {
	Assignment             Assignment
	InactiveReason         Reason
	ReassignmentDeadlineMs *int64
	Allowance              *Allowance
	BillingNotice          *BillingNotice
}

type Decision struct {
	State                  State   `json:"state" binding:"required"`
	Reason                 *Reason `json:"reason" binding:"required" extensions:"x-nullable"`
	ReassignmentDeadlineMs *int64  `json:"reassignment_deadline_ms" binding:"required" extensions:"x-nullable"`
}

type Contract struct {
	AccessDecision Decision       `json:"access_decision"`
	BillingNotice  *BillingNotice `json:"billing_notice"`
	Allowance      *Allowance     `json:"allowance"`
}

func Decide(in Input) Contract {
	d := Decision{ReassignmentDeadlineMs: in.ReassignmentDeadlineMs}
	switch in.Assignment {
	case AssignmentFree:
		d.State = StateFree
		if in.Allowance != nil && in.Allowance.Uses >= FreeAllowanceLimit {
			d.State = StateFreeExhausted
		}
	case AssignmentPurchased:
		d.State = StatePaid
	default:
		d.State = StateInactive
		d.Reason = &in.InactiveReason
	}
	return Contract{AccessDecision: d, BillingNotice: in.BillingNotice, Allowance: in.Allowance}
}

// AllowsAdvice reports whether an advice request is answered at all; an
// exhausted Character is answered with sell guidance only.
func (d Decision) AllowsAdvice() bool { return d.State != StateInactive }
func (c Contract) AllowsAdvice() bool { return c.AccessDecision.AllowsAdvice() }

// OffersNewBuys reports whether advice may include a buy price, buy quantity
// or buy plan.
func (d Decision) OffersNewBuys() bool { return d.State == StateFree || d.State == StatePaid }
func (c Contract) OffersNewBuys() bool { return c.AccessDecision.OffersNewBuys() }
