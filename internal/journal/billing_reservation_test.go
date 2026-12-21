package journal

import (
	"errors"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
)

type reservationFixture struct {
	repo *BillingRepository
	one  billing.Plan
}

func newReservationFixture(t *testing.T, subscriptionID string) reservationFixture {
	t.Helper()
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	detectFirst(t, account, "1001")
	repo := account.Billing()
	one, err := billing.ParsePlan(1, "monthly")
	if err != nil {
		t.Fatal(err)
	}
	first, err := repo.StartPurchase(t.Context(), "first-purchase", one, "", "https://example.com", 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_test_buyer"); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCheckout(t.Context(), first.ID, "cs_test_first", "https://checkout.example"); err != nil {
		t.Fatal(err)
	}
	f := reservationFixture{repo: repo, one: one}
	f.reconcile(t, billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000, InvoiceCreatedUnix: 1, InvoiceID: "in_first", Stage: 2}, Current: &billing.Current{SubscriptionID: subscriptionID, Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 1000}, Paid: true, Capacity: 1, Outcomes: map[string]billing.Outcome{"cs_test_first": billing.OutcomeCompleted}}, 200)

	return f
}

func (f reservationFixture) startInvoicedIncrease(t *testing.T) BillingIncrease {
	t.Helper()
	old, err := f.repo.StartIncrease(t.Context(), "old-increase", 3, "", 1, 300)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repo.SetIncreaseInvoice(t.Context(), old.ID, "in_old_increase"); err != nil {
		t.Fatal(err)
	}
	return old
}

func (f reservationFixture) reconcile(t *testing.T, d billing.Decision, nowMs int64) {
	t.Helper()
	ticket, err := f.repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := f.repo.ApplyReconciliation(t.Context(), ticket, d, "", nowMs); err != nil || !applied {
		t.Fatalf("reconcile at %d: applied %v, %v", nowMs, applied, err)
	}
}

func (f reservationFixture) increaseStatus(t *testing.T, key string) string {
	t.Helper()
	increases, err := f.repo.Increases(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, inc := range increases {
		if inc.MutationKey == key {
			return inc.Status
		}
	}
	t.Fatalf("increase %q missing: %+v", key, increases)
	return ""
}

// An increase left pending on a Subscription that later ends must hold the
// Account's single reservation until reconciliation observes the end, and
// must then stop blocking the next Subscription's increase.
func TestBillingReservationSpansPurchasesAndIncreases(t *testing.T) {
	f := newReservationFixture(t, "sub_old")
	old := f.startInvoicedIncrease(t)
	// The renewal is unpaid, so sub_old grants nothing while Stripe still
	// holds the increase as its pending update: the intent is live.
	f.reconcile(t, billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000, InvoiceCreatedUnix: 3, InvoiceID: "in_renewal", Stage: 1}, Current: &billing.Current{SubscriptionID: "sub_old", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 1000, LatestInvoiceID: "in_renewal", LatestInvoiceStatus: "open", PendingUpdate: true}, Invoices: map[string]string{"in_old_increase": "open"}}, 2000)
	if snap, err := f.repo.Snapshot(t.Context()); err != nil || snap.Capacity != 0 {
		t.Fatalf("unpaid renewal: %+v, %v", snap, err)
	}
	if got := f.increaseStatus(t, "old-increase"); got != "pending" {
		t.Fatalf("live increase = %q, want pending", got)
	}
	if _, err := f.repo.StartPurchase(t.Context(), "second-purchase", f.one, "", "https://example.com", 2100); !errors.Is(err, ErrBillingPurchasePending) {
		t.Fatalf("Checkout beside a live increase: %v, want ErrBillingPurchasePending", err)
	}
	if replay, err := f.repo.StartIncrease(t.Context(), "old-increase", 3, "", 1, 2100); err != nil || replay.ID != old.ID || replay.Status != "pending" {
		t.Fatalf("increase replay: %+v, %v", replay, err)
	}

	// sub_old ends: its pending update can never be billed, so the intent is
	// stale and reconciliation releases the reservation.
	ended := billing.Decide(billing.Prices{Monthly: "monthly"}, billing.Observation{Subscriptions: []billing.Subscription{{
		ID: "sub_old", Status: "canceled", CurrentPeriodEndMs: 1000, LatestInvoiceCreatedUnix: 3, LatestInvoiceID: "in_renewal",
	}}})
	ended.Invoices = map[string]string{"in_old_increase": "open"}
	f.reconcile(t, ended, 2200)
	if got := f.increaseStatus(t, "old-increase"); got != "failed" {
		t.Fatalf("retired increase = %q, want failed", got)
	}
	second, err := f.repo.StartPurchase(t.Context(), "second-purchase", f.one, "", "https://example.com", 2300)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.StartIncrease(t.Context(), "blocked-increase", 3, "", 2, 2300); !errors.Is(err, ErrBillingAlreadyPaid) {
		t.Fatalf("increase without a Subscription: %v", err)
	}
	if replay, err := f.repo.StartPurchase(t.Context(), "second-purchase", f.one, "", "https://example.com", 2400); err != nil || replay.ID != second.ID {
		t.Fatalf("purchase replay: %+v, %v", replay, err)
	}
	if replay, err := f.repo.StartIncrease(t.Context(), "old-increase", 3, "", 1, 2400); err != nil || replay.ID != old.ID || replay.Status != "failed" {
		t.Fatalf("released increase replay: %+v, %v", replay, err)
	}
	if err := f.repo.SetCheckout(t.Context(), second.ID, "cs_test_second", "https://checkout.example"); err != nil {
		t.Fatal(err)
	}
	f.reconcile(t, billing.Decision{Marker: billing.Marker{PeriodEndMs: 9000, InvoiceCreatedUnix: 4, InvoiceID: "in_second", Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_new", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 9000}, Paid: true, Capacity: 1, Outcomes: map[string]billing.Outcome{"cs_test_second": billing.OutcomeCompleted}}, 3000)

	if _, err := f.repo.StartIncrease(t.Context(), "new-increase", 3, "", 3, 3000); err != nil {
		t.Fatalf("increase on the new Subscription: %v", err)
	}
	if _, err := f.repo.StartPurchase(t.Context(), "third-purchase", f.one, "", "https://example.com", 3100); !errors.Is(err, ErrBillingPurchasePending) {
		t.Fatalf("Checkout beside a pending increase: %v, want ErrBillingPurchasePending", err)
	}
}

// Reconciliation releases an increase only once its Subscription is no
// longer observed unended; Stripe may still bill one listed as a duplicate.
func TestReconciliationKeepsIncreaseOnUnendedDuplicateSubscription(t *testing.T) {
	f := newReservationFixture(t, "sub_b")
	inc := f.startInvoicedIncrease(t)
	f.reconcile(t, billing.Decision{
		Marker:  billing.Marker{PeriodEndMs: 1000, InvoiceCreatedUnix: 1, InvoiceID: "in_first", Stage: 2},
		Current: &billing.Current{SubscriptionID: "sub_a", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 1000},
		Paid:    true, Capacity: 1, Duplicates: []string{"sub_b"},
	}, 400)
	if got := f.increaseStatus(t, inc.MutationKey); got != "pending" {
		t.Fatalf("increase on duplicate Subscription = %q, want pending", got)
	}
}

func TestBillingPurchaseOverdueWithPendingIncrease(t *testing.T) {
	f := newReservationFixture(t, "sub_old")
	f.startInvoicedIncrease(t)
	// A renewal can fail after the increase has reserved the billing mutation.
	f.reconcile(t, billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000, InvoiceCreatedUnix: 2, InvoiceID: "in_failed_renewal", Stage: 1}, Current: &billing.Current{SubscriptionID: "sub_old", Status: "past_due", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 1000, LatestInvoiceID: "in_failed_renewal", LatestInvoiceStatus: "open", PendingUpdate: true}, Invoices: map[string]string{"in_old_increase": "open"}}, 400)
	if got := f.increaseStatus(t, "old-increase"); got != "pending" {
		t.Fatalf("increase during grace = %q, want pending", got)
	}
	if _, err := f.repo.StartPurchase(t.Context(), "overdue-purchase", f.one, "", "https://example.com", 500); !errors.Is(err, ErrBillingPaymentOverdue) {
		t.Fatalf("Checkout during grace beside a pending increase: %v, want ErrBillingPaymentOverdue", err)
	}
}

func TestInvoicedIncreaseRequiresEvidenceItsSubscriptionEnded(t *testing.T) {
	prices := billing.Prices{Monthly: "monthly", Annual: "annual"}
	for _, tc := range []struct {
		name, price string
		quantity    int64
	}{
		{"unknown price", "legacy", 1},
		{"invalid quantity", "monthly", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReservationFixture(t, "sub_old")
			inc := f.startInvoicedIncrease(t)
			sub := billing.Subscription{ID: inc.SubscriptionID, Status: "active", PriceID: tc.price, Quantity: tc.quantity, PendingUpdate: true, LatestInvoiceID: "in_old_increase", LatestInvoiceStatus: "open", LatestInvoiceCreatedUnix: 2}
			d := billing.Decide(prices, billing.Observation{Subscriptions: []billing.Subscription{sub, {ID: "sub_other", Status: "canceled", LatestInvoiceCreatedUnix: 3}}})
			d.Invoices = map[string]string{"in_old_increase": "open"}
			f.reconcile(t, d, 400)
			if _, err := f.repo.StartPurchase(t.Context(), "second-purchase", f.one, "", "https://example.com", 500); !errors.Is(err, ErrBillingPurchasePending) {
				t.Fatalf("Checkout beside a live increase: %v, want ErrBillingPurchasePending", err)
			}
		})
	}
}
