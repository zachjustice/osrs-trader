package billing

import (
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
)

func TestNext(t *testing.T) {
	const (
		now       int64 = 10_000_000_000
		periodEnd int64 = now - 60_000
		nextEnd   int64 = periodEnd + 30*24*60*60*1000
		renewal   int64 = periodEnd / 1000
		deadline        = renewal*1000 + access.RenewalGraceMs
	)
	sub := func(status, invoice string, quantity, end int64) *Current {
		return &Current{SubscriptionID: "sub_1", Status: status, Interval: Monthly, Quantity: quantity,
			CurrentPeriodEndMs: end, LatestInvoiceID: "in_renewal", LatestInvoiceStatus: invoice, LatestInvoiceCreatedUnix: renewal}
	}
	paid := func(quantity, end int64) Decision {
		return Decision{Current: sub("active", "paid", quantity, end), Paid: true, Capacity: CapacityForQuantity(quantity)}
	}
	pastDue := func(quantity int64) Decision {
		return Decision{Current: sub("past_due", "open", quantity, nextEnd)}
	}
	ended := Decision{}
	// replacement is a different Subscription bought after sub_1.
	replacement := func(status, invoice string, end int64) Decision {
		d := Decision{Current: &Current{SubscriptionID: "sub_2", Status: status, Interval: Monthly, Quantity: 2,
			CurrentPeriodEndMs: end, LatestInvoiceID: "in_replacement", LatestInvoiceStatus: invoice, LatestInvoiceCreatedUnix: now / 1000}}
		if status == "active" && invoice == "paid" {
			d.Paid, d.Capacity = true, 3
		}
		return d
	}
	noRestoration := func(t *testing.T, a Account) {
		t.Helper()
		if a.RestoredAtMs != 0 || a.GracePeriodEndMs != 0 || a.GraceDeadlineMs != 0 || a.GraceExpiredAtMs != 0 {
			t.Errorf("the old Subscription's grace or restoration survived: %+v", a)
		}
	}
	paidRow := Account{SubscriptionID: "sub_1", SubscriptionStatus: "active", Interval: Monthly, Capacity: 3, PeriodEndMs: periodEnd, FutureRevision: 4}
	graceRow := paidRow
	graceRow.SubscriptionStatus, graceRow.PeriodEndMs = "past_due", nextEnd
	graceRow.GracePeriodEndMs, graceRow.GraceDeadlineMs = nextEnd, deadline
	lapsedRow := graceRow
	lapsedRow.Capacity, lapsedRow.GraceExpiredAtMs = 0, deadline+1
	restoredRow := paidRow
	restoredRow.PeriodEndMs, restoredRow.RestoredAtMs = nextEnd, now-1000
	compRow := Account{Capacity: 7}
	increase := &Increase{SubscriptionID: "sub_1", InvoiceID: "in_increase", Characters: 5}
	withInvoice := func(d Decision, id, status string) Decision {
		d.Invoices = map[string]string{id: status}
		return d
	}

	for _, tc := range []struct {
		name     string
		prior    Prior
		decision Decision
		now      int64
		state    State
		grace    GraceAction
		capacity int
		fallback bool
		held     int
		check    func(t *testing.T, a Account)
	}{
		{name: "free buys", prior: Prior{Account: Account{}}, decision: paid(2, nextEnd), now: now,
			state: StatePaid, capacity: 3},
		{name: "free stays free on an unpaid checkout", prior: Prior{Account: Account{}},
			decision: Decision{Current: sub("incomplete", "open", 2, nextEnd)}, now: now, state: StateFree},
		{name: "free ignores a failed renewal it never paid for", prior: Prior{Account: Account{SubscriptionID: "sub_1"}},
			decision: pastDue(2), now: now, state: StateFree,
			check: func(t *testing.T, a Account) {
				if a.GraceDeadlineMs != 0 {
					t.Errorf("grace started from Free: %+v", a)
				}
			}},
		{name: "paid renews", prior: Prior{Account: paidRow}, decision: paid(2, nextEnd), now: now,
			state: StatePaid, capacity: 3, held: 3,
			check: func(t *testing.T, a Account) {
				if a.PeriodEndMs != nextEnd || a.FutureRevision != 5 {
					t.Errorf("renewal = %+v", a)
				}
			}},
		{name: "paid subscription ends", prior: Prior{Account: paidRow}, decision: ended, now: now,
			state: StateFree, held: 3,
			check: func(t *testing.T, a Account) {
				if a.SubscriptionID != "" || a.PeriodEndMs != 0 {
					t.Errorf("ended Subscription still mirrored: %+v", a)
				}
			}},
		{name: "paid renewal fails and grace starts", prior: Prior{Account: paidRow}, decision: pastDue(2), now: now,
			state: StateGrace, grace: GraceHold, capacity: 3, held: 3,
			check: func(t *testing.T, a Account) {
				if a.GraceDeadlineMs != deadline || a.GracePeriodEndMs != nextEnd || a.PeriodEndMs != nextEnd {
					t.Errorf("grace = %+v, want deadline %d", a, deadline)
				}
			}},
		{name: "paid unpaid read inside the period keeps the plan", prior: Prior{Account: Account{SubscriptionID: "sub_1", SubscriptionStatus: "active", Interval: Monthly, Capacity: 3, PeriodEndMs: nextEnd}},
			decision: Decision{Current: sub("active", "open", 2, nextEnd)}, now: now, state: StatePaid, capacity: 3, held: 3},
		{name: "paid open renewal invoice after the period keeps the plan", prior: Prior{Account: paidRow},
			decision: Decision{Current: sub("active", "open", 2, nextEnd)}, now: now, state: StatePaid, capacity: 3, held: 3},
		{name: "paid increase invoice paid while active grants it", prior: Prior{Account: Account{SubscriptionID: "sub_1", SubscriptionStatus: "active", Interval: Monthly, Capacity: 3, PeriodEndMs: nextEnd}, PendingIncrease: increase},
			decision: withInvoice(Decision{Current: sub("active", "open", 3, nextEnd)}, "in_increase", "paid"), now: now,
			state: StatePaid, capacity: 5, held: 3},
		{name: "grace retry keeps the deadline", prior: Prior{Account: graceRow}, decision: pastDue(2), now: now + 1000,
			state: StateGrace, grace: GraceHold, capacity: 3, held: 3,
			check: func(t *testing.T, a Account) {
				if a.GraceDeadlineMs != deadline {
					t.Errorf("deadline moved: %+v", a)
				}
			}},
		{name: "grace paid inside the deadline clears", prior: Prior{Account: graceRow}, decision: paid(2, nextEnd), now: now,
			state: StatePaid, grace: GraceClear, capacity: 3, held: 3},
		{name: "grace deadline passes unpaid", prior: Prior{Account: graceRow}, decision: pastDue(2), now: deadline,
			state: StateLapsed, grace: GraceExpire, fallback: true,
			check: func(t *testing.T, a Account) {
				if a.GraceExpiredAtMs != deadline || a.GraceDeadlineMs != deadline || a.FutureRevision != 5 {
					t.Errorf("expiry = %+v", a)
				}
			}},
		{name: "grace paid after an unswept deadline falls back then restores", prior: Prior{Account: graceRow}, decision: paid(2, nextEnd), now: deadline + 5,
			state: StateRestored, grace: GraceRestore, capacity: 3, fallback: true,
			check: func(t *testing.T, a Account) {
				if a.RestoredAtMs != deadline+5 || a.GraceDeadlineMs != 0 || a.GraceExpiredAtMs != 0 {
					t.Errorf("restore = %+v", a)
				}
			}},
		{name: "grace subscription ends", prior: Prior{Account: graceRow}, decision: ended, now: now,
			state: StateFree, grace: GraceClear, held: 3},
		{name: "lapsed stays lapsed while past due", prior: Prior{Account: lapsedRow}, decision: pastDue(2), now: deadline + 10,
			state: StateLapsed,
			check: func(t *testing.T, a Account) {
				if a.GraceExpiredAtMs != lapsedRow.GraceExpiredAtMs {
					t.Errorf("expiry moved: %+v", a)
				}
			}},
		{name: "lapsed with a paid increase invoice and a past-due subscription grants nothing", prior: Prior{Account: lapsedRow, PendingIncrease: increase},
			decision: withInvoice(pastDue(3), "in_increase", "paid"), now: deadline + 10, state: StateLapsed},
		{name: "lapsed pays the overdue renewal", prior: Prior{Account: lapsedRow}, decision: paid(2, nextEnd), now: deadline + 10,
			state: StateRestored, grace: GraceRestore, capacity: 3,
			check: func(t *testing.T, a Account) {
				if a.RestoredAtMs != deadline+10 || a.GracePeriodEndMs != 0 {
					t.Errorf("restore = %+v", a)
				}
			}},
		{name: "lapsed subscription ends", prior: Prior{Account: lapsedRow}, decision: ended, now: deadline + 10,
			state: StateFree, grace: GraceClear},
		{name: "restored keeps its notice within the period", prior: Prior{Account: restoredRow}, decision: paid(2, nextEnd), now: now,
			state: StateRestored, capacity: 3, held: 3},
		{name: "restored renews normally", prior: Prior{Account: restoredRow}, decision: paid(2, nextEnd+30*24*60*60*1000), now: nextEnd + 1,
			state: StatePaid, capacity: 3, held: 3},
		{name: "restored renewal fails", prior: Prior{Account: restoredRow},
			decision: Decision{Current: &Current{SubscriptionID: "sub_1", Status: "past_due", Interval: Monthly, Quantity: 2, CurrentPeriodEndMs: nextEnd + 30*24*60*60*1000, LatestInvoiceStatus: "open", LatestInvoiceCreatedUnix: nextEnd / 1000}},
			now:      nextEnd + 1, state: StateGrace, grace: GraceHold, capacity: 3, held: 3,
			check: func(t *testing.T, a Account) {
				if a.RestoredAtMs != 0 {
					t.Errorf("restored notice survived a new grace: %+v", a)
				}
			}},
		{name: "restored subscription ends", prior: Prior{Account: restoredRow}, decision: ended, now: now,
			state: StateFree, held: 3, check: noRestoration},
		{name: "restored replaced by an unpaid subscription", prior: Prior{Account: restoredRow},
			decision: replacement("incomplete", "open", nextEnd), now: now, state: StateFree, held: 3, check: noRestoration},
		{name: "restored replaced by a paid subscription ending sooner", prior: Prior{Account: restoredRow},
			decision: replacement("active", "paid", nextEnd-1000), now: now, state: StatePaid, capacity: 3, held: 3, check: noRestoration},
		{name: "grace replaced by an unpaid subscription", prior: Prior{Account: graceRow},
			decision: replacement("incomplete", "open", nextEnd), now: now, state: StateFree, grace: GraceClear, held: 3, check: noRestoration},
		{name: "lapsed replaced by an unpaid subscription", prior: Prior{Account: lapsedRow},
			decision: replacement("incomplete", "open", nextEnd), now: deadline + 10, state: StateFree, grace: GraceClear, check: noRestoration},
		{name: "comp ignores an absent subscription", prior: Prior{Account: compRow}, decision: ended, now: now,
			state: StateComp, capacity: 7, held: 7},
		{name: "comp ignores an unpaid subscription", prior: Prior{Account: compRow}, decision: pastDue(2), now: now,
			state: StateComp, capacity: 7, held: 7,
			check: func(t *testing.T, a Account) {
				if a.SubscriptionID != "" {
					t.Errorf("unpaid Subscription mirrored onto Comp: %+v", a)
				}
			}},
		{name: "comp buys", prior: Prior{Account: compRow}, decision: paid(2, nextEnd), now: now,
			state: StatePaid, capacity: 3, held: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Next(tc.prior, tc.decision, tc.now)
			if got.State != tc.state || got.Grace != tc.grace || got.Account.Capacity != tc.capacity || got.Fallback != tc.fallback || got.HeldCapacity != tc.held {
				t.Fatalf("Next = state %s, grace %d, capacity %d, fallback %v, held %d; want %s, %d, %d, %v, %d",
					got.State, got.Grace, got.Account.Capacity, got.Fallback, got.HeldCapacity, tc.state, tc.grace, tc.capacity, tc.fallback, tc.held)
			}
			if got.State != got.Account.State() {
				t.Errorf("State %s disagrees with its columns' %s", got.State, got.Account.State())
			}
			if a := got.Account; a.GraceExpiredAtMs != 0 && (a.Capacity != 0 || a.GraceDeadlineMs == 0) {
				t.Errorf("expired grace with capacity %d, deadline %d", a.Capacity, a.GraceDeadlineMs)
			}
			if got.Account.Marker != tc.decision.Marker {
				t.Errorf("marker %+v not mirrored", got.Account.Marker)
			}
			if tc.check != nil {
				tc.check(t, got.Account)
			}
		})
	}
}

// Paying a Subscription that replaced a lapsed one buys anew: the old
// Subscription's fallback snapshot is not restored.
func TestReplacementPaymentRestoresNothing(t *testing.T) {
	const now int64 = 10_000_000_000
	lapsed := Account{SubscriptionID: "sub_1", SubscriptionStatus: "past_due", Interval: Monthly, PeriodEndMs: now,
		GracePeriodEndMs: now, GraceDeadlineMs: now - 1000, GraceExpiredAtMs: now - 500}
	replacement := &Current{SubscriptionID: "sub_2", Status: "incomplete", Interval: Monthly, Quantity: 2,
		CurrentPeriodEndMs: now + 30*24*60*60*1000, LatestInvoiceID: "in_2", LatestInvoiceStatus: "open", LatestInvoiceCreatedUnix: now / 1000}
	unpaid := Next(Prior{Account: lapsed}, Decision{Current: replacement}, now)
	paidSub := *replacement
	paidSub.Status, paidSub.LatestInvoiceStatus = "active", "paid"
	got := Next(Prior{Account: unpaid.Account}, Decision{Current: &paidSub, Paid: true, Capacity: 3}, now+1000)
	if got.Grace == GraceRestore || got.State != StatePaid || got.Account.Capacity != 3 || got.Account.RestoredAtMs != 0 {
		t.Fatalf("replacement payment = state %s, grace %d, %+v; want a plain purchase", got.State, got.Grace, got.Account)
	}
}
