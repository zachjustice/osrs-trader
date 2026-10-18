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
	if _, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "", "https://example.com", 100); err != nil {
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
	paid := billing.Decision{Marker: billing.Marker{PeriodEndMs: 300, Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_test_paid", Status: "active", Interval: billing.Monthly, Quantity: 2}, Paid: true, Capacity: 3, Outcomes: map[string]billing.Outcome{}}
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

func TestLaterStartedOlderStripeSnapshotCannotUndoPayment(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	repo := account.Billing()
	plan, _ := billing.ParsePlan(1, "monthly")
	if _, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "", "https://example.com", 100); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_test_buyer"); err != nil {
		t.Fatal(err)
	}
	paidRead, err := repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paid := billing.Decision{Marker: billing.Marker{PeriodEndMs: 500, InvoiceCreatedUnix: 300, InvoiceID: "in_new", Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly}, Paid: true, Capacity: 1}
	if applied, err := repo.ApplyReconciliation(t.Context(), paidRead, paid, "", 400); err != nil || !applied {
		t.Fatalf("paid: %v, %v", applied, err)
	}
	staleRead, err := repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	older := billing.Decision{Marker: billing.Marker{PeriodEndMs: 400, InvoiceCreatedUnix: 200, InvoiceID: "in_old", Stage: 1}}
	if applied, err := repo.ApplyReconciliation(t.Context(), staleRead, older, "", 401); err != nil || applied {
		t.Fatalf("older snapshot applied: %v, %v", applied, err)
	}
	// Even invoice IDs that sort later do not make an unpaid snapshot newer.
	samePeriod := billing.Decision{Marker: billing.Marker{PeriodEndMs: 500, InvoiceCreatedUnix: 300, InvoiceID: "in_zzz", Stage: 1}}
	if applied, err := repo.ApplyReconciliation(t.Context(), staleRead, samePeriod, "", 402); err != nil || applied {
		t.Fatalf("unpaid snapshot with a later-sorting invoice ID applied: %v, %v", applied, err)
	}
	got, err := repo.Snapshot(t.Context())
	if err != nil || got.Capacity != 1 || got.SubscriptionID != "sub_paid" {
		t.Fatalf("paid mirror changed: %+v, %v", got, err)
	}
}

func TestPaidInitialAssignmentPrioritizesTargetWithoutCooldown(t *testing.T) {
	for _, capacity := range []int{1, 3} {
		t.Run(string(rune('0'+capacity)), func(t *testing.T) {
			j := newTestJournal(t)
			account := newTestAccount(t, j, "buyer")
			free := detectFirst(t, account, "1001").CharacterID
			seedCharacter(t, j, "buyer", "target")
			plan, _ := billing.ParsePlan(capacity, "monthly")
			repo := account.Billing()
			p, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "target", "https://example.com", 100)
			if err != nil {
				t.Fatal(err)
			}
			if err := repo.SetCustomer(t.Context(), "cus_test_buyer"); err != nil {
				t.Fatal(err)
			}
			if err := repo.SetCheckout(t.Context(), p.ID, "cs_test_one", "https://checkout.example"); err != nil {
				t.Fatal(err)
			}
			ticket, err := repo.BeginReconciliation(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			decision := billing.Decision{Marker: billing.Marker{PeriodEndMs: 300, Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly}, Paid: true, Capacity: capacity, Outcomes: map[string]billing.Outcome{"cs_test_one": billing.OutcomeCompleted}}
			if _, err := repo.ApplyReconciliation(t.Context(), ticket, decision, "", 200); err != nil {
				t.Fatal(err)
			}
			list, err := account.Characters().List(t.Context(), 201)
			if err != nil {
				t.Fatal(err)
			}
			wantAssigned := 1
			if capacity > 1 {
				wantAssigned = 2
			}
			targetAssigned := false
			for _, slot := range list.Slots {
				if slot.CharacterID == "target" {
					targetAssigned = true
				}
			}
			if list.SlotCapacity != capacity || list.SlotsAssigned != wantAssigned || !targetAssigned {
				t.Fatalf("initial assignments: %+v", list)
			}
			for _, slot := range list.Slots {
				if slot.CooldownEndsAtMs != nil {
					t.Fatalf("initial assignment started cooldown: %+v", slot)
				}
			}
			for _, character := range list.Characters {
				if character.CharacterID == free && ((capacity == 1 && character.Access == AccessActive) || (capacity > 1 && character.Access != AccessActive)) {
					t.Fatalf("free holder: %+v", character)
				}
			}
		})
	}
}

func TestReleaseUnassignedPurchaseTargetSupersedesInitialAssignment(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	free := detectFirst(t, account, "1001").CharacterID
	seedCharacter(t, j, "buyer", "target")
	plan, _ := billing.ParsePlan(1, "monthly")
	repo := account.Billing()
	p, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "target", "https://example.com", 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := account.Characters().Release(t.Context(), "target", 150); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_test_buyer"); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCheckout(t.Context(), p.ID, "cs_test_one", "https://checkout.example"); err != nil {
		t.Fatal(err)
	}
	ticket, err := repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	decision := billing.Decision{Marker: billing.Marker{PeriodEndMs: 300, Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly}, Paid: true, Capacity: 1, Outcomes: map[string]billing.Outcome{"cs_test_one": billing.OutcomeCompleted}}
	if _, err := repo.ApplyReconciliation(t.Context(), ticket, decision, "", 200); err != nil {
		t.Fatal(err)
	}
	list, err := account.Characters().List(t.Context(), 201)
	if err != nil || list.SlotsAssigned != 1 || list.Slots[0].CharacterID != free {
		t.Fatalf("released target assigned: %+v, %v", list, err)
	}
}
