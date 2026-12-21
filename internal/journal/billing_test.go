package journal

import (
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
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

func TestIncreaseReactivatesRetiredSlotAndAppliesTargetOnce(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	detectFirst(t, account, "1001")
	seedCharacter(t, j, "buyer", "target")
	repo := account.Billing()
	plan, _ := billing.ParsePlan(1, "monthly")
	p, err := repo.StartPurchase(t.Context(), "initial-key", plan, "", "https://example.com", 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_test_buyer"); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCheckout(t.Context(), p.ID, "cs_test_initial", "https://checkout.example"); err != nil {
		t.Fatal(err)
	}
	ticket, err := repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	initial := billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000000, InvoiceCreatedUnix: 1, InvoiceID: "in_initial", Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, CurrentPeriodEndMs: 1000000}, Paid: true, Capacity: 1, Outcomes: map[string]billing.Outcome{"cs_test_initial": billing.OutcomeCompleted}}
	if _, err := repo.ApplyReconciliation(t.Context(), ticket, initial, "", 200); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO character_slots(slot_id,user_id,kind,created_at_ms,retired_at_ms,cooldown_ends_at_ms) VALUES('retired-1','buyer','purchased',201,250,900),('retired-2','buyer','purchased',202,250,800)`); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms,ended_at_ms) VALUES('old-target','buyer','retired-1','target',210,250)`); err != nil {
		t.Fatal(err)
	}
	inc, err := repo.StartIncrease(t.Context(), "increase-key", 3, "target", 1, 300)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetIncreaseInvoice(t.Context(), inc.ID, "in_increase"); err != nil {
		t.Fatal(err)
	}
	ticket, err = repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	increased := billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000000, InvoiceCreatedUnix: 2, InvoiceID: "in_increase", Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, Quantity: 2, CurrentPeriodEndMs: 1000000, LatestInvoiceID: "in_increase", LatestInvoiceStatus: "paid"}, Paid: true, Capacity: 3, Invoices: map[string]string{"in_increase": "paid"}}
	if _, err := repo.ApplyReconciliation(t.Context(), ticket, increased, "", 400); err != nil {
		t.Fatal(err)
	}
	listed, err := account.Characters().List(t.Context(), 401)
	if err != nil {
		t.Fatal(err)
	}
	if listed.SlotCapacity != 3 || listed.SlotsAssigned != 2 {
		t.Fatalf("reactivated capacity: %+v", listed)
	}
	var targetSlot string
	for _, slot := range listed.Slots {
		if slot.CharacterID == "target" {
			targetSlot = slot.SlotID
		}
	}
	if targetSlot != "retired-1" {
		t.Fatalf("target slot = %q, want retired-1", targetSlot)
	}
	var cooldown int64
	if err := j.db.QueryRow(`SELECT cooldown_ends_at_ms FROM character_slots WHERE slot_id='retired-1'`).Scan(&cooldown); err != nil || cooldown != 900 {
		t.Fatalf("cooldown = %d, %v", cooldown, err)
	}
	ticket, err = repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ApplyReconciliation(t.Context(), ticket, increased, "", 401); err != nil {
		t.Fatal(err)
	}
	listed, err = account.Characters().List(t.Context(), 402)
	if err != nil || listed.SlotsAssigned != 2 {
		t.Fatalf("duplicate grant: %+v, %v", listed, err)
	}
	seedCharacter(t, j, "buyer", "other")
	seedCharacter(t, j, "buyer", "next-target")
	if _, err := j.db.Exec(`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms) VALUES('active-other','buyer','retired-2','other',410)`); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO character_slots(slot_id,user_id,kind,created_at_ms,retired_at_ms,cooldown_ends_at_ms) VALUES('retired-3','buyer','purchased',203,250,450)`); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms,ended_at_ms) VALUES('old-other','buyer','retired-3','other',220,250)`); err != nil {
		t.Fatal(err)
	}
	next, err := repo.StartIncrease(t.Context(), "next-increase", 5, "next-target", 1, 500)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetIncreaseInvoice(t.Context(), next.ID, "in_next"); err != nil {
		t.Fatal(err)
	}
	ticket, err = repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	nextDecision := billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000000, InvoiceCreatedUnix: 3, InvoiceID: "in_next", Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, Quantity: 3, CurrentPeriodEndMs: 1000000}, Paid: true, Capacity: 5, Invoices: map[string]string{"in_next": "paid"}}
	if _, err := repo.ApplyReconciliation(t.Context(), ticket, nextDecision, "", 500); err != nil {
		t.Fatal(err)
	}
	listed, err = account.Characters().List(t.Context(), 501)
	if err != nil {
		t.Fatal(err)
	}
	var assigned bool
	for _, slot := range listed.Slots {
		if slot.SlotID == "retired-3" && slot.CharacterID == "next-target" && slot.CooldownEndsAtMs != nil && *slot.CooldownEndsAtMs == 500+ReassignmentCooldownMs {
			assigned = true
		}
	}
	if !assigned {
		t.Fatalf("expired cooldown slot not reassigned: %+v", listed.Slots)
	}
	seedCharacter(t, j, "buyer", "late-target")
	late, err := repo.StartIncrease(t.Context(), "late-target-increase", 7, "late-target", 1, 600)
	if err != nil {
		t.Fatal(err)
	}
	var openSlot string
	if err := j.db.QueryRow(`SELECT s.slot_id FROM character_slots s WHERE s.user_id='buyer' AND s.kind='purchased' AND s.retired_at_ms IS NULL AND NOT EXISTS(SELECT 1 FROM character_assignments a WHERE a.slot_id=s.slot_id AND a.ended_at_ms IS NULL) LIMIT 1`).Scan(&openSlot); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms) VALUES('late-choice','buyer',?,'late-target',610)`, openSlot); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetIncreaseInvoice(t.Context(), late.ID, "in_late"); err != nil {
		t.Fatal(err)
	}
	ticket, err = repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	lateDecision := billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000000, InvoiceCreatedUnix: 4, InvoiceID: "in_late", Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, Quantity: 4, CurrentPeriodEndMs: 1000000}, Paid: true, Capacity: 7, Invoices: map[string]string{"in_late": "paid"}}
	if _, err := repo.ApplyReconciliation(t.Context(), ticket, lateDecision, "", 620); err != nil {
		t.Fatal(err)
	}
	listed, err = account.Characters().List(t.Context(), 621)
	if err != nil {
		t.Fatal(err)
	}
	var lateAssignments int
	for _, slot := range listed.Slots {
		if slot.CharacterID == "late-target" {
			lateAssignments++
		}
	}
	if listed.SlotCapacity != 7 || lateAssignments != 1 {
		t.Fatalf("late target changed grant: %+v", listed)
	}
}

func TestSnapshotReadBeforeIncreaseCannotExpireIt(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	detectFirst(t, account, "1001")
	repo := account.Billing()
	plan, _ := billing.ParsePlan(1, "monthly")
	p, err := repo.StartPurchase(t.Context(), "initial-key", plan, "", "https://example.com", 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_test_buyer"); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCheckout(t.Context(), p.ID, "cs_test_initial", "https://checkout.example"); err != nil {
		t.Fatal(err)
	}
	ticket, err := repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	initial := billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000000, InvoiceCreatedUnix: 1, InvoiceID: "in_initial", Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 1000000}, Paid: true, Capacity: 1, Outcomes: map[string]billing.Outcome{"cs_test_initial": billing.OutcomeCompleted}}
	if _, err := repo.ApplyReconciliation(t.Context(), ticket, initial, "", 200); err != nil {
		t.Fatal(err)
	}
	inc, err := repo.StartIncrease(t.Context(), "increase-key", 3, "", 1, 300)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetIncreaseInvoice(t.Context(), inc.ID, "in_increase"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ApplyReconciliation(t.Context(), stale, initial, "", 310); err != nil {
		t.Fatal(err)
	}
	increases, err := repo.Increases(t.Context())
	if err != nil || len(increases) != 1 || increases[0].Status != "pending" {
		t.Fatalf("increase after stale snapshot: %+v %v", increases, err)
	}
}

func TestReductionEndsAssignmentsBeforeRetiringTheirSlots(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	repo := account.Billing()
	paid := func(capacity int) billing.Decision {
		return billing.Decision{Marker: billing.Marker{PeriodEndMs: 1000000, InvoiceCreatedUnix: int64(10 - capacity), Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, CurrentPeriodEndMs: 1000000}, Paid: true, Capacity: capacity}
	}
	plan, _ := billing.ParsePlan(3, "monthly")
	if _, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "", "https://example.com", 100); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_test_buyer"); err != nil {
		t.Fatal(err)
	}
	for i, capacity := range []int{3, 1} {
		if capacity == 1 {
			rows, err := j.db.Query(`SELECT slot_id FROM character_slots WHERE user_id='buyer' AND kind='purchased' AND retired_at_ms IS NULL`)
			if err != nil {
				t.Fatal(err)
			}
			var slots []string
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				slots = append(slots, id)
			}
			rows.Close()
			for n, slot := range slots {
				character := string(rune('a' + n))
				seedCharacter(t, j, "buyer", character)
				if _, err := j.db.Exec(`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms) VALUES(?,'buyer',?,?,300)`, character, slot, character); err != nil {
					t.Fatal(err)
				}
			}
		}
		ticket, err := repo.BeginReconciliation(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if applied, err := repo.ApplyReconciliation(t.Context(), ticket, paid(capacity), "", int64(200+200*i)); err != nil || !applied {
			t.Fatalf("capacity %d: %v, applied %v", capacity, err, applied)
		}
	}
	var retired, open, openOnRetired int
	if err := j.db.QueryRow(`SELECT
			(SELECT count(*) FROM character_slots WHERE user_id='buyer' AND retired_at_ms IS NOT NULL),
			(SELECT count(*) FROM character_assignments WHERE user_id='buyer' AND ended_at_ms IS NULL),
			(SELECT count(*) FROM character_assignments a JOIN character_slots s ON s.user_id=a.user_id AND s.slot_id=a.slot_id
				WHERE a.user_id='buyer' AND a.ended_at_ms IS NULL AND s.retired_at_ms IS NOT NULL)`).Scan(&retired, &open, &openOnRetired); err != nil {
		t.Fatal(err)
	}
	if retired != 2 || open != 1 || openOnRetired != 0 {
		t.Fatalf("retired %d, open %d, open on retired %d; want 2, 1, 0", retired, open, openOnRetired)
	}
}
