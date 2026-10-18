package journal

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
)

type BillingIncrease struct {
	ID, MutationKey, TargetCharacterID, SubscriptionID, InvoiceID, Status string
	Characters                                                            int
	CreatedAtMs                                                           int64
	TargetSuperseded                                                      bool
}

func (b *BillingRepository) StartIncrease(ctx context.Context, key string, characters int, target string, nowMs int64) (BillingIncrease, error) {
	var out BillingIncrease
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		var superseded int
		err := conn.QueryRowContext(ctx, `SELECT increase_id,mutation_key,characters,coalesce(target_character_id,''),subscription_id,invoice_id,status,created_at_ms,target_superseded FROM billing_increases WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&out.ID, &out.MutationKey, &out.Characters, &out.TargetCharacterID, &out.SubscriptionID, &out.InvoiceID, &out.Status, &out.CreatedAtMs, &superseded)
		if err == nil {
			out.TargetSuperseded = superseded != 0
			if out.Characters != characters || out.TargetCharacterID != target {
				return ErrBillingMutationConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var sub string
		var capacity int
		if err := conn.QueryRowContext(ctx, `SELECT coalesce(subscription_id,''),capacity FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&sub, &capacity); err != nil {
			return err
		}
		if sub == "" || capacity == 0 || characters <= capacity {
			return ErrBillingAlreadyPaid
		}
		var pending int
		if err := conn.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM billing_increases WHERE user_id=? AND status='pending')+(SELECT count(*) FROM billing_purchases WHERE user_id=? AND status='pending')`, b.userID, b.userID).Scan(&pending); err != nil {
			return err
		}
		if pending > 0 {
			return ErrBillingPurchasePending
		}
		if target != "" {
			var owns int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM characters WHERE user_id=? AND character_id=?`, b.userID, target).Scan(&owns); err != nil {
				return err
			}
			if owns == 0 {
				return ErrCharacterNotFound
			}
		}
		id, err := uuid.NewRandom()
		if err != nil {
			return err
		}
		out = BillingIncrease{ID: id.String(), MutationKey: key, Characters: characters, TargetCharacterID: target, SubscriptionID: sub, Status: "pending", CreatedAtMs: nowMs}
		_, err = conn.ExecContext(ctx, `INSERT INTO billing_increases(increase_id,user_id,mutation_key,characters,target_character_id,subscription_id,status,created_at_ms) VALUES(?,?,?,?,?,?,'pending',?)`, out.ID, b.userID, key, characters, nullable(target), sub, nowMs)
		return err
	})
	return out, err
}

func (b *BillingRepository) Increases(ctx context.Context) ([]BillingIncrease, error) {
	rows, err := b.db.QueryContext(ctx, `SELECT increase_id,mutation_key,characters,coalesce(target_character_id,''),subscription_id,invoice_id,status,created_at_ms,target_superseded FROM billing_increases WHERE user_id=? ORDER BY created_at_ms,increase_id`, b.userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BillingIncrease
	for rows.Next() {
		var x BillingIncrease
		var s int
		if err := rows.Scan(&x.ID, &x.MutationKey, &x.Characters, &x.TargetCharacterID, &x.SubscriptionID, &x.InvoiceID, &x.Status, &x.CreatedAtMs, &s); err != nil {
			return nil, err
		}
		x.TargetSuperseded = s != 0
		out = append(out, x)
	}
	return out, rows.Err()
}

func (b *BillingRepository) SetIncreaseInvoice(ctx context.Context, id, invoiceID string) error {
	_, err := b.db.ExecContext(ctx, `UPDATE billing_increases SET invoice_id=? WHERE user_id=? AND increase_id=? AND status='pending' AND (invoice_id='' OR invoice_id=?)`, invoiceID, b.userID, id, invoiceID)
	return err
}
