package journal

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/billing"
)

type BillingIncrease struct {
	ID, MutationKey, TargetCharacterID, SubscriptionID, InvoiceID, Status string
	Characters                                                            int
	CreatedAtMs, ProrationDate                                            int64
	TargetState                                                           IncreaseTargetState
}

// reserveBillingMutation refuses a new Checkout or increase while either is
// pending: the Account holds one reservation until reconciliation settles
// it. Callers hold an immediate transaction and check replays first.
func reserveBillingMutation(ctx context.Context, conn *sql.Conn, userID auth.UserID) error {
	var pending bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM billing_purchases WHERE user_id=?1 AND status='pending') OR EXISTS(SELECT 1 FROM billing_increases WHERE user_id=?1 AND status='pending')`, userID).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return ErrBillingPurchasePending
	}
	return nil
}

// retiredSubscription is a Subscription absent from an observation that
// lists every unended one.
func retiredSubscription(d billing.Decision, subscriptionID string) bool {
	if d.Current != nil && d.Current.SubscriptionID == subscriptionID {
		return false
	}
	return !slices.Contains(d.Duplicates, subscriptionID)
}

// IncreaseTargetState is the disposition of an increase's target Character.
// A target is open while its increase waits for payment and, once paid, until
// its Subscription has the capacity to assign it.
type IncreaseTargetState string

const (
	IncreaseTargetOpen       IncreaseTargetState = "open"
	IncreaseTargetAssigned   IncreaseTargetState = "assigned"
	IncreaseTargetSuperseded IncreaseTargetState = "superseded"
	IncreaseTargetRetired    IncreaseTargetState = "retired"
)

func (b *BillingRepository) StartIncrease(ctx context.Context, key string, characters int, target string, prorationDate, nowMs int64) (BillingIncrease, error) {
	var out BillingIncrease
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, `SELECT increase_id,mutation_key,characters,coalesce(target_character_id,''),subscription_id,invoice_id,status,created_at_ms,proration_date,target_state FROM billing_increases WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&out.ID, &out.MutationKey, &out.Characters, &out.TargetCharacterID, &out.SubscriptionID, &out.InvoiceID, &out.Status, &out.CreatedAtMs, &out.ProrationDate, &out.TargetState)
		if err == nil {
			if out.Characters != characters || out.TargetCharacterID != target || out.ProrationDate != prorationDate {
				return ErrBillingMutationConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var sub string
		var capacity int
		var overdue bool
		if err := conn.QueryRowContext(ctx, `SELECT coalesce(subscription_id,''),capacity,grace_deadline_ms IS NOT NULL FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&sub, &capacity, &overdue); err != nil {
			return err
		}
		if overdue {
			return ErrBillingPaymentOverdue
		}
		if sub == "" || capacity == 0 || characters <= capacity {
			return ErrBillingAlreadyPaid
		}
		if prorationDate <= 0 || prorationDate*1000 > nowMs+60_000 || prorationDate*1000 < nowMs-10*60_000 {
			return ErrBillingProrationDate
		}
		if err := reserveBillingMutation(ctx, conn, b.userID); err != nil {
			return err
		}
		if target != "" {
			var owns int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM characters WHERE user_id=? AND character_id=?`, b.userID, target).Scan(&owns); err != nil {
				return err
			}
			if owns == 0 {
				return ErrCharacterNotFound
			}
			var active int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM character_assignments WHERE user_id=? AND character_id=? AND ended_at_ms IS NULL`, b.userID, target).Scan(&active); err != nil {
				return err
			}
			if active != 0 {
				return ErrBillingTargetAssigned
			}
		}
		id, err := uuid.NewRandom()
		if err != nil {
			return err
		}
		out = BillingIncrease{ID: id.String(), MutationKey: key, Characters: characters, TargetCharacterID: target, SubscriptionID: sub, Status: "pending", CreatedAtMs: nowMs, ProrationDate: prorationDate, TargetState: IncreaseTargetOpen}
		_, err = conn.ExecContext(ctx, `INSERT INTO billing_increases(increase_id,user_id,mutation_key,characters,target_character_id,subscription_id,status,created_at_ms,proration_date) VALUES(?,?,?,?,?,?,'pending',?,?)`, out.ID, b.userID, key, characters, nullable(target), sub, nowMs, prorationDate)
		return err
	})
	return out, err
}

func (b *BillingRepository) Increases(ctx context.Context) ([]BillingIncrease, error) {
	rows, err := b.db.QueryContext(ctx, `SELECT increase_id,mutation_key,characters,coalesce(target_character_id,''),subscription_id,invoice_id,status,created_at_ms,proration_date,target_state FROM billing_increases WHERE user_id=? ORDER BY created_at_ms,increase_id`, b.userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BillingIncrease
	for rows.Next() {
		var x BillingIncrease
		if err := rows.Scan(&x.ID, &x.MutationKey, &x.Characters, &x.TargetCharacterID, &x.SubscriptionID, &x.InvoiceID, &x.Status, &x.CreatedAtMs, &x.ProrationDate, &x.TargetState); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// SetIncreaseInvoice also invalidates in-flight reconciliations: a Stripe
// read taken before the update lacks its pending quantity and would otherwise
// look like the update had expired.
func (b *BillingRepository) SetIncreaseInvoice(ctx context.Context, id, invoiceID string) error {
	return withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `UPDATE billing_increases SET invoice_id=? WHERE user_id=? AND increase_id=? AND status='pending' AND invoice_id=''`, invoiceID, b.userID, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		_, err = conn.ExecContext(ctx, `UPDATE billing_accounts SET reconciliation_seq=reconciliation_seq+1 WHERE user_id=?`, b.userID)
		return err
	})
}

// FailUnsentIncrease releases an intent only while no invoice was recorded.
// Incrementing the sequence prevents an earlier Stripe read from committing
// a stale observation after this transition.
func (b *BillingRepository) FailUnsentIncrease(ctx context.Context, id string) error {
	return withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `UPDATE billing_increases SET status='failed_unsent' WHERE user_id=? AND increase_id=? AND status='pending' AND invoice_id=''`, b.userID, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		_, err = conn.ExecContext(ctx, `UPDATE billing_accounts SET reconciliation_seq=reconciliation_seq+1 WHERE user_id=?`, b.userID)
		return err
	})
}
