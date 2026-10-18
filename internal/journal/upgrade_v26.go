package journal

import (
	"context"
	"database/sql"
)

func upgradeV25ToV26(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, billingSchema)
	return err
}
