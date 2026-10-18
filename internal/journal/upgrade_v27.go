package journal

import (
	"context"
	"database/sql"
)

func upgradeV26ToV27(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	for _, statement := range []string{
		`ALTER TABLE billing_accounts ADD COLUMN stripe_period_end_ms INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE billing_accounts ADD COLUMN stripe_invoice_created INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE billing_accounts ADD COLUMN stripe_invoice_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE billing_accounts ADD COLUMN stripe_stage INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE billing_purchases ADD COLUMN checkout_origin TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE billing_purchases ADD COLUMN checkout_expires_at_ms INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE billing_purchases ADD COLUMN target_superseded INTEGER NOT NULL DEFAULT 0`,
		`UPDATE billing_purchases SET checkout_expires_at_ms=created_at_ms+40*60*1000`,
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
