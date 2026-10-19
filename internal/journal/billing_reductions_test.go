package journal

import (
	"errors"
	"github.com/zachjustice/osrs-trader/internal/billing"
	"testing"
)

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
