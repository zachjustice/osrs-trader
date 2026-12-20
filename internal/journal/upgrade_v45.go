package journal

import (
	"context"
	"database/sql"
)

// Supersession now records its replacement instead of collapsing the expiry.
// Rows an older binary superseded already carry a collapsed expiry, so they
// stay dead without a marker.
func upgradeV44ToV45(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `ALTER TABLE account_actions
    ADD COLUMN superseded_by_action_id TEXT CHECK (superseded_by_action_id <> action_id)`)
	return err
}
