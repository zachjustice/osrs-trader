package journal

import (
	"context"
	"database/sql"
	"fmt"
)

func upgradeV36ToV37(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	if _, err := conn.ExecContext(ctx, `DROP TABLE user_preferences`); err != nil {
		return fmt.Errorf("drop user_preferences: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `ALTER TABLE recommendations DROP COLUMN preferences_version`); err != nil {
		return fmt.Errorf("drop recommendations.preferences_version: %w", err)
	}
	return nil
}
