package journal

import (
	"context"
	"database/sql"
)

func upgradeV54ToV55(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `ALTER TABLE billing_purchases ADD COLUMN context_digest TEXT NOT NULL DEFAULT ''`)
	return err
}
