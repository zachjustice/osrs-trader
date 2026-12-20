package journal

import (
	"context"
	"database/sql"
)

// The triggers check only later writes, so a pending Account already holding
// a verification time would keep it. Every gate refused it as pending
// anyway, so clearing the time keeps what it could reach, and it can still
// verify.
func upgradeV48ToV49(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	if _, err := conn.ExecContext(ctx, `UPDATE users SET email_verified_at_ms = NULL
		WHERE status = 'pending' AND email_verified_at_ms IS NOT NULL`); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, pendingUnverifiedInvariant)
	return err
}
