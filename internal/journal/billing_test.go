package journal

import (
	"testing"

	"github.com/zachjustice/osrs-trader/internal/billing"
)

func TestConcurrentBillingReconciliationCannotUndoNewerPaidDecision(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	repo := account.Billing()
	plan, err := billing.ParsePlan(3, "monthly")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "", 100); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_test_buyer"); err != nil {
		t.Fatal(err)
	}
	older, err := repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	newer, err := repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paid := billing.Decision{Current: &billing.Current{SubscriptionID: "sub_test_paid", Status: "active", Interval: billing.Monthly, Quantity: 2}, Paid: true, Capacity: 3, Outcomes: map[string]billing.Outcome{}}
	if applied, err := repo.ApplyReconciliation(t.Context(), newer, paid, "evt_paid", 200); err != nil || !applied {
		t.Fatalf("newer paid decision: %v, applied %v", err, applied)
	}
	unpaid := billing.Decision{Capacity: 0, Outcomes: map[string]billing.Outcome{}}
	if applied, err := repo.ApplyReconciliation(t.Context(), older, unpaid, "evt_old", 201); err != nil || applied {
		t.Fatalf("stale decision: %v, applied %v", err, applied)
	}
	snapshot, err := repo.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Capacity != 3 || snapshot.SubscriptionID != "sub_test_paid" {
		t.Fatalf("newer paid state lost: %+v", snapshot)
	}
	var events int
	if err := j.db.QueryRow(`SELECT count(*) FROM billing_events`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("committed event effects = %d, want 1", events)
	}
}
