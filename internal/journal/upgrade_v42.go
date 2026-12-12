package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// The triggers check only later writes. An expired grace that still holds
// capacity, or has lost its deadline, has no faithful repair -- its slots
// may already be open -- so the upgrade refuses it and leaves the journal at
// v41 for the operator to fix.
func upgradeV41ToV42(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	var invalid int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM billing_accounts
		WHERE grace_expired_at_ms IS NOT NULL AND (capacity > 0 OR grace_deadline_ms IS NULL)`).Scan(&invalid); err != nil {
		return err
	}
	if invalid > 0 {
		return fmt.Errorf("journal: %d billing_accounts rows have an expired grace with capacity or no deadline", invalid)
	}
	_, err := conn.ExecContext(ctx, billingGraceInvariant)
	return err
}
