// Package access decides whether an owned Character may receive advice. The
// caller resolves ownership and supplies current journal facts; the policy
// neither reads storage nor calls a billing provider.
package access

import (
	"encoding/json"
	"errors"
	"fmt"
)

const (
	FreeAllowanceLimit       = 100
	UsageWindowMs      int64 = 7 * 24 * 60 * 60 * 1000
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

// Billing notice kinds. Only renewal_grace has a deadline: the time the
// failed renewal falls back to the Free tier.
const (
	NoticePaymentPending = "payment_pending"
	NoticePaymentFailed  = "payment_failed"
	NoticeRenewalGrace   = "renewal_grace"
)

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

// Decide encodes the Character's access phase from journal facts. It refuses
// facts no Account state produces instead of serving a payload that mixes
// phases, such as paid access with a Free allowance.
func Decide(in Input) (Contract, error) {
	d := Decision{ReassignmentDeadlineMs: in.ReassignmentDeadlineMs}
	switch in.Assignment {
	case AssignmentFree:
		d.State = StateFree
		if in.Allowance != nil && in.Allowance.Uses >= FreeAllowanceLimit {
			d.State = StateFreeExhausted
		}
	case AssignmentPurchased:
		d.State = StatePaid
	case "":
		d.State = StateInactive
		reason := in.InactiveReason
		d.Reason = &reason
	default:
		return Contract{}, fmt.Errorf("access: unknown assignment %q", in.Assignment)
	}
	if in.Assignment != "" && in.InactiveReason != "" {
		return Contract{}, fmt.Errorf("access: %s assignment with inactive reason %q", in.Assignment, in.InactiveReason)
	}
	c := Contract{AccessDecision: d, BillingNotice: in.BillingNotice, Allowance: in.Allowance}
	return c, c.Validate()
}

// Validate reports whether the contract is one Decide can produce. The
// decision and allowance describe one access phase; the billing notice is
// the Account's and is checked only on its own.
func (c Contract) Validate() error {
	if err := c.AccessDecision.validate(); err != nil {
		return err
	}
	if err := c.validateAllowance(); err != nil {
		return err
	}
	return c.BillingNotice.validate()
}

func (d Decision) validate() error {
	if d.State != StateInactive && d.Reason != nil {
		return fmt.Errorf("access: %s access with inactive reason %q", d.State, *d.Reason)
	}
	switch d.State {
	case StateFree, StateFreeExhausted:
		// The free slot never runs a Reassignment cooldown.
		if d.ReassignmentDeadlineMs != nil {
			return fmt.Errorf("access: %s access with a reassignment deadline", d.State)
		}
	case StatePaid:
		// A held purchased slot's cooldown may still be running.
	case StateInactive:
		if d.Reason == nil {
			return errors.New("access: inactive access without a reason")
		}
		switch *d.Reason {
		case ReasonUnassigned:
			if d.ReassignmentDeadlineMs != nil {
				return errors.New("access: unassigned access with a reassignment deadline")
			}
		case ReasonCooldown:
			if d.ReassignmentDeadlineMs == nil {
				return errors.New("access: cooldown access without a reassignment deadline")
			}
		case ReasonNoCapacity:
			// Held slots' cooldowns may block a switch even with none open.
		default:
			return fmt.Errorf("access: unknown inactive reason %q", *d.Reason)
		}
	default:
		return fmt.Errorf("access: unknown state %q", d.State)
	}
	return nil
}

// validateAllowance ties the allowance to the free slot: present only there,
// and spent exactly when the state is free_exhausted. A free Character
// without one is unmetered.
func (c Contract) validateAllowance() error {
	a := c.Allowance
	switch {
	case a == nil && c.AccessDecision.State == StateFreeExhausted:
		return errors.New("access: free_exhausted access without an allowance")
	case a == nil:
		return nil
	case c.AccessDecision.State != StateFree && c.AccessDecision.State != StateFreeExhausted:
		return fmt.Errorf("access: %s access with a Free allowance", c.AccessDecision.State)
	case a.Limit != FreeAllowanceLimit:
		return fmt.Errorf("access: allowance limit %d, want %d", a.Limit, FreeAllowanceLimit)
	case a.Uses < 0:
		return fmt.Errorf("access: negative allowance uses %d", a.Uses)
	case a.WindowEndMs == nil && a.Uses != 0:
		return fmt.Errorf("access: %d uses without a Usage window", a.Uses)
	case (a.Uses >= a.Limit) != (c.AccessDecision.State == StateFreeExhausted):
		return fmt.Errorf("access: %s access with %d of %d uses", c.AccessDecision.State, a.Uses, a.Limit)
	}
	return nil
}

func (n *BillingNotice) validate() error {
	if n == nil {
		return nil
	}
	switch n.Kind {
	case NoticePaymentPending, NoticePaymentFailed:
		if n.DeadlineMs != nil {
			return fmt.Errorf("access: %s billing notice with a deadline", n.Kind)
		}
	case NoticeRenewalGrace:
		if n.DeadlineMs == nil {
			return errors.New("access: renewal_grace billing notice without a deadline")
		}
	default:
		return fmt.Errorf("access: unknown billing notice %q", n.Kind)
	}
	return nil
}

// UnmarshalJSON accepts only a contract Validate accepts.
func (c *Contract) UnmarshalJSON(raw []byte) error {
	type plain Contract
	var decoded plain
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	if err := Contract(decoded).Validate(); err != nil {
		return err
	}
	*c = Contract(decoded)
	return nil
}

// AllowsAdvice reports whether an advice request is answered at all; an
// exhausted Character is answered with sell guidance only.
func (d Decision) AllowsAdvice() bool { return d.State != StateInactive }
func (c Contract) AllowsAdvice() bool { return c.AccessDecision.AllowsAdvice() }

// OffersNewBuys reports whether advice may include a buy price, buy quantity
// or buy plan.
func (d Decision) OffersNewBuys() bool { return d.State == StateFree || d.State == StatePaid }
func (c Contract) OffersNewBuys() bool { return c.AccessDecision.OffersNewBuys() }
