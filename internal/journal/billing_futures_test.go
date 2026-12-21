package journal

import (
	"context"
	"database/sql"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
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

// A mismatched renewal preserves the full plan even when paid capacity drops.
func TestRenewalSettlesScheduledPlanOnlyWhenItMatches(t *testing.T) {
	renewal := func(interval billing.Interval, quantity, periodEndMs int64, invoice string) billing.Decision {
		return billing.Decision{Marker: billing.Marker{PeriodEndMs: periodEndMs, Stage: 2, InvoiceCreatedUnix: periodEndMs, InvoiceID: invoice}, Current: &billing.Current{SubscriptionID: "sub_paid", Status: "active", Interval: interval, Quantity: quantity, CurrentPeriodEndMs: periodEndMs}, Paid: true, Capacity: billing.CapacityForQuantity(quantity)}
	}
	apply := func(t *testing.T, u *UserJournal, d billing.Decision, nowMs int64) {
		t.Helper()
		ticket, err := u.Billing().BeginReconciliation(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if applied, err := u.Billing().ApplyReconciliation(t.Context(), ticket, d, "", nowMs); err != nil || !applied {
			t.Fatalf("apply: %v %v", applied, err)
		}
	}
	unresolved := func(t *testing.T, u *UserJournal, renew bool, end int64, kept string) {
		t.Helper()
		f, err := u.Billing().Future(t.Context())
		if err != nil || f.SubscriptionID != "sub_paid" || f.Renew != renew || f.Interval != billing.Annual || f.Quantity != 1 || !f.Reduction || len(f.KeptCharacterIDs) != 1 || f.KeptCharacterIDs[0] != kept || f.EffectiveAtMs != end {
			t.Fatalf("scheduled plan not preserved: %+v %v", f, err)
		}
	}

	t.Run("monthly renewal leaves annual plan", func(t *testing.T) {
		_, u, _, kept, _ := paidReductionFixture(t, 3)
		if _, err := u.Billing().SetReduction(t.Context(), "reduce", 0, 1, []string{kept}, 210); err != nil {
			t.Fatal(err)
		}
		if _, err := u.Billing().SetFutureInterval(t.Context(), "annual", 1, billing.Annual, 210); err != nil {
			t.Fatal(err)
		}
		apply(t, u, renewal(billing.Monthly, 1, 400, "in_monthly"), 310)
		unresolved(t, u, true, 400, kept)
		listed, err := u.Characters().List(t.Context(), 311)
		if err != nil || listed.SlotCapacity != 1 || listed.SlotsAssigned != 1 || listed.Slots[0].CharacterID != kept {
			t.Fatalf("partial renewal did not keep the chosen Character: %+v %v", listed, err)
		}
		apply(t, u, renewal(billing.Monthly, 1, 400, "in_monthly"), 320)
		unresolved(t, u, true, 400, kept)

		apply(t, u, renewal(billing.Annual, 1, 900, "in_annual"), 410)
		if f, err := u.Billing().Future(t.Context()); err != nil || f.SubscriptionID != "" {
			t.Fatalf("matching renewal left plan: %+v %v", f, err)
		}
		listed, err = u.Characters().List(t.Context(), 411)
		if err != nil || listed.SlotCapacity != 1 || listed.SlotsAssigned != 1 || listed.Slots[0].CharacterID != kept {
			t.Fatalf("matching renewal did not keep the chosen Character: %+v %v", listed, err)
		}
	})

	t.Run("unexpected renewal keeps cancellation", func(t *testing.T) {
		_, u, _, kept, _ := paidReductionFixture(t, 3)
		if _, err := u.Billing().SetReduction(t.Context(), "reduce", 0, 1, []string{kept}, 210); err != nil {
			t.Fatal(err)
		}
		if _, err := u.Billing().SetFutureInterval(t.Context(), "annual", 1, billing.Annual, 210); err != nil {
			t.Fatal(err)
		}
		if _, err := u.Billing().SetRenewal(t.Context(), "cancel", 2, false, 210); err != nil {
			t.Fatal(err)
		}
		apply(t, u, renewal(billing.Annual, 1, 900, "in_unexpected"), 310)
		unresolved(t, u, false, 900, kept)
		listed, err := u.Characters().List(t.Context(), 311)
		if err != nil || listed.SlotCapacity != 1 || listed.SlotsAssigned != 1 || listed.Slots[0].CharacterID != kept {
			t.Fatalf("unexpected renewal did not keep the chosen Character: %+v %v", listed, err)
		}
	})

	t.Run("matching renewal applies once", func(t *testing.T) {
		_, u, kept, other, _ := paidReductionFixture(t, 3)
		if _, err := u.Billing().SetReduction(t.Context(), "reduce", 0, 1, []string{kept}, 210); err != nil {
			t.Fatal(err)
		}
		if _, err := u.Billing().SetFutureInterval(t.Context(), "annual", 1, billing.Annual, 210); err != nil {
			t.Fatal(err)
		}
		next := renewal(billing.Annual, 1, 900, "in_annual")
		apply(t, u, next, 310)
		if f, err := u.Billing().Future(t.Context()); err != nil || f.SubscriptionID != "" {
			t.Fatalf("matching renewal left plan: %+v %v", f, err)
		}
		listed, err := u.Characters().List(t.Context(), 311)
		if err != nil || listed.SlotCapacity != 1 || listed.SlotsAssigned != 1 || listed.Slots[0].CharacterID != kept {
			t.Fatalf("after renewal: %+v %v", listed, err)
		}
		// A replayed observation must not settle a later plan or move the kept Character.
		state, err := u.Billing().RenewalState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.Billing().SetFutureInterval(t.Context(), "monthly", state.Revision, billing.Monthly, 320); err != nil {
			t.Fatal(err)
		}
		apply(t, u, next, 330)
		if f, err := u.Billing().Future(t.Context()); err != nil || f.SubscriptionID != "sub_paid" || f.Interval != billing.Monthly {
			t.Fatalf("replay consumed the next plan: %+v %v", f, err)
		}
		repeated, err := u.Characters().List(t.Context(), 331)
		if err != nil || repeated.SlotsAssigned != 1 || repeated.Slots[0].CharacterID != kept || repeated.Slots[0].CharacterID == other {
			t.Fatalf("replay moved kept Character: %+v %v", repeated, err)
		}
	})
}
