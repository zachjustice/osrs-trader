package billing

// Future is the Account's scheduled next-period plan: the renewal choice,
// interval and quantity Stripe should bill from EffectiveAtMs.
type Future struct {
	SubscriptionID string
	Renew          bool
	Interval       Interval
	Quantity       int64
	EffectiveAtMs  int64
}

// FutureSettlement is what one observation does to the scheduled plan.
type FutureSettlement int

const (
	// FutureUnresolved: the observation has not shown the plan's boundary
	// as scheduled, so the plan and its Character selection stay.
	FutureUnresolved FutureSettlement = iota
	// FutureApplied: Stripe renewed into exactly the planned period, so its
	// Character selection takes effect and the plan is consumed.
	FutureApplied
	// FutureCleared: the plan has nothing left to apply (the Subscription
	// ended, or it only restated the paid plan) and is discarded unapplied.
	FutureCleared
)

// SettleFuture decides the scheduled plan from the transition an observation
// made. Applying needs the whole plan to match the renewal Stripe billed:
// Subscription, renewal, interval and quantity. A renewal Stripe billed
// differently, including one the plan cancelled, leaves the plan for the
// next boundary instead of being read as its fulfilment.
func SettleFuture(f Future, prior Account, t Transition, d Decision, nowMs int64) FutureSettlement {
	cur := d.Current
	if f.SubscriptionID == "" {
		return FutureUnresolved
	}
	if cur == nil {
		if t.Account.Capacity == 0 && t.HeldCapacity > 0 {
			return FutureCleared
		}
		return FutureUnresolved
	}
	if f.SubscriptionID != cur.SubscriptionID || !f.Renew || f.Interval != cur.Interval || f.Quantity != cur.Quantity {
		return FutureUnresolved
	}
	if t.Renews && prior.PeriodEndMs > 0 && cur.CurrentPeriodEndMs > f.EffectiveAtMs && t.Account.Capacity == CapacityForQuantity(f.Quantity) {
		return FutureApplied
	}
	if d.Paid && t.Account.PeriodEndMs > prior.PeriodEndMs && f.EffectiveAtMs <= nowMs {
		return FutureCleared
	}
	return FutureUnresolved
}
