package journal

import (
	"context"
	"database/sql"
)

// Existing actions have already passed through the old delivery path. Its
// definite refusals were expired, so the remaining rows are treated as accepted.
func upgradeV45ToV46(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `ALTER TABLE account_actions
        ADD COLUMN delivery_state TEXT NOT NULL DEFAULT 'accepted'
        CHECK (delivery_state IN ('pending', 'accepted', 'refused'))`)
	return err
}
