package journal

import (
	"context"
	"database/sql"
)

// Every Account that exists before test Accounts did was registered by a
// person, so the column's default marks all of them live.
func upgradeV35ToV36(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `ALTER TABLE users ADD COLUMN live_mode INTEGER NOT NULL DEFAULT 1 CHECK (live_mode IN (0, 1))`)
	return err
}
