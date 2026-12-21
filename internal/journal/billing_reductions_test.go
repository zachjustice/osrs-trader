package journal

import (
	"errors"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
)

func TestExpiredGraceRestorationRecordsPaidReductionSelection(t *testing.T) {
	_, account, _, selected, _ := paidReductionFixture(t, 3)
	repo := account.Billing()
	if _, err := repo.SetReduction(t.Context(), "reduce-on-renewal", 0, 1, []string{selected}, 210); err != nil {
		t.Fatal(err)
	}
	apply := func(d billing.Decision, nowMs int64) {
		t.Helper()
		ticket, err := repo.BeginReconciliation(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if applied, err := repo.ApplyReconciliation(t.Context(), ticket, d, "", nowMs); err != nil || !applied {
			t.Fatalf("reconciliation: applied %v, err %v", applied, err)
		}
	}
	current := func(status string, quantity int64) *billing.Current {
		return &billing.Current{SubscriptionID: "sub_paid", Status: status, Interval: billing.Monthly, Quantity: quantity,
			CurrentPeriodEndMs: 400, LatestInvoiceID: "in_renewal", LatestInvoiceCreatedUnix: 1000}
	}
	apply(billing.Decision{Marker: billing.Marker{PeriodEndMs: 400, InvoiceCreatedUnix: 1000, InvoiceID: "in_renewal", Stage: 1},
		Current: current("past_due", 2)}, 310)
	deadline := int64(1000*1000) + access.RenewalGraceMs
	if expired, err := repo.ExpireGrace(t.Context(), deadline); err != nil || !expired {
		t.Fatalf("expire grace: %v, %v", expired, err)
	}
	apply(billing.Decision{Marker: billing.Marker{PeriodEndMs: 400, InvoiceCreatedUnix: 1000, InvoiceID: "in_renewal", Stage: 2},
		Current: current("active", 1), Paid: true, Capacity: 1}, deadline+1)
	listed, err := account.Characters().List(t.Context(), deadline+2)
	if err != nil || listed.SlotCapacity != 1 || listed.SlotsAssigned != 1 || listed.Slots[0].CharacterID != selected {
		t.Fatalf("reduced restoration: %+v, %v", listed, err)
	}
	restored, err := repo.Restored(t.Context())
	if err != nil || restored == nil || len(restored.CharacterIDs) != 1 || restored.CharacterIDs[0] != selected {
		t.Fatalf("restored selection: %+v, %v", restored, err)
	}
}

func paidReductionFixture(t *testing.T, capacity int) (*Journal, *UserJournal, string, string, []string) {
	t.Helper()
	j := newTestJournal(t)
	u := newTestAccount(t, j, "buyer")
	a := detectFirst(t, u, "1001").CharacterID
	seedCharacter(t, j, "buyer", "second")
	plan, _ := billing.ParsePlan(capacity, "monthly")
	p, err := u.Billing().StartPurchase(t.Context(), "purchase-key", plan, a, "https://example.com", 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := u.Billing().SetCustomer(t.Context(), "cus_buyer"); err != nil {
		t.Fatal(err)
	}
	if err := u.Billing().SetCheckout(t.Context(), p.ID, "cs_one", "https://checkout.example"); err != nil {
		t.Fatal(err)
	}
	ticket, err := u.Billing().BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paid := billing.Decision{Marker: billing.Marker{PeriodEndMs: 300, Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, Quantity: int64((capacity + 1) / 2), CurrentPeriodEndMs: 300}, Paid: true, Capacity: capacity, Outcomes: map[string]billing.Outcome{"cs_one": billing.OutcomeCompleted}}
	if _, err := u.Billing().ApplyReconciliation(t.Context(), ticket, paid, "", 200); err != nil {
		t.Fatal(err)
	}
	listed, err := u.Characters().List(t.Context(), 204)
	if err != nil || len(listed.Slots) != capacity {
		t.Fatalf("paid slots: %+v %v", listed, err)
	}
	slots := make([]string, 0, capacity)
	for _, slot := range listed.Slots {
		slots = append(slots, slot.SlotID)
	}
	return j, u, a, "second", slots
}

func applyPaidReduction(t *testing.T, u *UserJournal, capacity int, nowMs int64) {
	t.Helper()
	ticket, err := u.Billing().BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d := billing.Decision{Marker: billing.Marker{PeriodEndMs: 400, Stage: 2, InvoiceCreatedUnix: 301, InvoiceID: "in_next"}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, Quantity: int64((capacity + 1) / 2), CurrentPeriodEndMs: 400}, Paid: true, Capacity: capacity}
	if _, err := u.Billing().ApplyReconciliation(t.Context(), ticket, d, "", nowMs); err != nil {
		t.Fatal(err)
	}
}

func TestReductionReservesOnlyOneVacantHistorySlotPerSelectedCharacter(t *testing.T) {
	j, u, a, b, slots := paidReductionFixture(t, 5)
	if _, err := j.db.Exec(`UPDATE character_assignments SET ended_at_ms=205 WHERE user_id=? AND ended_at_ms IS NULL`, u.UserID()); err != nil {
		t.Fatal(err)
	}
	for i, slot := range slots[1:] {
		if _, err := j.db.Exec(`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms,ended_at_ms) VALUES(?,?,?,?,206,207)`, "history-"+slot, u.UserID(), slot, a); err != nil {
			t.Fatalf("history %d: %v", i, err)
		}
	}
	if _, err := u.Billing().SetReduction(t.Context(), "reserve-one", 0, 2, []string{a, b}, 210); err != nil {
		t.Fatal(err)
	}
	applyPaidReduction(t, u, 3, 311)
	listed, err := u.Characters().List(t.Context(), 312)
	if err != nil || listed.SlotCapacity != 3 || listed.SlotsAssigned != 2 {
		t.Fatalf("paid reduction: %+v %v", listed, err)
	}
	seen := map[string]bool{}
	for _, slot := range listed.Slots {
		seen[slot.CharacterID] = true
	}
	if !seen[a] || !seen[b] {
		t.Fatalf("selected Characters did not both retain access: %+v", listed.Slots)
	}
}

func TestReductionSelectionOverridesCooldownBasedOnPriorPaidCapacity(t *testing.T) {
	for _, tc := range []struct {
		name   string
		lapsed bool
		want   int64
	}{
		{name: "paid at boundary", want: 311 + ReassignmentCooldownMs},
		{name: "free before payment", lapsed: true, want: 900},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j, u, a, b, slots := paidReductionFixture(t, 3)
			if _, err := j.db.Exec(`UPDATE character_assignments SET ended_at_ms=205 WHERE user_id=? AND ended_at_ms IS NULL`, u.UserID()); err != nil {
				t.Fatal(err)
			}
			if _, err := j.db.Exec(`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms,ended_at_ms) VALUES('vacant-history',?,?,?,206,207)`, u.UserID(), slots[1], a); err != nil {
				t.Fatal(err)
			}
			if _, err := j.db.Exec(`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms) VALUES('current-holder',?,?,?,208)`, u.UserID(), slots[0], a); err != nil {
				t.Fatal(err)
			}
			if _, err := j.db.Exec(`UPDATE character_slots SET cooldown_ends_at_ms=900 WHERE user_id=? AND slot_id IN (?,?)`, u.UserID(), slots[0], slots[1]); err != nil {
				t.Fatal(err)
			}
			if _, err := u.Billing().SetReduction(t.Context(), "choose-inactive", 0, 1, []string{b}, 210); err != nil {
				t.Fatal(err)
			}
			if tc.lapsed {
				ticket, err := u.Billing().BeginReconciliation(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				unpaid := billing.Decision{Marker: billing.Marker{PeriodEndMs: 400, Stage: 1, InvoiceCreatedUnix: 301, InvoiceID: "in_next"}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 400}, Paid: false, Capacity: 0}
				if _, err := u.Billing().ApplyReconciliation(t.Context(), ticket, unpaid, "", 310); err != nil {
					t.Fatal(err)
				}
			}
			applyPaidReduction(t, u, 1, 311)
			listed, err := u.Characters().List(t.Context(), 312)
			if err != nil || len(listed.Slots) != 1 {
				t.Fatalf("boundary slots: %+v %v", listed, err)
			}
			clock := int64(0)
			if listed.Slots[0].CooldownEndsAtMs != nil {
				clock = *listed.Slots[0].CooldownEndsAtMs
			}
			if listed.SlotCapacity != 1 || listed.SlotsAssigned != 1 || listed.Slots[0].CharacterID != b || clock != tc.want {
				t.Fatalf("boundary assignment and clock: slot=%+v clock=%d want=%d", listed.Slots[0], clock, tc.want)
			}
		})
	}
}

func TestScheduledReductionKeepsChosenCharactersAtPaidBoundary(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "buyer")
	kept := detectFirst(t, u, "1001").CharacterID
	seedCharacter(t, j, "buyer", "drop")
	plan, _ := billing.ParsePlan(3, "monthly")
	p, err := u.Billing().StartPurchase(t.Context(), "purchase-key", plan, kept, "https://example.com", 100)
	if err != nil {
		t.Fatal(err)
	}
	if err = u.Billing().SetCustomer(t.Context(), "cus_buyer"); err != nil {
		t.Fatal(err)
	}
	if err = u.Billing().SetCheckout(t.Context(), p.ID, "cs_one", "https://checkout.example"); err != nil {
		t.Fatal(err)
	}
	ticket, _ := u.Billing().BeginReconciliation(t.Context())
	paid := billing.Decision{Marker: billing.Marker{PeriodEndMs: 300, Stage: 2}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, Quantity: 2, CurrentPeriodEndMs: 300}, Paid: true, Capacity: 3, Outcomes: map[string]billing.Outcome{"cs_one": billing.OutcomeCompleted}}
	if _, err = u.Billing().ApplyReconciliation(t.Context(), ticket, paid, "", 200); err != nil {
		t.Fatal(err)
	}
	before, err := u.Characters().List(t.Context(), 204)
	if err != nil || len(before.Slots) != 3 {
		t.Fatalf("initial slots: %+v %v", before, err)
	}
	first, last := before.Slots[0].SlotID, before.Slots[2].SlotID
	if _, err = j.db.Exec(`UPDATE character_assignments SET ended_at_ms=205 WHERE user_id=? AND ended_at_ms IS NULL`, u.UserID()); err != nil {
		t.Fatal(err)
	}
	if _, err = j.db.Exec(`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms) VALUES('drop-new',?,?,?,206),('kept-new',?,?,?,206)`, u.UserID(), first, "drop", u.UserID(), last, kept); err != nil {
		t.Fatal(err)
	}
	if _, err = j.db.Exec(`UPDATE character_slots SET cooldown_ends_at_ms=900 WHERE user_id=? AND slot_id IN (?,?)`, u.UserID(), first, last); err != nil {
		t.Fatal(err)
	}
	if _, err = u.Billing().SetReduction(t.Context(), "reduce-one", 0, 1, []string{kept}, 210); err != nil {
		t.Fatal(err)
	}
	if _, err = u.Billing().SetReduction(t.Context(), "reduce-one", 0, 1, []string{"drop"}, 210); !errors.Is(err, ErrBillingMutationConflict) {
		t.Fatalf("changed key: %v", err)
	}
	ticket, _ = u.Billing().BeginReconciliation(t.Context())
	unpaid := billing.Decision{Marker: billing.Marker{PeriodEndMs: 400, Stage: 1, InvoiceCreatedUnix: 301, InvoiceID: "in_next"}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 400}, Paid: false, Capacity: 0}
	if _, err := u.Billing().ApplyReconciliation(t.Context(), ticket, unpaid, "", 310); err != nil {
		t.Fatal(err)
	}
	pending, err := u.Billing().Future(t.Context())
	if err != nil || pending.Quantity != 1 || len(pending.KeptCharacterIDs) != 1 || pending.KeptCharacterIDs[0] != kept {
		t.Fatalf("unpaid transition lost future: %+v %v", pending, err)
	}
	ticket, _ = u.Billing().BeginReconciliation(t.Context())
	next := billing.Decision{Marker: billing.Marker{PeriodEndMs: 400, Stage: 2, InvoiceCreatedUnix: 301, InvoiceID: "in_next"}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: 400}, Paid: true, Capacity: 1}
	if _, err = u.Billing().ApplyReconciliation(t.Context(), ticket, next, "", 311); err != nil {
		t.Fatal(err)
	}
	listed, err := u.Characters().List(t.Context(), 312)
	if err != nil {
		t.Fatal(err)
	}
	if listed.SlotCapacity != 1 || listed.SlotsAssigned != 1 || listed.Slots[0].CharacterID != kept || listed.Slots[0].SlotID != last {
		t.Fatalf("after reduction: %+v", listed)
	}
	ticket, _ = u.Billing().BeginReconciliation(t.Context())
	if applied, err := u.Billing().ApplyReconciliation(t.Context(), ticket, next, "", 313); err != nil || !applied {
		t.Fatalf("duplicate observation: %v %v", applied, err)
	}
	repeated, err := u.Characters().List(t.Context(), 314)
	if err != nil || repeated.SlotsAssigned != 1 || repeated.Slots[0].SlotID != last {
		t.Fatalf("duplicate moved kept slot: %+v %v", repeated, err)
	}
	var retired, cooldown int64
	if err := j.db.QueryRow(`SELECT retired_at_ms,cooldown_ends_at_ms FROM character_slots WHERE slot_id=?`, first).Scan(&retired, &cooldown); err != nil || retired != 310 || cooldown != 900 {
		t.Fatalf("retired clock: %d %d %v", retired, cooldown, err)
	}
	ticket, _ = u.Billing().BeginReconciliation(t.Context())
	grown := billing.Decision{Marker: billing.Marker{PeriodEndMs: 400, Stage: 2, InvoiceCreatedUnix: 302, InvoiceID: "in_growth"}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: billing.Monthly, Quantity: 2, CurrentPeriodEndMs: 400}, Paid: true, Capacity: 3}
	if _, err := u.Billing().ApplyReconciliation(t.Context(), ticket, grown, "", 320); err != nil {
		t.Fatal(err)
	}
	restored, err := u.Characters().List(t.Context(), 321)
	if err != nil || restored.SlotCapacity != 3 || len(restored.Slots) != 3 {
		t.Fatalf("restored: %+v %v", restored, err)
	}
	found := false
	for _, slot := range restored.Slots {
		if slot.SlotID == first {
			found = true
			if slot.LastCharacterID != "drop" || slot.CooldownEndsAtMs == nil || *slot.CooldownEndsAtMs != 900 {
				t.Fatalf("restored clock/holder: %+v", slot)
			}
		}
	}
	if !found {
		t.Fatalf("retired slot identity lost: %+v", restored.Slots)
	}
}
