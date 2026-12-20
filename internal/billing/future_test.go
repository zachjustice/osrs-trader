package billing

import "testing"

func TestSettleFuture(t *testing.T) {
	prior := Account{SubscriptionID: "sub", Interval: Monthly, Capacity: 3, PeriodEndMs: 300}
	plan := Future{SubscriptionID: "sub", Renew: true, Interval: Annual, Quantity: 1, EffectiveAtMs: 300, Reduction: true}
	renewal := func(interval Interval, quantity int64) Decision {
		return Decision{Current: &Current{SubscriptionID: "sub", Status: "active", Interval: interval, Quantity: quantity, CurrentPeriodEndMs: 900, LatestInvoiceStatus: "paid"}, Paid: true, Capacity: CapacityForQuantity(quantity)}
	}
	cancelled := plan
	cancelled.Renew = false
	noReduction := plan
	noReduction.Reduction = false
	other := plan
	other.SubscriptionID = "sub_other"
	restated := Future{SubscriptionID: "sub", Renew: true, Interval: Monthly, Quantity: 2, EffectiveAtMs: 300}
	for _, tc := range []struct {
		name   string
		future Future
		d      Decision
		want   FutureSettlement
	}{
		{"matching renewal", plan, renewal(Annual, 1), FutureApplied},
		{"interval mismatch", plan, renewal(Monthly, 1), FutureSelectionApplied},
		{"quantity mismatch", plan, renewal(Annual, 2), FutureRescheduled},
		{"renewal after cancellation", cancelled, renewal(Annual, 1), FutureSelectionApplied},
		{"interval mismatch without reduction", noReduction, renewal(Monthly, 1), FutureRescheduled},
		{"other subscription", other, renewal(Annual, 1), FutureUnresolved},
		{"subscription ended", cancelled, Decision{}, FutureCleared},
		{"restated paid plan", restated, renewal(Monthly, 2), FutureApplied},
		{"no plan", Future{}, renewal(Annual, 1), FutureUnresolved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SettleFuture(tc.future, prior, Next(Prior{Account: prior}, tc.d, 310), tc.d, 310)
			if got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}
