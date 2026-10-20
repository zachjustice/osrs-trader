package journal

import "testing"

func TestLatestBillingEventControlsPaymentStatus(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	if _, err := j.db.Exec(`INSERT INTO billing_increases(increase_id,user_id,mutation_key,characters,subscription_id,status,created_at_ms) VALUES('old-increase',?,'increase-key',3,'sub_old','failed',100)`, account.UserID()); err != nil {
		t.Fatal(err)
	}
	check := func(want PaymentStatus) {
		t.Helper()
		got, err := readPaymentStatus(t.Context(), j.db, account.UserID())
		if err != nil || got != want {
			t.Fatalf("payment status = %q, %v; want %q", got, err, want)
		}
	}
	check(PaymentFailed)
	if _, err := j.db.Exec(`INSERT INTO billing_purchases(purchase_id,user_id,mutation_key,characters,interval,status,created_at_ms) VALUES('new-purchase',?,'purchase-key',1,'monthly','pending',200)`, account.UserID()); err != nil {
		t.Fatal(err)
	}
	check(PaymentPending)
	if _, err := j.db.Exec(`UPDATE billing_purchases SET status='completed' WHERE purchase_id='new-purchase'`); err != nil {
		t.Fatal(err)
	}
	check("")
}
