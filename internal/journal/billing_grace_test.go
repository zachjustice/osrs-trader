package journal

import (
	"testing"

	"github.com/zachjustice/osrs-trader/internal/access"
	"github.com/zachjustice/osrs-trader/internal/billing"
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
