package journal

import (
	"errors"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/billing"
)

// An increase left pending on a Subscription that later ends must hold the
// Account's single reservation until reconciliation observes the end, and
// must then stop blocking the next Subscription's increase.
func TestBillingReservationSpansPurchasesAndIncreases(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	detectFirst(t, account, "1001")
	repo := account.Billing()
	reconcile := func(d billing.Decision, nowMs int64) {
		t.Helper()
		ticket, err := repo.BeginReconciliation(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if applied, err := repo.ApplyReconciliation(t.Context(), ticket, d, "", nowMs); err != nil || !applied {
			t.Fatalf("reconcile at %d: applied %v, %v", nowMs, applied, err)
		}
	}
	increaseStatus := func(key string) string {
		t.Helper()
		increases, err := repo.Increases(t.Context())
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
	one, _ := billing.ParsePlan(1, "monthly")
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
	reconcile(billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000, InvoiceCreatedUnix: 1, InvoiceID: "in_first", Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_old", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 1000}, Paid: true, Capacity: 1, Outcomes: map[string]billing.Outcome{"cs_test_first": billing.OutcomeCompleted}}, 200)

	old, err := repo.StartIncrease(t.Context(), "old-increase", 3, "", 1, 300)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetIncreaseInvoice(t.Context(), old.ID, "in_old_increase"); err != nil {
		t.Fatal(err)
	}
	// The renewal is unpaid, so sub_old grants nothing while Stripe still
	// holds the increase as its pending update: the intent is live.
	reconcile(billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000, InvoiceCreatedUnix: 3, InvoiceID: "in_renewal", Stage: 1}, Current: &billing.Current{SubscriptionID: "sub_old", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 1000, LatestInvoiceID: "in_renewal", LatestInvoiceStatus: "open", PendingUpdate: true}, Invoices: map[string]string{"in_old_increase": "open"}}, 2000)
	if snap, err := repo.Snapshot(t.Context()); err != nil || snap.Capacity != 0 {
		t.Fatalf("unpaid renewal: %+v, %v", snap, err)
	}
	if got := increaseStatus("old-increase"); got != "pending" {
		t.Fatalf("live increase = %q, want pending", got)
	}
	if _, err := repo.StartPurchase(t.Context(), "second-purchase", one, "", "https://example.com", 2100); !errors.Is(err, ErrBillingPurchasePending) {
		t.Fatalf("Checkout beside a live increase: %v, want ErrBillingPurchasePending", err)
	}
	if replay, err := repo.StartIncrease(t.Context(), "old-increase", 3, "", 1, 2100); err != nil || replay.ID != old.ID || replay.Status != "pending" {
		t.Fatalf("increase replay: %+v, %v", replay, err)
	}

	// sub_old ends: its pending update can never be billed, so the intent is
	// stale and reconciliation releases the reservation.
	reconcile(billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000, InvoiceCreatedUnix: 3, InvoiceID: "in_renewal", Stage: 3}, Invoices: map[string]string{"in_old_increase": "open"}}, 2200)
	if got := increaseStatus("old-increase"); got != "failed" {
		t.Fatalf("retired increase = %q, want failed", got)
	}
	second, err := repo.StartPurchase(t.Context(), "second-purchase", one, "", "https://example.com", 2300)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.StartIncrease(t.Context(), "blocked-increase", 3, "", 2, 2300); !errors.Is(err, ErrBillingAlreadyPaid) {
		t.Fatalf("increase without a Subscription: %v", err)
	}
	if replay, err := repo.StartPurchase(t.Context(), "second-purchase", one, "", "https://example.com", 2400); err != nil || replay.ID != second.ID {
		t.Fatalf("purchase replay: %+v, %v", replay, err)
	}
	if replay, err := repo.StartIncrease(t.Context(), "old-increase", 3, "", 1, 2400); err != nil || replay.ID != old.ID || replay.Status != "failed" {
		t.Fatalf("released increase replay: %+v, %v", replay, err)
	}
	if err := repo.SetCheckout(t.Context(), second.ID, "cs_test_second", "https://checkout.example"); err != nil {
		t.Fatal(err)
	}
	reconcile(billing.Decision{Marker: billing.Marker{PeriodEndMs: 9000, InvoiceCreatedUnix: 4, InvoiceID: "in_second", Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_new", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 9000}, Paid: true, Capacity: 1, Outcomes: map[string]billing.Outcome{"cs_test_second": billing.OutcomeCompleted}}, 3000)

	if _, err := repo.StartIncrease(t.Context(), "new-increase", 3, "", 3, 3000); err != nil {
		t.Fatalf("increase on the new Subscription: %v", err)
	}
	if _, err := repo.StartPurchase(t.Context(), "third-purchase", one, "", "https://example.com", 3100); !errors.Is(err, ErrBillingPurchasePending) {
		t.Fatalf("Checkout beside a pending increase: %v, want ErrBillingPurchasePending", err)
	}
}

// Reconciliation releases an increase only once its Subscription is no
// longer observed unended; Stripe may still bill one listed as a duplicate.
func TestReconciliationKeepsIncreaseOnUnendedDuplicateSubscription(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	repo := account.Billing()
	one, _ := billing.ParsePlan(1, "monthly")
	p, err := repo.StartPurchase(t.Context(), "first-purchase", one, "", "https://example.com", 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_test_buyer"); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCheckout(t.Context(), p.ID, "cs_test_first", "https://checkout.example"); err != nil {
		t.Fatal(err)
	}
	ticket, _ := repo.BeginReconciliation(t.Context())
	if _, err := repo.ApplyReconciliation(t.Context(), ticket, billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000000, InvoiceCreatedUnix: 1, InvoiceID: "in_first", Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_b", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 1000000}, Paid: true, Capacity: 1, Outcomes: map[string]billing.Outcome{"cs_test_first": billing.OutcomeCompleted}}, "", 200); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.StartIncrease(t.Context(), "increase-key", 3, "", 1, 300); err != nil {
		t.Fatal(err)
	}
	ticket, _ = repo.BeginReconciliation(t.Context())
	if _, err := repo.ApplyReconciliation(t.Context(), ticket, billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000000, InvoiceCreatedUnix: 1, InvoiceID: "in_first", Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_a", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 1000000}, Paid: true, Capacity: 1, Duplicates: []string{"sub_b"}}, "", 400); err != nil {
		t.Fatal(err)
	}
	increases, err := repo.Increases(t.Context())
	if err != nil || len(increases) != 1 || increases[0].Status != "pending" {
		t.Fatalf("increase on duplicate Subscription: %+v, %v", increases, err)
	}
}

func TestBillingPurchaseOverdueWithPendingIncrease(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	detectFirst(t, account, "1001")
	repo := account.Billing()
	reconcile := func(d billing.Decision, nowMs int64) {
		t.Helper()
		ticket, err := repo.BeginReconciliation(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if applied, err := repo.ApplyReconciliation(t.Context(), ticket, d, "", nowMs); err != nil || !applied {
			t.Fatalf("reconcile at %d: applied %v, %v", nowMs, applied, err)
		}
	}
	increaseStatus := func(key string) string {
		t.Helper()
		increases, err := repo.Increases(t.Context())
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
	one, _ := billing.ParsePlan(1, "monthly")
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
	reconcile(billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000, InvoiceCreatedUnix: 1, InvoiceID: "in_first", Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_old", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 1000}, Paid: true, Capacity: 1, Outcomes: map[string]billing.Outcome{"cs_test_first": billing.OutcomeCompleted}}, 200)

	old, err := repo.StartIncrease(t.Context(), "old-increase", 3, "", 1, 300)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetIncreaseInvoice(t.Context(), old.ID, "in_old_increase"); err != nil {
		t.Fatal(err)
	}
	// A renewal can fail after the increase has reserved the billing mutation.
	reconcile(billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000, InvoiceCreatedUnix: 2, InvoiceID: "in_failed_renewal", Stage: 1}, Current: &billing.Current{SubscriptionID: "sub_old", Status: "past_due", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 1000, LatestInvoiceID: "in_failed_renewal", LatestInvoiceStatus: "open", PendingUpdate: true}, Invoices: map[string]string{"in_old_increase": "open"}}, 400)
	if got := increaseStatus("old-increase"); got != "pending" {
		t.Fatalf("increase during grace = %q, want pending", got)
	}
	if _, err := repo.StartPurchase(t.Context(), "overdue-purchase", one, "", "https://example.com", 500); !errors.Is(err, ErrBillingPaymentOverdue) {
		t.Fatalf("Checkout during grace beside a pending increase: %v, want ErrBillingPaymentOverdue", err)
	}
}
