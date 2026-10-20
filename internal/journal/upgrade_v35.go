package journal

import (
	"context"
	"database/sql"
)

func upgradeV34ToV35(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, billingCancellationSchema)
	return err
}
