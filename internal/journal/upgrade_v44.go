package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// The triggers check only later writes. The v22 upgrade cleared request keys
// but kept their hashes; a hash without its key is never read, since replay
// looks a Recommendation up by key, so the upgrade clears it. A key without
// its hash has no faithful repair -- replay cannot tell a retry from a reused
// key -- so the upgrade refuses it and leaves the journal at v43.
func upgradeV43ToV44(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	var invalid int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM recommendations
		WHERE request_key IS NOT NULL AND request_hash IS NULL`).Scan(&invalid); err != nil {
		return err
	}
	if invalid > 0 {
		return fmt.Errorf("journal: %d recommendations rows hold a request key without its hash", invalid)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE recommendations SET request_hash = NULL
		WHERE request_key IS NULL AND request_hash IS NOT NULL`); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, recommendationRequestInvariant)
	return err
}
