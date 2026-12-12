package journal

import (
	"reflect"
	"testing"
)

// Find reads one Character as List shows it, whatever else the Account
// links, and never another Account's.
func TestFindReadsOneCharacterAsListShowsIt(t *testing.T) {
	j := newTestJournal(t)
	a := newTestAccount(t, j, "acct-a")
	b := newTestAccount(t, j, "acct-b")
	detectFirst(t, a, "11")
	foreign := detectFirst(t, b, "22")
	for i, id := range []string{"acct-a-alt-1", "acct-a-alt-2"} {
		if _, err := j.db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, display_name, membership, linked_at_ms)
			VALUES (?, 'acct-a', ?, 'Alt', 'unknown', 20)`, id, 100+i); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := a.Characters().List(t.Context(), 30)
	if err != nil || len(listed.Characters) != 3 {
		t.Fatalf("List = %+v, %v; want three Characters", listed, err)
	}
	for _, want := range listed.Characters {
		got, err := a.Characters().Find(t.Context(), want.CharacterID, 30)
		if err != nil || got == nil || !reflect.DeepEqual(*got, want) {
			t.Errorf("Find(%s) = %+v, %v; want %+v", want.CharacterID, got, err, want)
		}
	}
	for _, id := range []string{"unknown", foreign.CharacterID} {
		if got, err := a.Characters().Find(t.Context(), id, 30); err != nil || got != nil {
			t.Errorf("Find(%s) = %+v, %v; want none", id, got, err)
		}
	}
}

// Find settles a renewal grace whose deadline has passed before it reads
// access, so the paid Character it covered is no longer active.
func TestFindSettlesAnExpiredRenewalGraceFirst(t *testing.T) {
	j := newTestJournal(t)
	a := newTestAccount(t, j, "acct-a")
	primary := detectFirst(t, a, "11")
	const paid, deadline = "acct-a-paid", int64(5_000)
	for _, stmt := range []string{
		`INSERT INTO characters (character_id, user_id, account_hash, display_name, membership, linked_at_ms)
			VALUES (?2, ?1, 12, 'Paid', 'unknown', 20)`,
		`UPDATE character_assignments SET ended_at_ms = 21 WHERE user_id = ?1 AND ended_at_ms IS NULL`,
		`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES ('paid-slot', ?1, 'purchased', 22)`,
		`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms)
			VALUES ('paid-assignment', ?1, 'paid-slot', ?2, 23)`,
		`INSERT INTO billing_accounts (user_id, customer_id, subscription_id, subscription_status, interval, capacity,
			period_end_ms, stripe_period_end_ms, stripe_invoice_created, stripe_invoice_id, stripe_stage, grace_period_end_ms, grace_deadline_ms)
			VALUES (?1, 'cus_test', 'sub_test', 'past_due', 'monthly', 1, 4000, 4000, 100, 'in_test', 1, 4000, ?3)`,
	} {
		if _, err := j.db.Exec(stmt, "acct-a", paid, deadline); err != nil {
			t.Fatal(err)
		}
	}
	before, err := a.Characters().Find(t.Context(), paid, deadline-1)
	if err != nil || before == nil || before.Access != AccessActive || before.SlotKind != SlotPurchased {
		t.Fatalf("Find before the deadline = %+v, %v; want the paid assignment", before, err)
	}
	after, err := a.Characters().Find(t.Context(), paid, deadline)
	if err != nil || after == nil || after.Access == AccessActive || after.RenewalGrace == nil || after.RenewalGrace.ExpiredAtMs == nil {
		t.Fatalf("Find at the deadline = %+v, %v; want the grace expired and the paid Character inactive", after, err)
	}
	fallback, err := a.Characters().Find(t.Context(), primary.CharacterID, deadline)
	if err != nil || fallback == nil || fallback.SlotKind != SlotFree {
		t.Errorf("Primary after the grace expired = %+v, %v; want the free slot", fallback, err)
	}
}
