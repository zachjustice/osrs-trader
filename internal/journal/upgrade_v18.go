package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// upgradeV17ToV18 adds plugin_refresh_recoveries (issue #233, ADR 0012).
// Rotations committed before the upgrade have no recovery result, so a
// retry of one is treated like a retry whose window has ended: it revokes
// that family and the Plugin reconnects once. The statements are frozen at
// version 18.
func upgradeV17ToV18(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	for _, stmt := range []string{
		`CREATE UNIQUE INDEX plugin_refresh_tokens_owner_hash
    ON plugin_refresh_tokens (user_id, token_hash)`,
		`CREATE TABLE plugin_refresh_recoveries (
    consumed_hash        TEXT NOT NULL PRIMARY KEY,
    user_id              TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    session_id           TEXT NOT NULL,
    successor_hash       TEXT NOT NULL UNIQUE,
    access_expires_at_ms INTEGER NOT NULL CHECK (access_expires_at_ms >= 0),
    created_at_ms        INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms        INTEGER NOT NULL CHECK (expires_at_ms > created_at_ms),
    key_version          INTEGER NOT NULL CHECK (key_version > 0),
    key_check            TEXT NOT NULL,
    ciphertext           BLOB NOT NULL,
    FOREIGN KEY (user_id, session_id) REFERENCES plugin_sessions (user_id, session_id) ON DELETE CASCADE,
    FOREIGN KEY (user_id, consumed_hash) REFERENCES plugin_refresh_tokens (user_id, token_hash) ON DELETE CASCADE,
    FOREIGN KEY (user_id, successor_hash) REFERENCES plugin_refresh_tokens (user_id, token_hash) ON DELETE CASCADE
)`,
		`CREATE INDEX plugin_refresh_recoveries_expiry
    ON plugin_refresh_recoveries (expires_at_ms)`,
		`CREATE INDEX plugin_refresh_recoveries_session
    ON plugin_refresh_recoveries (user_id, session_id)`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("add plugin refresh recoveries: %w", err)
		}
	}
	return nil
}
