package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// upgradeV16ToV17 adds plugin_refresh_tokens (issue #232, ADR 0012). Existing
// Plugin sessions get no refresh row: they were issued without a refresh
// credential and end at their stored deadline, so an upgraded Plugin keeps
// its one Browser approval. The statements are frozen at version 17.
func upgradeV16ToV17(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	for _, stmt := range []string{
		`CREATE TABLE plugin_refresh_tokens (
    token_hash            TEXT NOT NULL PRIMARY KEY,
    user_id               TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    session_id            TEXT NOT NULL,
    created_at_ms         INTEGER NOT NULL CHECK (created_at_ms >= 0),
    consumed_at_ms        INTEGER CHECK (consumed_at_ms IS NULL OR consumed_at_ms >= 0),
    consumed_request_hash TEXT,
    CHECK ((consumed_at_ms IS NULL) = (consumed_request_hash IS NULL)),
    FOREIGN KEY (user_id, session_id) REFERENCES plugin_sessions (user_id, session_id) ON DELETE CASCADE
)`,
		`CREATE UNIQUE INDEX plugin_refresh_tokens_one_live
    ON plugin_refresh_tokens (session_id) WHERE consumed_at_ms IS NULL`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("add plugin refresh tokens: %w", err)
		}
	}
	return nil
}
