package journal

import (
	"context"
	"database/sql"
	"errors"

	"github.com/zachjustice/osrs-trader/internal/billing"
)

var ErrBillingFutureChanged = errors.New("journal: billing future changed since preview")
var ErrBillingFutureUnavailable = errors.New("journal: no active paid period")

// BillingFuture is the single next-period plan for an Account. Quantity and
// interval stay in the same row as renewal so later edits retain one another.
type BillingFuture struct {
	SubscriptionID string
	Quantity       int64
	Interval       billing.Interval
	Renew          bool
	EffectiveAtMs  int64
	Revision       int64
}

type RenewalState struct {
	Account  BillingAccount
	Future   BillingFuture
	Revision int64
}

// RenewalState reads the current plan, future and revision from one database
// snapshot so a concurrent plan change cannot be paired with its old capacity.
func (b *BillingRepository) RenewalState(ctx context.Context) (RenewalState, error) {
	return b.renewalState(ctx, nil)
}

func (b *BillingRepository) renewalState(ctx context.Context, afterAccount func()) (RenewalState, error) {
	var state RenewalState
	tx, err := b.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return state, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT coalesce(subscription_id,''),coalesce(interval,''),capacity,coalesce(period_end_ms,0),future_revision FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&state.Account.SubscriptionID, &state.Account.Interval, &state.Account.Capacity, &state.Account.PeriodEndMs, &state.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if afterAccount != nil {
		afterAccount()
	}
	var renew int
	err = tx.QueryRowContext(ctx, `SELECT subscription_id,quantity,interval,renew,effective_at_ms FROM billing_futures WHERE user_id=?`, b.userID).Scan(&state.Future.SubscriptionID, &state.Future.Quantity, &state.Future.Interval, &renew, &state.Future.EffectiveAtMs)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return state, err
	}
	state.Future.Renew = renew != 0
	return state, tx.Commit()
}

func (b *BillingRepository) Future(ctx context.Context) (BillingFuture, error) {
	var f BillingFuture
	var renew int
	err := b.db.QueryRowContext(ctx, `SELECT f.subscription_id,f.quantity,f.interval,f.renew,f.effective_at_ms,a.future_revision FROM billing_futures f JOIN billing_accounts a ON a.user_id=f.user_id WHERE f.user_id=?`, b.userID).Scan(&f.SubscriptionID, &f.Quantity, &f.Interval, &renew, &f.EffectiveAtMs, &f.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return f, nil
	}
	f.Renew = renew != 0
	return f, err
}

func (b *BillingRepository) FutureRevision(ctx context.Context) (int64, error) {
	var revision int64
	err := b.db.QueryRowContext(ctx, `SELECT future_revision FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return revision, err
}

// SetRenewal checks the previewed revision and records one durable future.
// Replaying a key returns its original revision even after later changes.
func (b *BillingRepository) SetRenewal(ctx context.Context, key string, expected int64, renew bool, nowMs int64) (int64, error) {
	var result int64
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		var priorExpected, priorResult int64
		var priorRenew int
		err := conn.QueryRowContext(ctx, `SELECT revision,renew,result_revision FROM billing_future_mutations WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&priorExpected, &priorRenew, &priorResult)
		if err == nil {
			if priorExpected != expected || (priorRenew != 0) != renew {
				return ErrBillingMutationConflict
			}
			result = priorResult
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var sub, interval string
		var capacity int
		var end, revision int64
		if err := conn.QueryRowContext(ctx, `SELECT coalesce(subscription_id,''),coalesce(interval,''),capacity,coalesce(period_end_ms,0),future_revision FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&sub, &interval, &capacity, &end, &revision); errors.Is(err, sql.ErrNoRows) {
			return ErrBillingFutureUnavailable
		} else if err != nil {
			return err
		}
		if sub == "" || capacity == 0 || end <= nowMs {
			return ErrBillingFutureUnavailable
		}
		if revision != expected {
			return ErrBillingFutureChanged
		}
		var quantity int64 = int64((capacity + 1) / 2)
		var futureInterval = interval
		err = conn.QueryRowContext(ctx, `SELECT quantity,interval FROM billing_futures WHERE user_id=?`, b.userID).Scan(&quantity, &futureInterval)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		result = revision + 1
		if renew && quantity == int64((capacity+1)/2) && futureInterval == interval {
			if _, err := conn.ExecContext(ctx, `DELETE FROM billing_futures WHERE user_id=?`, b.userID); err != nil {
				return err
			}
		} else {
			if _, err := conn.ExecContext(ctx, `INSERT INTO billing_futures(user_id,subscription_id,quantity,interval,renew,effective_at_ms) VALUES(?,?,?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET subscription_id=excluded.subscription_id,quantity=excluded.quantity,interval=excluded.interval,renew=excluded.renew,effective_at_ms=excluded.effective_at_ms`, b.userID, sub, quantity, futureInterval, renew, end); err != nil {
				return err
			}
		}
		if _, err := conn.ExecContext(ctx, `UPDATE billing_accounts SET future_revision=? WHERE user_id=?`, result, b.userID); err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, `INSERT INTO billing_future_mutations(user_id,mutation_key,revision,renew,result_revision) VALUES(?,?,?,?,?)`, b.userID, key, expected, renew, result)
		return err
	})
	return result, err
}

// SetFutureInterval edits the same next-period choice as SetRenewal. The
// conditional revision also protects an existing quantity and renewal choice.
func (b *BillingRepository) SetFutureInterval(ctx context.Context, key string, expected int64, interval billing.Interval, nowMs int64) (int64, error) {
	if _, err := billing.ParsePlan(1, string(interval)); err != nil {
		return 0, err
	}
	var result int64
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		var priorExpected, priorResult int64
		var priorInterval string
		err := conn.QueryRowContext(ctx, `SELECT revision,interval,result_revision FROM billing_interval_mutations WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&priorExpected, &priorInterval, &priorResult)
		if err == nil {
			if priorExpected != expected || priorInterval != string(interval) {
				return ErrBillingMutationConflict
			}
			result = priorResult
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var sub, currentInterval string
		var capacity int
		var end, revision int64
		if err := conn.QueryRowContext(ctx, `SELECT coalesce(subscription_id,''),coalesce(interval,''),capacity,coalesce(period_end_ms,0),future_revision FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&sub, &currentInterval, &capacity, &end, &revision); errors.Is(err, sql.ErrNoRows) {
			return ErrBillingFutureUnavailable
		} else if err != nil {
			return err
		}
		if sub == "" || capacity == 0 || end <= nowMs {
			return ErrBillingFutureUnavailable
		}
		if revision != expected {
			return ErrBillingFutureChanged
		}
		quantity := int64((capacity + 1) / 2)
		renew := true
		var storedRenew int
		err = conn.QueryRowContext(ctx, `SELECT quantity,renew FROM billing_futures WHERE user_id=? AND subscription_id=?`, b.userID, sub).Scan(&quantity, &storedRenew)
		if err == nil {
			renew = storedRenew != 0
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		result = revision + 1
		if renew && quantity == int64((capacity+1)/2) && string(interval) == currentInterval {
			if _, err := conn.ExecContext(ctx, `DELETE FROM billing_futures WHERE user_id=?`, b.userID); err != nil {
				return err
			}
		} else {
			if _, err := conn.ExecContext(ctx, `INSERT INTO billing_futures(user_id,subscription_id,quantity,interval,renew,effective_at_ms) VALUES(?,?,?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET subscription_id=excluded.subscription_id,quantity=excluded.quantity,interval=excluded.interval,renew=excluded.renew,effective_at_ms=excluded.effective_at_ms`, b.userID, sub, quantity, interval, renew, end); err != nil {
				return err
			}
		}
		if _, err := conn.ExecContext(ctx, `UPDATE billing_accounts SET future_revision=? WHERE user_id=?`, result, b.userID); err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, `INSERT INTO billing_interval_mutations(user_id,mutation_key,revision,interval,result_revision) VALUES(?,?,?,?,?)`, b.userID, key, expected, interval, result)
		return err
	})
	return result, err
}
