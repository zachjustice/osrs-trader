package journal

import (
	"context"
	"database/sql"
	"errors"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// A Cancellation obligation outlives the Account it came from. It
// holds only the Stripe Customer and Subscription references, no user_id, so
// erasing the Account cannot cascade it away and it identifies nobody once
// the Account is gone. keep_until_ms is the latest expiry of a Checkout
// Session that was open at deletion: until then Stripe could still create a
// Subscription, so an earlier clean answer does not settle the obligation.
const billingCancellationSchema = `
CREATE TABLE billing_cancellations (
 customer_id TEXT PRIMARY KEY,
 subscription_id TEXT,
 retained_at_ms INTEGER NOT NULL,
 keep_until_ms INTEGER NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0,
 next_attempt_at_ms INTEGER NOT NULL
);
`

// BillingCancellation is one retained obligation to stop a deleted Account's
// recurring charges. Attempts counts the Stripe attempts begun.
type BillingCancellation struct {
	CustomerID, SubscriptionID string
	Attempts                   int
}

// BillingCancellationAttempt is one claimed Stripe attempt. Attempts is its
// number and StartedAtMs is when it began, the time its answer describes.
type BillingCancellationAttempt struct {
	BillingCancellation
	StartedAtMs int64
}

// BillingCancellationRetryMs is the wait after the attempts-th
// cancellation attempt fails: doubling from a minute, capped at an hour so an outage that
// ends is noticed within the hour.
func BillingCancellationRetryMs(attempts int) int64 {
	const minute, hour = int64(60_000), int64(3_600_000)
	wait := minute
	for i := 1; i < attempts && wait < hour; i++ {
		wait *= 2
	}
	return min(wait, hour)
}

// EndAccessForDeletion is the billing deletion boundary. In one transaction
// it disables the Account, ends every credential, ends paid access and
// replaces the live billing association with a cancellation obligation.
// Cancelling in Stripe happens afterwards, outside the transaction; repeating
// the boundary changes nothing.
//
// Erasure (EraseAccount) calls retainBillingCancellation in its own
// transaction instead, before removing any billing row.
func (b *BillingRepository) EndAccessForDeletion(ctx context.Context, nowMs int64) error {
	return withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, `UPDATE users SET status='disabled',updated_at_ms=? WHERE user_id=? AND status!='disabled'`, nowMs, b.userID); err != nil {
			return err
		}
		if _, err := revokeAccountAccess(ctx, conn, b.userID, nowMs); err != nil {
			return err
		}
		return retainBillingCancellation(ctx, conn, b.userID, nowMs)
	})
}

// retainBillingCancellation runs on the caller's deletion transaction. The
// obligation is written before the billing rows it is read from are removed,
// so no commit can lose the only record of a chargeable Subscription.
// Removing billing_accounts also removes the Customer mapping, so late
// reconciliations and signed events find no Account to grant access to.
func retainBillingCancellation(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) error {
	var customerID, subscriptionID sql.NullString
	err := conn.QueryRowContext(ctx, `SELECT customer_id,subscription_id FROM billing_accounts WHERE user_id=?`, userID).Scan(&customerID, &subscriptionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if customerID.Valid {
		var keepUntil int64
		if err := conn.QueryRowContext(ctx, `SELECT max(?,coalesce(max(checkout_expires_at_ms),0)) FROM billing_purchases WHERE user_id=? AND status='pending'`, nowMs, userID).Scan(&keepUntil); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO billing_cancellations(customer_id,subscription_id,retained_at_ms,keep_until_ms,next_attempt_at_ms) VALUES(?,?,?,?,?) ON CONFLICT(customer_id) DO NOTHING`, customerID, subscriptionID, nowMs, keepUntil, nowMs); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM billing_events WHERE customer_id=?`, customerID); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, `UPDATE character_assignments SET ended_at_ms=? WHERE user_id=? AND ended_at_ms IS NULL AND slot_id IN (SELECT slot_id FROM character_slots WHERE user_id=? AND kind='purchased')`, nowMs, userID, userID); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `UPDATE character_slots SET retired_at_ms=? WHERE user_id=? AND kind='purchased' AND retired_at_ms IS NULL`, nowMs, userID); err != nil {
		return err
	}
	for _, table := range []string{"billing_grace_assignments", "billing_futures", "billing_reduction_mutations", "billing_future_mutations", "billing_interval_mutations", "billing_increases", "billing_purchases", "billing_accounts"} {
		if _, err := conn.ExecContext(ctx, `DELETE FROM `+table+` WHERE user_id=?`, userID); err != nil {
			return err
		}
	}
	return nil
}

// BillingCancellationsDue lists obligations whose next attempt has come.
func (j *Journal) BillingCancellationsDue(ctx context.Context, nowMs int64) ([]BillingCancellation, error) {
	rows, err := j.db.QueryContext(ctx, `SELECT customer_id,coalesce(subscription_id,''),attempts FROM billing_cancellations WHERE next_attempt_at_ms<=? ORDER BY next_attempt_at_ms,customer_id`, nowMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var due []BillingCancellation
	for rows.Next() {
		var c BillingCancellation
		if err := rows.Scan(&c.CustomerID, &c.SubscriptionID, &c.Attempts); err != nil {
			return nil, err
		}
		due = append(due, c)
	}
	return due, rows.Err()
}

// BillingCancellationFor is the unsettled obligation for customerID, if a
// deleted Account left one.
func (j *Journal) BillingCancellationFor(ctx context.Context, customerID string) (BillingCancellation, bool, error) {
	c := BillingCancellation{CustomerID: customerID}
	err := j.db.QueryRowContext(ctx, `SELECT coalesce(subscription_id,''),attempts FROM billing_cancellations WHERE customer_id=?`, customerID).Scan(&c.SubscriptionID, &c.Attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	return c, err == nil, err
}

// ClaimDueBillingCancellation claims a due snapshot before calling Stripe.
// A stale listing cannot replace another attempt's lease or retry schedule.
func (j *Journal) ClaimDueBillingCancellation(ctx context.Context, observed BillingCancellation, nowMs int64) (BillingCancellationAttempt, bool, error) {
	return j.claimBillingCancellation(ctx, observed, nowMs, true)
}

// ClaimEventBillingCancellation lets a signed event bring a retry forward.
// It still requires the event handler's observed attempt to be current.
func (j *Journal) ClaimEventBillingCancellation(ctx context.Context, observed BillingCancellation, nowMs int64) (BillingCancellationAttempt, bool, error) {
	return j.claimBillingCancellation(ctx, observed, nowMs, false)
}

func (j *Journal) claimBillingCancellation(ctx context.Context, observed BillingCancellation, nowMs int64, requireDue bool) (BillingCancellationAttempt, bool, error) {
	a := BillingCancellationAttempt{BillingCancellation: observed, StartedAtMs: nowMs}
	claimed := false
	err := withImmediateTx(ctx, j.db, func(ctx context.Context, conn *sql.Conn) error {
		query := `UPDATE billing_cancellations SET attempts=attempts+1,next_attempt_at_ms=? WHERE customer_id=? AND attempts=?`
		args := []any{nowMs + BillingCancellationRetryMs(observed.Attempts+1), observed.CustomerID, observed.Attempts}
		if requireDue {
			query += ` AND next_attempt_at_ms<=?`
			args = append(args, nowMs)
		}
		res, err := conn.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		claimed = true
		a.Attempts++
		return conn.QueryRowContext(ctx, `SELECT coalesce(subscription_id,'') FROM billing_cancellations WHERE customer_id=?`, observed.CustomerID).Scan(&a.SubscriptionID)
	})
	return a, claimed && err == nil, err
}

// DeferBillingCancellation records that attempt a failed at nowMs and
// schedules the next. A superseded attempt changes nothing.
func (j *Journal) DeferBillingCancellation(ctx context.Context, a BillingCancellationAttempt, nowMs int64) error {
	_, err := j.db.ExecContext(ctx, `UPDATE billing_cancellations SET next_attempt_at_ms=? WHERE customer_id=? AND attempts=?`, nowMs+BillingCancellationRetryMs(a.Attempts), a.CustomerID, a.Attempts)
	return err
}

// ConfirmBillingCancellation settles an obligation once Stripe has shown
// nothing left to charge to attempt a. Stripe's answer is only as fresh as
// the attempt's start, so an attempt begun before the open Checkouts expire
// only reschedules the obligation for their expiry and reports false, even
// if it finished after. A superseded attempt changes nothing.
func (j *Journal) ConfirmBillingCancellation(ctx context.Context, a BillingCancellationAttempt) (bool, error) {
	confirmed := false
	err := withImmediateTx(ctx, j.db, func(ctx context.Context, conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `DELETE FROM billing_cancellations WHERE customer_id=? AND attempts=? AND keep_until_ms<=?`, a.CustomerID, a.Attempts, a.StartedAtMs)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 0 {
			confirmed = true
			return nil
		}
		_, err = conn.ExecContext(ctx, `UPDATE billing_cancellations SET next_attempt_at_ms=keep_until_ms WHERE customer_id=? AND attempts=?`, a.CustomerID, a.Attempts)
		return err
	})
	return confirmed, err
}
