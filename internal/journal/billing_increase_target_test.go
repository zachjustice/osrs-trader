package journal

import (
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
)

// deferredIncrease is an Account whose capacity increase was paid after its
// renewal grace expired, so the increase's target waits on the original
// Subscription's restoration.
type deferredIncrease struct {
	account  *UserJournal
	repo     *BillingRepository
	deadline int64
	renewal  billing.Marker
}

const deferredPeriodEnd, deferredRenewedEnd int64 = 1_000_000, 2_000_000

func deferredCurrent(sub, status, invoice string, quantity, end int64) *billing.Current {
	return &billing.Current{SubscriptionID: sub, Status: status, Interval: billing.Monthly, Quantity: quantity,
		CurrentPeriodEndMs: end, LatestInvoiceID: invoice, LatestInvoiceStatus: map[bool]string{true: "paid", false: "open"}[status == "active"],
		LatestInvoiceCreatedUnix: map[string]int64{"in_first": 10, "in_renewal": 1000, "in_replacement": 5000}[invoice]}
}

func (d deferredIncrease) apply(t *testing.T, decision billing.Decision, nowMs int64) {
	t.Helper()
	ticket, err := d.repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := d.repo.ApplyReconciliation(t.Context(), ticket, decision, "", nowMs); err != nil || !applied {
		t.Fatalf("applied %v, %v", applied, err)
	}
}

func (d deferredIncrease) target(t *testing.T) BillingIncrease {
	t.Helper()
	increases, err := d.repo.Increases(t.Context())
	if err != nil || len(increases) != 1 {
		t.Fatalf("increases: %+v, %v", increases, err)
	}
	return increases[0]
}

func (d deferredIncrease) assigned(t *testing.T, nowMs int64) bool {
	t.Helper()
	listed, err := d.account.Characters().List(t.Context(), nowMs)
	if err != nil {
		t.Fatal(err)
	}
	for _, slot := range listed.Slots {
		if slot.CharacterID == "increase-target" {
			return true
		}
	}
	return false
}

func newDeferredIncrease(t *testing.T) deferredIncrease {
	t.Helper()
	j := newTestJournal(t)
	account := newTestAccount(t, j, "deferred")
	detectFirst(t, account, "1001")
	seedCharacter(t, j, "deferred", "increase-target")
	d := deferredIncrease{account: account, repo: account.Billing(), deadline: 1000*1000 + access.RenewalGraceMs,
		renewal: billing.Marker{PeriodEndMs: deferredRenewedEnd, InvoiceCreatedUnix: 1000, InvoiceID: "in_renewal", Stage: 1}}
	plan, _ := billing.ParsePlan(3, "monthly")
	purchase, err := d.repo.StartPurchase(t.Context(), "purchase-key", plan, "", "https://example.com", 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.repo.SetCustomer(t.Context(), "cus_test_deferred"); err != nil {
		t.Fatal(err)
	}
	if err := d.repo.SetCheckout(t.Context(), purchase.ID, "cs_test_deferred", "https://checkout.example/deferred"); err != nil {
		t.Fatal(err)
	}
	d.apply(t, billing.Decision{Marker: billing.Marker{PeriodEndMs: deferredPeriodEnd, InvoiceCreatedUnix: 10, InvoiceID: "in_first", Stage: 2},
		Current: deferredCurrent("sub_original", "active", "in_first", 2, deferredPeriodEnd), Paid: true, Capacity: 3,
		Outcomes: map[string]billing.Outcome{"cs_test_deferred": billing.OutcomeCompleted}}, 200)
	increase, err := d.repo.StartIncrease(t.Context(), "increase-key", 5, "increase-target", 500, 500_000)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.repo.SetIncreaseInvoice(t.Context(), increase.ID, "in_increase"); err != nil {
		t.Fatal(err)
	}
	pastDue := deferredCurrent("sub_original", "past_due", "in_renewal", 2, deferredRenewedEnd)
	pastDue.PendingUpdate = true
	d.apply(t, billing.Decision{Marker: d.renewal, Current: pastDue}, deferredPeriodEnd+60_000)
	if expired, err := d.repo.ExpireGrace(t.Context(), d.deadline); err != nil || !expired {
		t.Fatalf("sweep at the deadline: expired %v, %v", expired, err)
	}
	d.apply(t, billing.Decision{Marker: d.renewal, Current: deferredCurrent("sub_original", "past_due", "in_renewal", 3, deferredRenewedEnd),
		Invoices: map[string]string{"in_increase": "paid"}}, d.deadline+1000)
	if got := d.target(t); got.Status != "completed" || got.TargetState != IncreaseTargetOpen {
		t.Fatalf("paid increase on a lapsed Account = %+v, want completed with an open target", got)
	}
	if d.assigned(t, d.deadline+1000) {
		t.Fatal("increase target assigned before the renewal was paid")
	}
	return d
}

// Paying the overdue renewal restores the same Subscription, which still
// owes the increase its target.
func TestDeferredIncreaseTargetIsAssignedWhenItsSubscriptionIsRestored(t *testing.T) {
	d := newDeferredIncrease(t)
	d.apply(t, billing.Decision{Marker: billing.Marker{PeriodEndMs: deferredRenewedEnd, InvoiceCreatedUnix: 1000, InvoiceID: "in_renewal", Stage: 2},
		Current: deferredCurrent("sub_original", "active", "in_renewal", 3, deferredRenewedEnd), Paid: true, Capacity: 5,
		Invoices: map[string]string{"in_increase": "paid"}}, d.deadline+2000)
	if !d.assigned(t, d.deadline+2001) {
		t.Fatal("increase target missing after its Subscription was restored")
	}
	if got := d.target(t).TargetState; got != IncreaseTargetAssigned {
		t.Fatalf("target state = %q, want %q", got, IncreaseTargetAssigned)
	}
}

// A replacement Subscription bought after the original ended never paid for
// the increase, so its later reconciliations cannot consume the target.
func TestReplacementSubscriptionCannotConsumeAnEarlierIncreaseTarget(t *testing.T) {
	d := newDeferredIncrease(t)
	ended := billing.Marker{PeriodEndMs: deferredRenewedEnd, InvoiceCreatedUnix: 1000, InvoiceID: "in_renewal", Stage: 3}
	d.apply(t, billing.Decision{Marker: ended}, d.deadline+2000)
	plan, _ := billing.ParsePlan(3, "monthly")
	purchase, err := d.repo.StartPurchase(t.Context(), "replacement-key", plan, "", "https://example.com", d.deadline+3000)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.repo.SetCheckout(t.Context(), purchase.ID, "cs_test_replacement", "https://checkout.example/replacement"); err != nil {
		t.Fatal(err)
	}
	const replacementEnd int64 = 9_000_000_000
	replacement := billing.Marker{PeriodEndMs: replacementEnd, InvoiceCreatedUnix: 5000, InvoiceID: "in_replacement", Stage: 2}
	current := deferredCurrent("sub_replacement", "active", "in_replacement", 2, replacementEnd)
	d.apply(t, billing.Decision{Marker: replacement, Current: current, Paid: true, Capacity: 3,
		Outcomes: map[string]billing.Outcome{"cs_test_replacement": billing.OutcomeCompleted}}, d.deadline+4000)
	d.apply(t, billing.Decision{Marker: replacement, Current: current, Paid: true, Capacity: 3}, d.deadline+5000)
	if d.assigned(t, d.deadline+5001) {
		t.Fatal("a replacement Subscription consumed the original Subscription's increase target")
	}
	if got := d.target(t).TargetState; got != IncreaseTargetRetired {
		t.Fatalf("target state = %q, want %q", got, IncreaseTargetRetired)
	}
}

// Releasing the target while it waits is an explicit choice that outlives
// the restoration of its Subscription.
func TestReleasedDeferredIncreaseTargetIsNotAssignedOnRestoration(t *testing.T) {
	d := newDeferredIncrease(t)
	if _, err := d.account.Characters().Release(t.Context(), "increase-target", d.deadline+1500); err != nil {
		t.Fatal(err)
	}
	if got := d.target(t).TargetState; got != IncreaseTargetSuperseded {
		t.Fatalf("target state after release = %q, want %q", got, IncreaseTargetSuperseded)
	}
	d.apply(t, billing.Decision{Marker: billing.Marker{PeriodEndMs: deferredRenewedEnd, InvoiceCreatedUnix: 1000, InvoiceID: "in_renewal", Stage: 2},
		Current: deferredCurrent("sub_original", "active", "in_renewal", 3, deferredRenewedEnd), Paid: true, Capacity: 5,
		Invoices: map[string]string{"in_increase": "paid"}}, d.deadline+2000)
	if d.assigned(t, d.deadline+2001) {
		t.Fatal("a released increase target was assigned when its Subscription was restored")
	}
}
