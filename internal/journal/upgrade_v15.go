package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// upgradeV14ToV15 creates the historical table used by the v22 upgrade.
// Accounts crossing v15 now have no saved membership to infer at v22.
func upgradeV14ToV15(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	if _, err := conn.ExecContext(ctx, `CREATE TABLE user_preferences (
    user_id                 TEXT NOT NULL PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
    version                 INTEGER NOT NULL CHECK (version >= 1),
    default_horizon_minutes INTEGER NOT NULL CHECK (default_horizon_minutes > 0),
    members                 INTEGER NOT NULL CHECK (members IN (0, 1)),
    blacklist_ids_json      TEXT NOT NULL CHECK (json_valid(blacklist_ids_json)),
    min_profit_per_slot     INTEGER NOT NULL CHECK (min_profit_per_slot BETWEEN 0 AND 2147483647),
    min_net_margin          REAL NOT NULL CHECK (min_net_margin BETWEEN 0 AND 1),
    display_json            TEXT NOT NULL CHECK (json_valid(display_json)),
    notifications_json      TEXT NOT NULL CHECK (json_valid(notifications_json)),
    updated_at_ms           INTEGER NOT NULL CHECK (updated_at_ms >= 0)
)`); err != nil {
		return fmt.Errorf("create user_preferences: %w", err)
	}
	return nil
}
