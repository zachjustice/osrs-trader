// Package billing sells Character capacity through Stripe and decides what
// Stripe's current state grants. It holds no database handle: Next turns what
// Decide returns into the Account's billing row, which the journal writes
// once, and the HTTP layer calls Stripe through Client before, never inside,
// a journal transaction.
//
// One Product has a monthly and an annual recurring Price per unit, and the
// Subscription has one item whose quantity is one plus the Additional
// character packs (ADR 0017). Clients name Character capacity, never a
// quantity, Price or amount; Plan is the only translation between the two.
//
// Stripe's event payloads are only triggers. Decide reads the Subscriptions
// and Checkout Sessions Stripe reports now, so a duplicate, late or reordered
// event can only lead to the same answer.
package billing

import (
	"errors"
	"slices"
)

// Interval is a Subscription's billing schedule.
type Interval string

const (
	Monthly Interval = "monthly"
	Annual  Interval = "annual"
)

// Currency is the one currency the Prices charge in.
const Currency = "usd"

// Capacities are the Character capacities on sale: the included slot plus
// zero to three Additional character packs of two slots each.
var Capacities = []int{1, 3, 5, 7}

// ErrInvalidPlan rejects a capacity that is not on sale or an unknown
// interval.
var ErrInvalidPlan = errors.New("billing: choose 1, 3, 5 or 7 Characters, monthly or annual")

// Plan is one purchasable Character capacity on one schedule.
type Plan struct {
	Characters int
	Interval   Interval
}

// ParsePlan validates what a client asked to buy.
func ParsePlan(characters int, interval string) (Plan, error) {
	i := Interval(interval)
	if !slices.Contains(Capacities, characters) || !i.valid() {
		return Plan{}, ErrInvalidPlan
	}
	return Plan{Characters: characters, Interval: i}, nil
}

func (i Interval) valid() bool { return i == Monthly || i == Annual }

// Quantity is the Subscription item quantity: one plus the packs.
func (p Plan) Quantity() int64 { return int64(1 + (p.Characters-1)/2) }

// AmountCents is what one period of the plan costs.
func (p Plan) AmountCents() int64 { return p.Quantity() * UnitAmountCents(p.Interval) }

// UnitAmountCents is one quantity unit's price: the annual charge is ten
// monthly payments, collected in full.
func UnitAmountCents(i Interval) int64 {
	if i == Annual {
		return 1000
	}
	return 100
}

// CapacityForQuantity is the purchased Character capacity a Subscription
// item quantity grants.
func CapacityForQuantity(q int64) int {
	if q < 1 {
		return 0
	}
	return int(2*q - 1)
}
