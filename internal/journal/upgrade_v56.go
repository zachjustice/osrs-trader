package journal

import (
	"context"
	"database/sql"
)

// Older Recommendations have no evidence of their commit-time assignment.
// Keep their recorded response for history but require a fresh key for advice.
func upgradeV55ToV56(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `ALTER TABLE recommendations ADD COLUMN served_assignment_id TEXT CHECK (served_assignment_id IS NULL OR request_key IS NOT NULL)`)
	return err
}
