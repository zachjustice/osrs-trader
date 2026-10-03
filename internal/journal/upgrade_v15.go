package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/zachjustice/osrs-trader/internal/preferences"
)

// upgradeV14ToV15 adds user_preferences (issue #139) and gives every existing
// Account its version-1 row, so a missing row afterwards is an integrity error
// rather than a case a reader has to handle. The DDL and INSERT below are
// frozen at version 15: do not edit them to follow later schema changes; add a
// new step.
//
// The rows are copies of the template Open was given (WithOperatorConfig in
// every command that has a configuration, preferences.FallbackTemplate
// otherwise), stamped with the upgrade's own time.
func upgradeV14ToV15(ctx context.Context, conn *sql.Conn, env upgradeEnv) error {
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

	t := env.prefTemplate
	if err := preferences.ValidateStored(t); err != nil {
		return fmt.Errorf("default preferences: %w", err)
	}
	blacklist, err := json.Marshal(t.BlacklistIDs)
	if err != nil {
		return err
	}
	display, err := json.Marshal(t.Display)
	if err != nil {
		return err
	}
	notifications, err := json.Marshal(t.Notifications)
	if err != nil {
		return err
	}
	// One statement over users, so every existing Account -- whatever its
	// status -- gets exactly one row and none is missed between a list and
	// its inserts.
	if _, err := conn.ExecContext(ctx, `INSERT INTO user_preferences
		(user_id, version, default_horizon_minutes, members, blacklist_ids_json,
		 min_profit_per_slot, min_net_margin, display_json, notifications_json, updated_at_ms)
		SELECT user_id, 1, ?, ?, ?, ?, ?, ?, ?, ? FROM users`,
		t.DefaultHorizonMinutes, boolInt(t.Members), string(blacklist),
		t.MinProfitPerSlot, t.MinNetMargin, string(display), string(notifications),
		upgradeClock().UnixMilli()); err != nil {
		return fmt.Errorf("default preferences: %w", err)
	}
	return nil
}
