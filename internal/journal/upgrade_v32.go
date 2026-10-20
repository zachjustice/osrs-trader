package journal

import (
	"context"
	"database/sql"
)

func upgradeV31ToV32(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `ALTER TABLE billing_reduction_mutations ADD COLUMN result_json TEXT NOT NULL DEFAULT ''`)
	return err
}
