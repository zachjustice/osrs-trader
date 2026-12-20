package journal

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/billing"
)

// paidTestAccount is an Account whose three-slot Subscription has been
// reconciled as paid, with its Primary and one more Character assigned.
func paidTestAccount(t *testing.T, j *Journal, userID string) *UserJournal {
	t.Helper()
	account := newTestAccount(t, j, userID)
	seedCharacter(t, j, userID, mainCharacter(userID))
	if _, err := j.db.Exec(`INSERT INTO primary_characters(user_id,character_id) VALUES(?,?)`, userID, mainCharacter(userID)); err != nil {
		t.Fatal(err)
	}
	repo := account.Billing()
	plan, _ := billing.ParsePlan(3, "monthly")
	if _, err := repo.StartPurchase(t.Context(), "purchase-"+userID, plan, mainCharacter(userID), "https://example.com", 100); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_"+userID); err != nil {
		t.Fatal(err)
	}
	snapshot, err := repo.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCheckout(t.Context(), snapshot.Purchases[0].ID, "cs_"+userID, "https://checkout.example/"+userID); err != nil {
		t.Fatal(err)
	}
	applyTestDecision(t, repo, paidDecision(userID))
	return account
}

func paidDecision(userID string) billing.Decision {
	return billing.Decision{Marker: billing.Marker{PeriodEndMs: 1_000_000, InvoiceCreatedUnix: 10, InvoiceID: "in_" + userID, Stage: 2},
		Current: &billing.Current{SubscriptionID: "sub_" + userID, Status: "active", Interval: billing.Monthly, Quantity: 2,
			CurrentPeriodEndMs: 1_000_000, LatestInvoiceID: "in_" + userID, LatestInvoiceStatus: "paid", LatestInvoiceCreatedUnix: 10},
		Paid: true, Capacity: 3, Outcomes: map[string]billing.Outcome{"cs_" + userID: "completed"}}
}

func applyTestDecision(t *testing.T, repo *BillingRepository, d billing.Decision) {
	t.Helper()
	ticket, err := repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := repo.ApplyReconciliation(t.Context(), ticket, d, "", 200); err != nil || !applied {
		t.Fatalf("apply: %v %v", applied, err)
	}
}

func openAssignments(t *testing.T, j *Journal, userID string) int {
	t.Helper()
	var n int
	if err := j.db.QueryRow(`SELECT count(*) FROM character_assignments a JOIN character_slots s ON s.user_id=a.user_id AND s.slot_id=a.slot_id WHERE a.user_id=? AND s.kind='purchased' AND a.ended_at_ms IS NULL`, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDeletionBoundaryEndsPaidAccessAndRetainsOnlyCancellationReferences(t *testing.T) {
	j := newTestJournal(t)
	deleted := paidTestAccount(t, j, "deleted")
	paidTestAccount(t, j, "unrelated")
	for _, event := range []struct{ id, customer string }{{"evt_deleted", "cus_deleted"}, {"evt_unrelated", "cus_unrelated"}} {
		if _, err := j.db.Exec(`INSERT INTO billing_events(event_id,customer_id,applied_at_ms) VALUES(?,?,?)`, event.id, event.customer, 250); err != nil {
			t.Fatal(err)
		}
	}
	if openAssignments(t, j, "deleted") == 0 {
		t.Fatal("fixture: no paid assignment to end")
	}
	// A reconciliation that read Stripe before the boundary commits afterwards.
	inFlight, err := deleted.Billing().BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := deleted.Billing().EndAccessForDeletion(t.Context(), 300); err != nil {
			t.Fatalf("deletion boundary: %v", err)
		}
	}

	due, err := j.BillingCancellationsDue(t.Context(), 300)
	if err != nil {
		t.Fatal(err)
	}
	want := BillingCancellation{CustomerID: "cus_deleted", SubscriptionID: "sub_deleted", Attempts: 0}
	if len(due) != 1 || due[0] != want {
		t.Fatalf("obligations %+v, want only %+v", due, want)
	}
	var status string
	if err := j.db.QueryRow(`SELECT status FROM users WHERE user_id='deleted'`).Scan(&status); err != nil || status != string(auth.StatusDisabled) {
		t.Fatalf("status %q %v", status, err)
	}
	if n := openAssignments(t, j, "deleted"); n != 0 {
		t.Fatalf("%d paid assignments survive deletion", n)
	}
	for _, table := range []string{"billing_accounts", "billing_purchases", "billing_increases", "billing_futures", "billing_grace_assignments"} {
		var n int
		if err := j.db.QueryRow(`SELECT count(*) FROM ` + table + ` WHERE user_id='deleted'`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s keeps %d rows (%v)", table, n, err)
		}
	}
	var eventID string
	if err := j.db.QueryRow(`SELECT event_id FROM billing_events`).Scan(&eventID); err != nil || eventID != "evt_unrelated" {
		t.Fatalf("billing event after deletion = %q, %v; want only unrelated event", eventID, err)
	}

	// Neither the in-flight reconciliation, a late signed event nor a new
	// purchase can bring paid access back.
	if applied, err := deleted.Billing().ApplyReconciliation(t.Context(), inFlight, paidDecision("deleted"), "evt_late", 400); err != nil || applied {
		t.Fatalf("late reconciliation applied=%v err=%v", applied, err)
	}
	if _, err := deleted.Billing().BeginReconciliation(t.Context()); !errors.Is(err, ErrBillingPurchaseUnavailable) {
		t.Fatalf("reconciliation after deletion: %v", err)
	}
	if _, err := j.BillingAccountForCustomer(t.Context(), "cus_deleted"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("customer still maps to the deleted Account: %v", err)
	}
	plan, _ := billing.ParsePlan(1, "monthly")
	if _, err := deleted.Billing().StartPurchase(t.Context(), "after-deletion", plan, "", "https://example.com", 500); !errors.Is(err, ErrBillingPurchaseUnavailable) {
		t.Fatalf("purchase after deletion: %v", err)
	}
	if n := openAssignments(t, j, "deleted"); n != 0 {
		t.Fatalf("late events restored %d assignments", n)
	}

	unrelated, err := j.ForUser("unrelated")
	if err != nil {
		t.Fatal(err)
	}
	other, err := unrelated.Billing().Snapshot(t.Context())
	if err != nil || other.Capacity != 3 || other.SubscriptionID != "sub_unrelated" || openAssignments(t, j, "unrelated") == 0 {
		t.Fatalf("unrelated Account changed: %+v %v", other, err)
	}
}

func TestDeletionWithoutStripeCustomerRetainsNothing(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "free")
	if err := account.Billing().EndAccessForDeletion(t.Context(), 100); err != nil {
		t.Fatal(err)
	}
	due, err := j.BillingCancellationsDue(t.Context(), 100)
	if err != nil || len(due) != 0 {
		t.Fatalf("obligations %+v %v", due, err)
	}
}

func TestCancellationObligationRetriesUntilConfirmedAfterOpenCheckoutsExpire(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "pending")
	repo := account.Billing()
	plan, _ := billing.ParsePlan(1, "monthly")
	p, err := repo.StartPurchase(t.Context(), "pending-purchase", plan, "", "https://example.com", 1_000)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_pending"); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCheckout(t.Context(), p.ID, "cs_pending", "https://checkout.example"); err != nil {
		t.Fatal(err)
	}
	if err := account.Billing().EndAccessForDeletion(t.Context(), 2_000); err != nil {
		t.Fatal(err)
	}

	first := beginCancellation(t, j, "cus_pending", 2_000)
	if err := j.DeferBillingCancellation(t.Context(), first, 2_000); err != nil {
		t.Fatal(err)
	}
	if due, _ := j.BillingCancellationsDue(t.Context(), 2_001); len(due) != 0 {
		t.Fatalf("retried before its backoff: %+v", due)
	}
	due, err := j.BillingCancellationsDue(t.Context(), 2_000+BillingCancellationRetryMs(1))
	if err != nil || len(due) != 1 || due[0].Attempts != 1 {
		t.Fatalf("due after backoff: %+v %v", due, err)
	}

	// The Checkout Session made before deletion could still be paid until
	// it expires, so a clean Stripe answer before then keeps the obligation.
	early := beginCancellation(t, j, "cus_pending", 3_000)
	if confirmed, err := j.ConfirmBillingCancellation(t.Context(), early); err != nil || confirmed {
		t.Fatalf("confirmed=%v err=%v before the checkout expired", confirmed, err)
	}
	if due, _ := j.BillingCancellationsDue(t.Context(), p.CheckoutExpiresAtMs-1); len(due) != 0 {
		t.Fatalf("rechecked before the checkout expired: %+v", due)
	}
	if due, _ := j.BillingCancellationsDue(t.Context(), p.CheckoutExpiresAtMs); len(due) != 1 {
		t.Fatal("not rechecked once the checkout expired")
	}
	late := beginCancellation(t, j, "cus_pending", p.CheckoutExpiresAtMs)
	if confirmed, err := j.ConfirmBillingCancellation(t.Context(), late); err != nil || !confirmed {
		t.Fatalf("confirmed=%v err=%v after the checkout expired", confirmed, err)
	}
	if due, _ := j.BillingCancellationsDue(t.Context(), p.CheckoutExpiresAtMs+BillingCancellationRetryMs(10)); len(due) != 0 {
		t.Fatalf("confirmed obligation still due: %+v", due)
	}
	if _, has, err := j.BillingCancellationFor(t.Context(), "cus_pending"); err != nil || has {
		t.Fatalf("confirmed obligation retained=%v %v", has, err)
	}
}

func beginCancellation(t *testing.T, j *Journal, customerID string, nowMs int64) BillingCancellationAttempt {
	t.Helper()
	a, ok, err := j.ClaimEventBillingCancellation(t.Context(), BillingCancellation{CustomerID: customerID, Attempts: cancellationAttempts(t, j, customerID)}, nowMs)
	if err != nil || !ok {
		t.Fatalf("begin attempt: ok=%v %v", ok, err)
	}
	return a
}

// pendingCancellation retains an obligation for cus_pending whose open
// Checkout keeps it until the returned expiry.
func pendingCancellation(t *testing.T, j *Journal, deletedAtMs int64) int64 {
	t.Helper()
	account := newTestAccount(t, j, "pending")
	repo := account.Billing()
	plan, _ := billing.ParsePlan(1, "monthly")
	p, err := repo.StartPurchase(t.Context(), "pending-purchase", plan, "", "https://example.com", deletedAtMs)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_pending"); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCheckout(t.Context(), p.ID, "cs_pending", "https://checkout.example"); err != nil {
		t.Fatal(err)
	}
	if err := repo.EndAccessForDeletion(t.Context(), deletedAtMs); err != nil {
		t.Fatal(err)
	}
	return p.CheckoutExpiresAtMs
}

// Stripe's answer describes the moment the attempt began, so an attempt
// that straddles the open Checkout's expiry cannot settle the obligation.
func TestCancellationAttemptStraddlingTheCutoffWaitsForTheNextCheck(t *testing.T) {
	j := newTestJournal(t)
	keepUntil := pendingCancellation(t, j, 1_000)

	straddling := beginCancellation(t, j, "cus_pending", keepUntil-1)
	if confirmed, err := j.ConfirmBillingCancellation(t.Context(), straddling); err != nil || confirmed {
		t.Fatalf("confirmed=%v err=%v from an attempt begun before the cutoff", confirmed, err)
	}
	if _, has, err := j.BillingCancellationFor(t.Context(), "cus_pending"); err != nil || !has {
		t.Fatalf("obligation retained=%v %v", has, err)
	}
	if due, _ := j.BillingCancellationsDue(t.Context(), keepUntil); len(due) != 1 {
		t.Fatalf("next check not due at the cutoff: %+v", due)
	}
	fresh := beginCancellation(t, j, "cus_pending", keepUntil)
	if confirmed, err := j.ConfirmBillingCancellation(t.Context(), fresh); err != nil || !confirmed {
		t.Fatalf("confirmed=%v err=%v from an attempt begun at the cutoff", confirmed, err)
	}
}

func TestSupersededCancellationAttemptChangesNothing(t *testing.T) {
	j := newTestJournal(t)
	keepUntil := pendingCancellation(t, j, 1_000)

	older := beginCancellation(t, j, "cus_pending", keepUntil)
	newer := beginCancellation(t, j, "cus_pending", keepUntil+10)
	if newer.Attempts != older.Attempts+1 {
		t.Fatalf("attempt numbers %d then %d", older.Attempts, newer.Attempts)
	}
	if err := j.DeferBillingCancellation(t.Context(), newer, keepUntil+20); err != nil {
		t.Fatal(err)
	}
	next := keepUntil + 20 + BillingCancellationRetryMs(newer.Attempts)

	// The older attempt finishes last, first as a failure, then as Stripe's
	// clean answer: neither replaces the newer attempt's retry schedule.
	if err := j.DeferBillingCancellation(t.Context(), older, keepUntil+30); err != nil {
		t.Fatal(err)
	}
	if confirmed, err := j.ConfirmBillingCancellation(t.Context(), older); err != nil || confirmed {
		t.Fatalf("superseded attempt confirmed=%v err=%v", confirmed, err)
	}
	if due, _ := j.BillingCancellationsDue(t.Context(), next-1); len(due) != 0 {
		t.Fatalf("older attempt moved the retry earlier: %+v", due)
	}
	due, err := j.BillingCancellationsDue(t.Context(), next)
	if err != nil || len(due) != 1 || due[0].Attempts != newer.Attempts {
		t.Fatalf("retry after the newer attempt's backoff: %+v %v", due, err)
	}
}

func cancellationAttempts(t *testing.T, j *Journal, customerID string) int {
	t.Helper()
	c, ok, err := j.BillingCancellationFor(t.Context(), customerID)
	if err != nil || !ok {
		t.Fatalf("obligation: ok=%v err=%v", ok, err)
	}
	return c.Attempts
}
