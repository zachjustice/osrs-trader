package journal

import (
	"context"
	"database/sql"
)

func upgradeV33ToV34(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `ALTER TABLE billing_accounts ADD COLUMN grace_period_end_ms INTEGER;
ALTER TABLE billing_accounts ADD COLUMN grace_deadline_ms INTEGER;
ALTER TABLE billing_accounts ADD COLUMN grace_expired_at_ms INTEGER;
ALTER TABLE billing_accounts ADD COLUMN restored_at_ms INTEGER;
ALTER TABLE billing_accounts ADD COLUMN restored_character_ids TEXT NOT NULL DEFAULT '[]';`+billingGraceSchema)
	return err
}
