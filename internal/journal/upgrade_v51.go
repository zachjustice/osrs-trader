package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// Approve, Deny and ExchangeCode each check their window in the same UPDATE
// that records the transition, so no stored row should break the timing
// invariant. A row that does has no faithful repair, so the upgrade refuses
// it and leaves the journal at v50 for the operator to fix.
func upgradeV50ToV51(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	var invalid int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM plugin_authorizations
		WHERE decided_at_ms >= request_expires_at_ms OR consumed_at_ms >= code_expires_at_ms`).Scan(&invalid); err != nil {
		return err
	}
	if invalid > 0 {
		return fmt.Errorf("journal: %d plugin_authorizations rows were decided or consumed outside their window", invalid)
	}
	_, err := conn.ExecContext(ctx, pluginAuthorizationTimingInvariant)
	return err
}
