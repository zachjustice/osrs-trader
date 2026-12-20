package journal

import (
	"context"
	"database/sql"
)

// SQLite cannot change a foreign key in place, so the recovery table is
// rebuilt with keys scoped to its session. A row naming another session's
// credential could never be recovered (the read joins on its own session),
// so it is dropped rather than carried into the stricter table.
func upgradeV51ToV52(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `DROP INDEX plugin_refresh_tokens_owner_hash;
CREATE UNIQUE INDEX plugin_refresh_tokens_family_hash
    ON plugin_refresh_tokens (user_id, session_id, token_hash);
ALTER TABLE plugin_refresh_recoveries RENAME TO plugin_refresh_recoveries_old;
DROP INDEX plugin_refresh_recoveries_expiry;
DROP INDEX plugin_refresh_recoveries_session;
`+pluginRecoverySchema+`
INSERT INTO plugin_refresh_recoveries
    (consumed_hash, user_id, session_id, successor_hash, access_expires_at_ms, created_at_ms, expires_at_ms, key_version, key_check, ciphertext)
SELECT rec.consumed_hash, rec.user_id, rec.session_id, rec.successor_hash, rec.access_expires_at_ms,
    rec.created_at_ms, rec.expires_at_ms, rec.key_version, rec.key_check, rec.ciphertext
FROM plugin_refresh_recoveries_old rec
JOIN plugin_refresh_tokens c ON c.token_hash = rec.consumed_hash
    AND c.user_id = rec.user_id AND c.session_id = rec.session_id
JOIN plugin_refresh_tokens s ON s.token_hash = rec.successor_hash
    AND s.user_id = rec.user_id AND s.session_id = rec.session_id;
DROP TABLE plugin_refresh_recoveries_old;`)
	return err
}
