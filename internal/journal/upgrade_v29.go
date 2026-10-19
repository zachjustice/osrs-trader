package journal

import (
	"context"
	"database/sql"
)

func upgradeV28ToV29(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `ALTER TABLE billing_increases ADD COLUMN proration_date INTEGER NOT NULL DEFAULT 0;
UPDATE billing_increases SET proration_date=created_at_ms/1000 WHERE proration_date=0;`)
	return err
}
