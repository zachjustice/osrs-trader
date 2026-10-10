package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// upgradeV19ToV20 leaves flip-runelite as the only Plugin client, so the
// schema can no longer represent flip-runelite-persistent.
//
// plugin_sessions.client_id is dropped because it no longer carries
// information: the server picks one access lifetime for every session, and
// stored session expiries are left as they are.
//
// plugin_authorizations.client_id gains a CHECK for the single client, which
// would reject any row still holding the old value. Those rows are relabelled
// rather than deleted so the approval history, device bindings and statuses
// survive; this also means an unexpired pending or approved authorization
// from the old client becomes exchangeable as flip-runelite. That is
// acceptable because authorizations are short-lived. SQLite cannot add a
// CHECK in place, hence the copy, drop and rename.
//
// A Plugin build that still sends flip-runelite-persistent is rejected with
// invalid_client on refresh and must reconnect. The statements are frozen at
// version 20.
func upgradeV19ToV20(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	for _, stmt := range []string{
		`ALTER TABLE plugin_sessions DROP COLUMN client_id`,
		`CREATE TABLE plugin_authorizations_v20 (
    request_id TEXT NOT NULL PRIMARY KEY,
    client_id TEXT NOT NULL CHECK (client_id = 'flip-runelite'),
    redirect_uri TEXT NOT NULL,
    code_challenge TEXT NOT NULL,
    scope TEXT NOT NULL,
    state TEXT NOT NULL,
    device_name TEXT NOT NULL,
    requested_device_id TEXT,
    user_id TEXT REFERENCES users(user_id) ON DELETE CASCADE,
    device_id TEXT,
    status TEXT NOT NULL CHECK (status IN ('pending', 'approved', 'denied', 'consumed', 'revoked')),
    created_at_ms INTEGER NOT NULL CHECK (created_at_ms >= 0),
    request_expires_at_ms INTEGER NOT NULL CHECK (request_expires_at_ms > created_at_ms),
    decided_at_ms INTEGER CHECK (decided_at_ms IS NULL OR decided_at_ms >= created_at_ms),
    code_hash TEXT UNIQUE,
    code_expires_at_ms INTEGER CHECK (code_expires_at_ms IS NULL OR code_expires_at_ms > decided_at_ms),
    consumed_at_ms INTEGER CHECK (consumed_at_ms IS NULL OR consumed_at_ms >= decided_at_ms),
    CHECK ((user_id IS NULL) = (device_id IS NULL)),
    CHECK ((status = 'pending' AND user_id IS NULL AND decided_at_ms IS NULL AND code_hash IS NULL AND code_expires_at_ms IS NULL AND consumed_at_ms IS NULL)
        OR (status = 'denied' AND user_id IS NULL AND decided_at_ms IS NOT NULL AND code_hash IS NULL AND code_expires_at_ms IS NULL AND consumed_at_ms IS NULL)
        OR (status = 'approved' AND user_id IS NOT NULL AND decided_at_ms IS NOT NULL AND code_hash IS NOT NULL AND code_expires_at_ms IS NOT NULL AND consumed_at_ms IS NULL)
        OR (status = 'consumed' AND user_id IS NOT NULL AND decided_at_ms IS NOT NULL AND code_hash IS NOT NULL AND code_expires_at_ms IS NOT NULL AND consumed_at_ms IS NOT NULL)
        OR (status = 'revoked' AND user_id IS NOT NULL AND decided_at_ms IS NOT NULL AND code_hash IS NOT NULL AND code_expires_at_ms IS NOT NULL AND consumed_at_ms IS NULL)),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
)`,
		`INSERT INTO plugin_authorizations_v20 (request_id, client_id, redirect_uri, code_challenge, scope, state, device_name, requested_device_id, user_id, device_id, status, created_at_ms, request_expires_at_ms, decided_at_ms, code_hash, code_expires_at_ms, consumed_at_ms)
    SELECT request_id, 'flip-runelite', redirect_uri, code_challenge, scope, state, device_name, requested_device_id, user_id, device_id, status, created_at_ms, request_expires_at_ms, decided_at_ms, code_hash, code_expires_at_ms, consumed_at_ms FROM plugin_authorizations`,
		`DROP TABLE plugin_authorizations`,
		`ALTER TABLE plugin_authorizations_v20 RENAME TO plugin_authorizations`,
		`CREATE INDEX plugin_authorizations_expiry ON plugin_authorizations (request_expires_at_ms)`,
		`CREATE INDEX plugin_authorizations_user_status ON plugin_authorizations (user_id, status)`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("remove plugin client ID: %w", err)
		}
	}
	return nil
}
