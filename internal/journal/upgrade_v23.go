package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// upgradeV22ToV23 adds pending Character connections. No detection before
// this version opened one, so the step only creates the table. The statements
// are frozen at version 23.
func upgradeV22ToV23(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	for _, stmt := range []string{
		`CREATE TABLE character_connections (
    handle_digest   TEXT NOT NULL PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    account_hash    INTEGER NOT NULL CHECK (account_hash <> -1),
    display_name    TEXT CHECK (display_name IS NULL OR length(display_name) BETWEEN 1 AND 64),
    membership      TEXT NOT NULL CHECK (membership IN ('member', 'f2p', 'unknown')),
    created_at_ms   INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms   INTEGER NOT NULL CHECK (expires_at_ms > created_at_ms),
    confirmed_at_ms INTEGER CHECK (confirmed_at_ms IS NULL OR confirmed_at_ms >= created_at_ms),
    character_id    TEXT,
    outcome         TEXT CHECK (outcome IN ('assigned', 'inactive')),
    CHECK ((confirmed_at_ms IS NULL) = (character_id IS NULL) AND (confirmed_at_ms IS NULL) = (outcome IS NULL)),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id)
)`,
		`CREATE INDEX character_connections_by_expiry
    ON character_connections (user_id, expires_at_ms)`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("add character connections: %w", err)
		}
	}
	return nil
}
