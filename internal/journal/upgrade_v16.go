package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// upgradeV15ToV16 renames the journal's "run" concept to Recommendation
// (issue #153): table runs becomes recommendations, run_id becomes
// recommendation_id on it and on the suggestions and decisions rows that point
// at it, and the three indexes carrying the old names are recreated under new
// ones. Rows, identities, timestamps, sources and ownership are untouched.
//
// ALTER TABLE ... RENAME rewrites the compound foreign keys, the UNIQUE
// constraint, the primary key and the index definitions that name the table or
// column, and moves the AUTOINCREMENT counter in sqlite_sequence with the
// table, so no row is copied. Only index names cannot be renamed, so those are
// dropped and recreated. The statements are frozen at version 16: do not edit
// them to follow later schema changes; add a new step.
func upgradeV15ToV16(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	for _, stmt := range []string{
		`ALTER TABLE runs RENAME TO recommendations`,
		`ALTER TABLE recommendations RENAME COLUMN run_id TO recommendation_id`,
		`ALTER TABLE suggestions RENAME COLUMN run_id TO recommendation_id`,
		`ALTER TABLE decisions RENAME COLUMN run_id TO recommendation_id`,
		`DROP INDEX runs_user_time`,
		`DROP INDEX runs_user_request`,
		`DROP INDEX decisions_user_run`,
		`CREATE INDEX recommendations_user_time
    ON recommendations (user_id, created_at_ms, recommendation_id)`,
		`CREATE UNIQUE INDEX recommendations_user_request
    ON recommendations (user_id, request_key) WHERE request_key IS NOT NULL`,
		`CREATE INDEX decisions_user_recommendation
    ON decisions (user_id, recommendation_id)`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("rename runs to recommendations: %q: %w", stmt, err)
		}
	}
	return nil
}
