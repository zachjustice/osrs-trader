package billing

import "github.com/zachjustice/quality-flipping-algorithm/internal/access"

// State is where an Account stands between paid capacity and renewal grace.
// It is derived from the billing row, never stored.
type State string

const (
	// StateFree: no capacity and no grace.
	StateFree State = "free"
	// StatePaid: a Subscription grants capacity.
	StatePaid State = "paid"
	// StateGrace: the renewal failed and its deadline has not passed, so the
	// plan stays granted.
	StateGrace State = "grace"
	// StateLapsed: the deadline passed unpaid and the Account fell back to
	// the Free tier; paying the overdue renewal restores the plan.
	StateLapsed State = "lapsed"
	// StateRestored: Paid again after Lapsed, until the period renews
	// normally.
	StateRestored State = "restored"
	// StateComp: a Test Account's capacity with no Subscription behind it.
	StateComp State = "comp"
)

// Account is every billing column reconciliation decides. Zero stands for
// NULL in the Subscription, period, grace and restored fields.
type Account struct {
	SubscriptionID     string
	SubscriptionStatus string
	Interval           Interval
	Capacity           int
	PeriodEndMs        int64
	Marker             Marker
	FutureRevision     int64
	// GracePeriodEndMs is the failed renewal's period and GraceDeadlineMs
	// its fixed deadline; GraceExpiredAtMs is when the Account fell back.
	GracePeriodEndMs int64
	GraceDeadlineMs  int64
	GraceExpiredAtMs int64
	RestoredAtMs     int64
}

func (a Account) State() State {
	switch {
	case a.GraceExpiredAtMs != 0:
		return StateLapsed
	case a.GraceDeadlineMs != 0:
		return StateGrace
	case a.Capacity == 0:
		return StateFree
	case a.SubscriptionID == "":
		return StateComp
	case a.RestoredAtMs != 0:
		return StateRestored
	}
	return StatePaid
}

// Increase is an Account's pending capacity increase.
type Increase struct {
	SubscriptionID string
	InvoiceID      string
	Characters     int
}

// Prior is the billing row and the pending increase before an observation.
type Prior struct {
	Account
	PendingIncrease *Increase
}

// GraceAction is what one transition does to the renewal grace.
type GraceAction int

const (
	GraceNone GraceAction = iota
	// GraceHold: the renewal failed inside the deadline, so the plan Stripe
	// bills for the new period stays granted.
	GraceHold
	// GraceExpire: the deadline passed unpaid.
	GraceExpire
	// GraceRestore: the overdue renewal was paid after the fallback.
	GraceRestore
	// GraceClear: the renewal was paid inside grace, or the Subscription
	// ended or was replaced, so the fallback snapshot is discarded.
	GraceClear
)

// Transition is what one observation does to an Account.
type Transition struct {
	State   State
	Account Account
	Grace   GraceAction
	// Fallback: the paid assignments fall back to the Free tier, keeping a
	// snapshot, before any restore.
	Fallback bool
	// HeldCapacity is the capacity the slots hold just before Account is
	// applied: the prior capacity, or 0 after Fallback.
	HeldCapacity int
	// Renews: the plan carries into Current's period, so a future scheduled
	// for that boundary takes effect.
	Renews bool
}

// Next decides the Account's billing row from one observation. The grace
// deadline is the failed invoice's creation plus the grace period, so
// Stripe's retries, duplicate events and later sweeps all find the same
// deadline. Lapsed grants nothing until the overdue renewal is paid.
func Next(prior Prior, d Decision, nowMs int64) Transition {
	p := prior.Account
	next := p
	next.Marker = d.Marker
	t := Transition{HeldCapacity: p.Capacity}
	// Comp has no Subscription to lose; only a paid one replaces it.
	if p.State() == StateComp && !d.Paid {
		t.State, t.Account = StateComp, next
		return t
	}
	cur := d.Current
	sameSub := cur != nil && cur.SubscriptionID == p.SubscriptionID
	// A deadline that passed before this payment was seen falls back first,
	// so the payment restores the snapshot instead of buying anew.
	if d.Paid && sameSub && p.State() == StateGrace && p.Capacity > 0 && p.GraceDeadlineMs <= nowMs {
		t.Fallback, t.HeldCapacity = true, 0
		next.GraceExpiredAtMs = nowMs
	}
	held := t.HeldCapacity

	next.SubscriptionID, next.SubscriptionStatus, next.Interval, next.PeriodEndMs = "", "", "", 0
	if cur != nil {
		next.SubscriptionID, next.SubscriptionStatus, next.Interval, next.PeriodEndMs = cur.SubscriptionID, cur.Status, cur.Interval, cur.CurrentPeriodEndMs
	}
	capacity := d.Capacity
	openRenewal := cur != nil && !d.Paid && cur.Status == "active" && cur.LatestInvoiceStatus == "open" &&
		sameSub && held > 0 && p.PeriodEndMs > 0 && p.PeriodEndMs <= nowMs && cur.CurrentPeriodEndMs > p.PeriodEndMs
	if openRenewal {
		capacity = CapacityForQuantity(cur.Quantity)
	}
	if cur != nil && !d.Paid && sameSub && p.PeriodEndMs > nowMs {
		capacity, next.PeriodEndMs = held, p.PeriodEndMs
	}
	if inc := prior.PendingIncrease; cur != nil && !d.Paid && inc != nil && inc.InvoiceID != "" && d.Invoices[inc.InvoiceID] == "paid" &&
		inc.SubscriptionID == cur.SubscriptionID && inc.Characters == CapacityForQuantity(cur.Quantity) {
		capacity = CapacityForQuantity(cur.Quantity)
	}

	t.Grace = nextGrace(&next, p, d, sameSub, held, nowMs)
	switch t.Grace {
	case GraceHold:
		capacity, next.PeriodEndMs = CapacityForQuantity(cur.Quantity), cur.CurrentPeriodEndMs
	case GraceExpire:
		t.Fallback = held > 0
		t.HeldCapacity, held = 0, 0
		next.GraceExpiredAtMs = nowMs
	case GraceRestore, GraceClear:
		next.GracePeriodEndMs, next.GraceDeadlineMs, next.GraceExpiredAtMs = 0, 0, 0
	}
	if next.GraceExpiredAtMs != 0 {
		capacity = 0
	}
	next.Capacity = capacity

	// The restored notice describes the restored Subscription, so it ends
	// with that Subscription or its next paid period.
	switch {
	case t.Grace == GraceRestore:
		next.RestoredAtMs = nowMs
	case !sameSub, d.Paid && next.PeriodEndMs > p.PeriodEndMs:
		next.RestoredAtMs = 0
	}
	if t.Fallback {
		next.FutureRevision++
	}
	if held > 0 && (capacity != held || cur != nil && next.PeriodEndMs != p.PeriodEndMs) {
		next.FutureRevision++
	}
	t.Renews = cur != nil && (d.Paid || t.Grace == GraceHold || openRenewal)
	t.State, t.Account = next.State(), next
	return t
}

// nextGrace starts grace at the first failed renewal of a period and decides
// what this observation does to it, writing a new grace into next.
func nextGrace(next *Account, p Account, d Decision, sameSub bool, held int, nowMs int64) GraceAction {
	cur := d.Current
	switch {
	case !sameSub:
		// Grace belongs to the Subscription whose renewal failed: once it
		// ended or another replaced it, paying never restores its snapshot.
		if p.GraceDeadlineMs != 0 {
			return GraceClear
		}
		return GraceNone
	case d.Paid && next.GraceExpiredAtMs != 0:
		return GraceRestore
	case d.Paid && p.GraceDeadlineMs != 0:
		return GraceClear
	case !cur.RenewalFailed(), next.GraceExpiredAtMs != 0:
		return GraceNone
	}
	if p.GraceDeadlineMs == 0 || p.GracePeriodEndMs != cur.CurrentPeriodEndMs {
		if held == 0 {
			return GraceNone
		}
		start := cur.LatestInvoiceCreatedUnix * 1000
		if start <= 0 {
			start = nowMs
		}
		next.GracePeriodEndMs, next.GraceDeadlineMs, next.GraceExpiredAtMs, next.RestoredAtMs = cur.CurrentPeriodEndMs, start+access.RenewalGraceMs, 0, 0
	}
	if nowMs < next.GraceDeadlineMs {
		return GraceHold
	}
	return GraceExpire
}
