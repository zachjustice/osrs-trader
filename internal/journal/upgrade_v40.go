package journal

import (
	"context"
	"database/sql"
)

// Triggers check only later writes, so an existing active Account without a
// verification time would slip past them and pass every status-only gate.
// Nothing writes one now, but older journals may hold one. Demoting it to
// pending keeps what it could reach: every gate that read both columns
// already treated it as unverified, and a pending Account can still verify.
func upgradeV39ToV40(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `UPDATE users SET status = 'pending'
	WHERE status = 'active' AND email_verified_at_ms IS NULL;

CREATE TRIGGER users_active_insert_verified
    BEFORE INSERT ON users
    WHEN NEW.status = 'active' AND NEW.email_verified_at_ms IS NULL
BEGIN
    SELECT RAISE(ABORT, 'an active Account needs email_verified_at_ms');
END;

CREATE TRIGGER users_active_update_verified
    BEFORE UPDATE OF status, email_verified_at_ms ON users
    WHEN NEW.status = 'active' AND NEW.email_verified_at_ms IS NULL
BEGIN
    SELECT RAISE(ABORT, 'an active Account needs email_verified_at_ms');
END;`)
	return err
}
