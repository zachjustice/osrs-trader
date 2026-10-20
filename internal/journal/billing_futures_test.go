package journal

import (
	"context"
	"database/sql"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/billing"
)

func TestSetFutureIntervalKeepsQuantityAndRenewal(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	if _, err := j.db.Exec(`INSERT INTO billing_accounts(user_id,subscription_id,interval,capacity,period_end_ms,future_revision) VALUES(?,?,?,?,?,?)`, account.UserID(), "sub_paid", "monthly", 5, 9000, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO billing_futures(user_id,subscription_id,quantity,interval,renew,effective_at_ms) VALUES(?,?,?,?,?,?)`, account.UserID(), "sub_paid", 2, "monthly", 0, 9000); err != nil {
		t.Fatal(err)
	}
	if _, err := account.Billing().SetFutureInterval(t.Context(), "interval-change", 1, billing.Annual, 1000); err != nil {
		t.Fatal(err)
	}
	state, err := account.Billing().RenewalState(t.Context())
	if err != nil || state.Future.Quantity != 2 || state.Future.Interval != billing.Annual || state.Future.Renew || state.Revision != 2 {
		t.Fatalf("future = %+v, %v", state, err)
	}
	if _, err := account.Billing().SetFutureInterval(t.Context(), "interval-change", 1, billing.Annual, 1000); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if _, err := account.Billing().SetFutureInterval(t.Context(), "stale-choice", 1, billing.Monthly, 1000); err != ErrBillingFutureChanged {
		t.Fatalf("stale write: %v", err)
	}
}

func TestRenewalAndIntervalShareMutationKeys(t *testing.T) {
	for _, tc := range []struct {
		name   string
		first  func(context.Context, *BillingRepository) (int64, error)
		second func(context.Context, *BillingRepository) (int64, error)
	}{
		{
			name: "renewal then interval",
			first: func(ctx context.Context, b *BillingRepository) (int64, error) {
				return b.SetRenewal(ctx, "shared-key", 1, false, 1000)
			},
			second: func(ctx context.Context, b *BillingRepository) (int64, error) {
				return b.SetFutureInterval(ctx, "shared-key", 2, billing.Annual, 1000)
			},
		},
		{
			name: "interval then renewal",
			first: func(ctx context.Context, b *BillingRepository) (int64, error) {
				return b.SetFutureInterval(ctx, "shared-key", 1, billing.Annual, 1000)
			},
			second: func(ctx context.Context, b *BillingRepository) (int64, error) {
				return b.SetRenewal(ctx, "shared-key", 2, false, 1000)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := newTestJournal(t)
			account := newTestAccount(t, j, "buyer")
			if _, err := j.db.Exec(`INSERT INTO billing_accounts(user_id,subscription_id,interval,capacity,period_end_ms,future_revision) VALUES(?,?,?,?,?,?)`, account.UserID(), "sub_paid", "monthly", 3, 9000, 1); err != nil {
				t.Fatal(err)
			}
			b := account.Billing()
			if revision, err := tc.first(t.Context(), b); err != nil || revision != 2 {
				t.Fatalf("first edit: revision %d, err %v", revision, err)
			}
			if _, err := tc.second(t.Context(), b); err != ErrBillingMutationConflict {
				t.Fatalf("reused key: %v", err)
			}
			if revision, err := b.FutureRevision(t.Context()); err != nil || revision != 2 {
				t.Fatalf("future revision after rejected edit: %d, %v", revision, err)
			}
		})
	}
}

func TestRenewalStateKeepsIncreaseAndRevisionInOneSnapshot(t *testing.T) {
	j := newTestJournal(t)
	account := newTestAccount(t, j, "buyer")
	if _, err := j.db.Exec(`INSERT INTO billing_accounts(user_id,subscription_id,interval,capacity,period_end_ms,future_revision) VALUES(?,?,?,?,?,?)`, account.UserID(), "sub_paid", "monthly", 3, 9000, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO billing_futures(user_id,subscription_id,quantity,interval,renew,effective_at_ms) VALUES(?,?,?,?,?,?)`, account.UserID(), "sub_paid", 2, "monthly", 0, 9000); err != nil {
		t.Fatal(err)
	}
	var increaseErr error
	before, err := account.Billing().renewalState(t.Context(), func() {
		increaseErr = withImmediateTx(context.Background(), j.db, func(ctx context.Context, conn *sql.Conn) error {
			if _, err := conn.ExecContext(ctx, `UPDATE billing_accounts SET capacity=5,future_revision=2 WHERE user_id=?`, account.UserID()); err != nil {
				return err
			}
			_, err := conn.ExecContext(ctx, `UPDATE billing_futures SET quantity=3 WHERE user_id=?`, account.UserID())
			return err
		})
	})
	if err != nil || increaseErr != nil {
		t.Fatalf("preview snapshot: %v; increase: %v", err, increaseErr)
	}
	if before.Account.Capacity != 3 || before.Revision != 1 || before.Future.Quantity != 2 {
		t.Fatalf("preview mixed the increase with old plan: %+v", before)
	}
	after, err := account.Billing().RenewalState(t.Context())
	if err != nil || after.Account.Capacity != 5 || after.Revision != 2 || after.Future.Quantity != 3 {
		t.Fatalf("committed increase not visible: %+v, %v", after, err)
	}
}

func TestIntervalEditPreservesScheduledReductionAndNamedCharacter(t *testing.T) {
	_, account, kept, _, _ := paidReductionFixture(t, 3)
	if _, err := account.Billing().SetReduction(t.Context(), "reduce", 0, 1, []string{kept}, 210); err != nil {
		t.Fatal(err)
	}
	if _, err := account.Billing().SetFutureInterval(t.Context(), "annual", 1, billing.Annual, 210); err != nil {
		t.Fatal(err)
	}
	state, err := account.Billing().RenewalState(t.Context())
	if err != nil || state.Future.Quantity != 1 || state.Future.Interval != billing.Annual || !state.Future.Renew || !state.Future.Reduction || len(state.Future.KeptCharacterIDs) != 1 || state.Future.KeptCharacterIDs[0] != kept {
		t.Fatalf("combined future after interval edit: %+v, %v", state, err)
	}
	if _, err := account.Billing().SetRenewal(t.Context(), "cancel", 2, false, 210); err != nil {
		t.Fatal(err)
	}
	if _, err := account.Billing().SetRenewal(t.Context(), "resume", 3, true, 210); err != nil {
		t.Fatal(err)
	}
	state, err = account.Billing().RenewalState(t.Context())
	if err != nil || !state.Future.Renew || state.Future.Interval != billing.Annual || !state.Future.Reduction || len(state.Future.KeptCharacterIDs) != 1 || state.Future.KeptCharacterIDs[0] != kept {
		t.Fatalf("combined future after renewal edits: %+v, %v", state, err)
	}
}
