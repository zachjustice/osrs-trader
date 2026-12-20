package journal

import (
	"context"
	"database/sql"
)

func upgradeV53ToV54(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, billingContextExpiryIndex)
	return err
}
