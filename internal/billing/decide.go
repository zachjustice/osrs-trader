package billing

import "sort"

// Subscription is what Stripe reports about one of a Customer's
// Subscriptions now.
type Subscription struct {
	ID      string
	Status  string
	PriceID string
	// Quantity is the single item's quantity, 0 when the Subscription has no
	// single item.
	Quantity                 int64
	ItemID                   string
	PendingUpdate            bool
	CreatedUnix              int64
	CurrentPeriodEndMs       int64
	LatestInvoiceStatus      string
	LatestInvoiceID          string
	LatestInvoiceCreatedUnix int64
}

// Session is what Stripe reports about one Checkout Session now. Status is
// "open", "complete" or "expired"; a Session Stripe no longer knows is
// reported as expired.
type Session struct {
	ID             string
	Status         string
	SubscriptionID string
}

// Observation is one read of a Customer's billing state from Stripe.
type Observation struct {
	Subscriptions []Subscription
	Sessions      map[string]Session
	Invoices      map[string]string
}

// Outcome is what a purchase's Checkout Session came to.
type Outcome string

const (
	// OutcomePending: the Session is open, or paid for but its Subscription
	// is not paid yet.
	OutcomePending Outcome = "pending"
	// OutcomeCompleted: the Session's Subscription is the Account's current
	// one and paid.
	OutcomeCompleted Outcome = "completed"
	// OutcomeAbandoned: the Session expired unpaid.
	OutcomeAbandoned Outcome = "abandoned"
	// OutcomeFailed: the Session's Subscription ended without being paid.
	OutcomeFailed Outcome = "failed"
)

// Current is the Account's current Subscription as the app mirrors it.
type Current struct {
	SubscriptionID      string
	Status              string
	Interval            Interval
	Quantity            int64
	CurrentPeriodEndMs  int64
	LatestInvoiceID     string
	LatestInvoiceStatus string
	// LatestInvoiceCreatedUnix is when Stripe created the latest invoice. For
	// a failed renewal it is fixed however often Stripe retries collection.
	LatestInvoiceCreatedUnix int64
	PendingUpdate            bool
}

// RenewalFailed is a Subscription whose renewal invoice Stripe could not
// collect and is still retrying. Only a Subscription that was paid can reach
// these statuses: a failed first payment stays incomplete, and a failed
// capacity increase leaves its pending update aside without changing status.
func (c Current) RenewalFailed() bool { return c.Status == "past_due" || c.Status == "unpaid" }

// Decision is what an Observation grants.
type Decision struct {
	Marker   Marker
	Invoices map[string]string
	// Current is the earliest Subscription that has not ended and bills one
	// of the configured Prices; nil when there is none.
	Current *Current
	// Paid is whether Current is paid up, and Capacity the purchased
	// Character capacity it grants then (0 otherwise). Returning from
	// Checkout, an open invoice and a failed first payment are all unpaid.
	Paid     bool
	Capacity int
	// Outcomes holds an Outcome for every Session observed.
	Outcomes map[string]Outcome
	// Duplicates lists further unended Subscriptions beyond Current, which
	// the one-open-Checkout rule should make impossible.
	Duplicates []string
	// Ended lists IDs explicitly observed in a terminal status, regardless
	// of Price or quantity. A live Subscription can also be ineligible.
	Ended []string
}

// Marker orders Stripe snapshots by the invoice and billing period they
// describe. Within one invoice, settlement and ending a subscription advance
// the state; a delayed older read cannot revoke a confirmed payment.
type Marker struct {
	PeriodEndMs        int64
	InvoiceCreatedUnix int64
	InvoiceID          string
	Stage              int
}

func (m Marker) Compare(other Marker) int {
	for _, pair := range [][2]int64{{m.InvoiceCreatedUnix, other.InvoiceCreatedUnix}, {m.PeriodEndMs, other.PeriodEndMs}} {
		if pair[0] < pair[1] {
			return -1
		}
		if pair[0] > pair[1] {
			return 1
		}
	}
	// Stripe invoice IDs identify an invoice but do not encode creation order.
	if m.Stage < other.Stage {
		return -1
	}
	if m.Stage > other.Stage {
		return 1
	}
	return 0
}

// ended is a Subscription Stripe will never bill again.
func ended(status string) bool {
	return status == "canceled" || status == "incomplete_expired"
}

// paid is a Subscription whose latest invoice is settled. past_due and
// unpaid follow a failed renewal and grant nothing here.
func paid(status, invoice string) bool { return status == "active" && invoice == "paid" }

// Decide derives the Account's current Subscription, its capacity and every
// observed purchase's outcome from one Observation.
func Decide(prices Prices, obs Observation) Decision {
	d := Decision{Outcomes: map[string]Outcome{}}
	subs := append([]Subscription(nil), obs.Subscriptions...)
	sort.SliceStable(subs, func(i, j int) bool {
		if subs[i].CreatedUnix != subs[j].CreatedUnix {
			return subs[i].CreatedUnix < subs[j].CreatedUnix
		}
		return subs[i].ID < subs[j].ID
	})
	byID := map[string]Subscription{}
	for _, sub := range subs {
		stage := 1
		if paid(sub.Status, sub.LatestInvoiceStatus) {
			stage = 2
		}
		if ended(sub.Status) {
			stage = 3
			d.Ended = append(d.Ended, sub.ID)
		}
		marker := Marker{PeriodEndMs: sub.CurrentPeriodEndMs, InvoiceCreatedUnix: sub.LatestInvoiceCreatedUnix, InvoiceID: sub.LatestInvoiceID, Stage: stage}
		if marker.Compare(d.Marker) > 0 {
			d.Marker = marker
		}
		byID[sub.ID] = sub
		interval, ours := prices.Interval(sub.PriceID)
		if !ours || sub.Quantity < 1 || ended(sub.Status) {
			continue
		}
		if d.Current != nil {
			d.Duplicates = append(d.Duplicates, sub.ID)
			continue
		}
		d.Current = &Current{SubscriptionID: sub.ID, Status: sub.Status, Interval: interval,
			Quantity: sub.Quantity, CurrentPeriodEndMs: sub.CurrentPeriodEndMs, LatestInvoiceID: sub.LatestInvoiceID, LatestInvoiceStatus: sub.LatestInvoiceStatus,
			LatestInvoiceCreatedUnix: sub.LatestInvoiceCreatedUnix, PendingUpdate: sub.PendingUpdate}
		if paid(sub.Status, sub.LatestInvoiceStatus) {
			d.Paid = true
			d.Capacity = CapacityForQuantity(sub.Quantity)
		}
	}
	for id, session := range obs.Sessions {
		switch session.Status {
		case "expired":
			d.Outcomes[id] = OutcomeAbandoned
		case "complete":
			sub, known := byID[session.SubscriptionID]
			switch {
			case known && ended(sub.Status):
				d.Outcomes[id] = OutcomeFailed
			case known && d.Paid && d.Current.SubscriptionID == sub.ID:
				d.Outcomes[id] = OutcomeCompleted
			default:
				d.Outcomes[id] = OutcomePending
			}
		default:
			d.Outcomes[id] = OutcomePending
		}
	}
	return d
}
