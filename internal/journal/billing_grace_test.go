package journal

import (
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
)

// A reconciliation started before a newer one committed can carry either an
// older payment or an older failure. Neither may undo grace, restart its
// deadline or revive a cleared one.
func TestStaleRenewalResultsCannotMoveGrace(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "renewing")
	repo := account.Billing()
	plan, _ := billing.ParsePlan(3, "monthly")
	if _, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "", "https://example.com", 100); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_test_renewing"); err != nil {
		t.Fatal(err)
	}
	const periodEnd, renewedEnd int64 = 1_000_000, 2_000_000
	current := func(status, invoice string, created, end int64) *billing.Current {
		return &billing.Current{SubscriptionID: "sub_test_renewing", Status: status, Interval: billing.Monthly, Quantity: 2,
			CurrentPeriodEndMs: end, LatestInvoiceID: invoice, LatestInvoiceStatus: map[bool]string{true: "paid", false: "open"}[status == "active"], LatestInvoiceCreatedUnix: created}
	}
	firstPaid := billing.Decision{Marker: billing.Marker{PeriodEndMs: periodEnd, InvoiceCreatedUnix: 10, InvoiceID: "in_first", Stage: 2},
		Current: current("active", "in_first", 10, periodEnd), Paid: true, Capacity: 3, Outcomes: map[string]billing.Outcome{}}
	failed := billing.Decision{Marker: billing.Marker{PeriodEndMs: renewedEnd, InvoiceCreatedUnix: 1000, InvoiceID: "in_renewal", Stage: 1},
		Current: current("past_due", "in_renewal", 1000, renewedEnd), Outcomes: map[string]billing.Outcome{}}
	renewalPaid := billing.Decision{Marker: billing.Marker{PeriodEndMs: renewedEnd, InvoiceCreatedUnix: 1000, InvoiceID: "in_renewal", Stage: 2},
		Current: current("active", "in_renewal", 1000, renewedEnd), Paid: true, Capacity: 3, Outcomes: map[string]billing.Outcome{}}
	apply := func(d billing.Decision, nowMs int64) bool {
		t.Helper()
		ticket, err := repo.BeginReconciliation(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		applied, err := repo.ApplyReconciliation(t.Context(), ticket, d, "", nowMs)
		if err != nil {
			t.Fatal(err)
		}
		return applied
	}
	grace := func() *RenewalGrace {
		t.Helper()
		listed, err := account.Characters().List(t.Context(), periodEnd)
		if err != nil {
			t.Fatal(err)
		}
		return listed.RenewalGrace
	}
	if !apply(firstPaid, 200) || grace() != nil {
		t.Fatalf("first payment: grace %+v", grace())
	}
	wantDeadline := 1000*1000 + access.RenewalGraceMs
	if !apply(failed, periodEnd+60_000) {
		t.Fatal("failed renewal was not applied")
	}
	if g := grace(); g == nil || g.DeadlineMs != wantDeadline || g.ExpiredAtMs != nil {
		t.Fatalf("grace after failure = %+v, want deadline %d", g, wantDeadline)
	}
	if apply(firstPaid, periodEnd+120_000) {
		t.Fatal("the previous period's payment was applied after the renewal failed")
	}
	if !apply(failed, periodEnd+3*24*60*60*1000) {
		t.Fatal("a retried failure of the same invoice was refused")
	}
	if g := grace(); g == nil || g.DeadlineMs != wantDeadline {
		t.Fatalf("retry moved grace: %+v", g)
	}
	if snapshot, err := repo.Snapshot(t.Context()); err != nil || snapshot.Capacity != 3 {
		t.Fatalf("capacity during grace: %+v %v", snapshot, err)
	}
	if !apply(renewalPaid, periodEnd+4*24*60*60*1000) || grace() != nil {
		t.Fatalf("payment inside grace left %+v", grace())
	}
	if apply(failed, periodEnd+5*24*60*60*1000) {
		t.Fatal("a failure read before the payment was applied after it")
	}
	if g := grace(); g != nil {
		t.Fatalf("stale failure revived grace: %+v", g)
	}
}

// A capacity increase paid while its Subscription is past due cannot revive
// an Account whose grace already expired: only paying the overdue renewal
// restores paid capacity. Every reconciliation between the increase and the
// deadline failed, so the sweep expired the grace first.
func TestPaidIncreaseInvoiceCannotGrantCapacityAfterGraceExpired(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "lapsed")
	detectFirst(t, account, "1001")
	seedCharacter(t, j, "lapsed", "increase-target")
	repo := account.Billing()
	plan, _ := billing.ParsePlan(3, "monthly")
	purchase, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "", "https://example.com", 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), "cus_test_lapsed"); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCheckout(t.Context(), purchase.ID, "cs_test_lapsed", "https://checkout.example/lapsed"); err != nil {
		t.Fatal(err)
	}
	const periodEnd, renewedEnd int64 = 1_000_000, 2_000_000
	deadline := 1000*1000 + access.RenewalGraceMs
	current := func(status, invoice string, quantity int64, end int64, pending bool) *billing.Current {
		return &billing.Current{SubscriptionID: "sub_test_lapsed", Status: status, Interval: billing.Monthly, Quantity: quantity,
			CurrentPeriodEndMs: end, LatestInvoiceID: invoice, LatestInvoiceStatus: map[bool]string{true: "paid", false: "open"}[status == "active"],
			LatestInvoiceCreatedUnix: map[string]int64{"in_first": 10, "in_renewal": 1000}[invoice], PendingUpdate: pending}
	}
	apply := func(d billing.Decision, nowMs int64) {
		t.Helper()
		ticket, err := repo.BeginReconciliation(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if applied, err := repo.ApplyReconciliation(t.Context(), ticket, d, "", nowMs); err != nil || !applied {
			t.Fatalf("applied %v, %v", applied, err)
		}
	}
	apply(billing.Decision{Marker: billing.Marker{PeriodEndMs: periodEnd, InvoiceCreatedUnix: 10, InvoiceID: "in_first", Stage: 2},
		Current: current("active", "in_first", 2, periodEnd, false), Paid: true, Capacity: 3,
		Outcomes: map[string]billing.Outcome{"cs_test_lapsed": billing.OutcomeCompleted}}, 200)
	increase, err := repo.StartIncrease(t.Context(), "increase-key", 5, "increase-target", 500, 500_000)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetIncreaseInvoice(t.Context(), increase.ID, "in_increase"); err != nil {
		t.Fatal(err)
	}
	renewalMarker := billing.Marker{PeriodEndMs: renewedEnd, InvoiceCreatedUnix: 1000, InvoiceID: "in_renewal", Stage: 1}
	apply(billing.Decision{Marker: renewalMarker, Current: current("past_due", "in_renewal", 2, renewedEnd, true)}, periodEnd+60_000)
	if expired, err := repo.ExpireGrace(t.Context(), deadline); err != nil || !expired {
		t.Fatalf("sweep at the deadline: expired %v, %v", expired, err)
	}

	apply(billing.Decision{Marker: renewalMarker, Current: current("past_due", "in_renewal", 3, renewedEnd, false),
		Invoices: map[string]string{"in_increase": "paid"}}, deadline+1000)

	snapshot, err := repo.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Capacity != 0 {
		t.Fatalf("capacity = %d after a paid increase on a lapsed Account, want 0", snapshot.Capacity)
	}
	listed, err := account.Characters().List(t.Context(), deadline+1000)
	if err != nil {
		t.Fatal(err)
	}
	if g := listed.RenewalGrace; g == nil || g.ExpiredAtMs == nil || *g.ExpiredAtMs != deadline || g.DeadlineMs != deadline {
		t.Fatalf("grace = %+v, want expired at the deadline %d", g, deadline)
	}
	for _, slot := range listed.Slots {
		if slot.CharacterID == "increase-target" {
			t.Fatalf("increase target assigned before renewal payment: %+v", listed.Slots)
		}
	}
	apply(billing.Decision{Marker: billing.Marker{PeriodEndMs: renewedEnd, InvoiceCreatedUnix: 1000, InvoiceID: "in_renewal", Stage: 2},
		Current: current("active", "in_renewal", 3, renewedEnd, false), Paid: true, Capacity: 5,
		Invoices: map[string]string{"in_increase": "paid"}}, deadline+2000)
	listed, err = account.Characters().List(t.Context(), deadline+2001)
	if err != nil || listed.SlotCapacity != 5 || listed.SlotsAssigned != 2 {
		t.Fatalf("renewal restoration: %+v, %v", listed, err)
	}
	assigned := false
	for _, slot := range listed.Slots {
		assigned = assigned || slot.CharacterID == "increase-target"
	}
	if !assigned {
		t.Fatalf("increase target missing after renewal payment: %+v", listed.Slots)
	}
	restored, err := repo.Restored(t.Context())
	if err != nil || restored == nil || len(restored.CharacterIDs) != 2 {
		t.Fatalf("restored Characters: %+v, %v", restored, err)
	}
}

// An expired grace has fallen back to the Free tier: no write may leave it
// holding capacity or without the deadline it expired at.
func TestExpiredGraceRefusesCapacityAndAMissingDeadline(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "expired")
	if _, err := j.db.Exec(`INSERT INTO billing_accounts(user_id,capacity,grace_period_end_ms,grace_deadline_ms,grace_expired_at_ms) VALUES('expired',0,10,20,30)`); err != nil {
		t.Fatalf("a valid expired grace was refused: %v", err)
	}
	for name, stmt := range map[string]string{
		"capacity":                  `UPDATE billing_accounts SET capacity=3 WHERE user_id='expired'`,
		"no deadline":               `UPDATE billing_accounts SET grace_deadline_ms=NULL WHERE user_id='expired'`,
		"expiry beside capacity":    `UPDATE billing_accounts SET capacity=3,grace_expired_at_ms=NULL WHERE user_id='expired'; UPDATE billing_accounts SET grace_expired_at_ms=40 WHERE user_id='expired'`,
		"inserted with capacity":    `DELETE FROM billing_accounts WHERE user_id='expired'; INSERT INTO billing_accounts(user_id,capacity,grace_deadline_ms,grace_expired_at_ms) VALUES('expired',3,20,30)`,
		"inserted with no deadline": `DELETE FROM billing_accounts WHERE user_id='expired'; INSERT INTO billing_accounts(user_id,capacity,grace_expired_at_ms) VALUES('expired',0,30)`,
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := j.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.Exec(stmt); err == nil {
				t.Fatal("the journal accepted an expired grace with capacity or no deadline")
			}
		})
	}
}
